// Package server wires the data layer, services, and API handlers into the HTTP
// handler served by `benchdb serve`, plus the dev schema bootstrap. It keeps
// the runtime entrypoint thin and testable.
package server

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.kenn.io/benchdb/internal/api"
	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/storage"
	"go.kenn.io/benchdb/web"
)

// Store supplies the analytical reads and metadata operations served by HTTP.
type Store interface {
	storage.Store
	storage.ArtifactStore
	api.TokenAdminStore
	api.AlertRuleStore
	service.DashboardStore
}

// New builds the HTTP handler: a huma API over net/http with the write, read,
// and health endpoints registered, using the given commit provider for
// ingestion (GitHub-backed in production when GITHUB_API_TOKEN is set,
// LocalProvider otherwise).
func New(store Store, authn *auth.Authenticator, provider commit.Provider, authHandler *api.AuthHandler, artifacts *service.Artifacts, publicBaseURL ...string) http.Handler {
	return newHandlerWithRateLimit(store, authn, provider, authHandler, web.DistFS(), artifacts, RateLimitConfig{}, publicBaseURL...)
}

// NewWithRateLimit builds the HTTP handler with per-client-IP rate limiting.
func NewWithRateLimit(store Store, authn *auth.Authenticator, provider commit.Provider, authHandler *api.AuthHandler, artifacts *service.Artifacts, rateLimit RateLimitConfig, publicBaseURL ...string) http.Handler {
	return newHandlerWithRateLimit(store, authn, provider, authHandler, web.DistFS(), artifacts, rateLimit, publicBaseURL...)
}

// newHandler builds the mux with the huma API plus the SPA catch-all at "/".
// huma's exact patterns (/api/..., /docs, /openapi.*) win by ServeMux
// precedence; everything else falls to the SPA. The asset FS is a parameter so
// tests inject a fixture instead of the embedded build.
//
// A wrong-method request to a known API path (e.g. GET /api/results when only
// POST is registered) is caught by the catch-all and returns a plain 404 rather
// than huma's 405/Allow, because the catch-all matches every method. Restoring
// 405 would mean nested muxes that hard-code huma's doc routes; the single mux
// is the deliberate trade-off. The catch-all never serves HTML for /api paths.
func newHandler(store Store, authn *auth.Authenticator, provider commit.Provider, authHandler *api.AuthHandler, assets fs.FS, artifacts *service.Artifacts, publicBaseURL ...string) http.Handler {
	return newHandlerWithRateLimit(store, authn, provider, authHandler, assets, artifacts, RateLimitConfig{}, publicBaseURL...)
}

func newHandlerWithRateLimit(store Store, authn *auth.Authenticator, provider commit.Provider, authHandler *api.AuthHandler, assets fs.FS, artifacts *service.Artifacts, rateLimit RateLimitConfig, publicBaseURL ...string) http.Handler {
	publicURL, err := url.Parse(firstString(publicBaseURL))
	if err != nil {
		panic(fmt.Errorf("invalid public base URL: %w", err)) // Validated by serverapp before startup.
	}
	basePath := strings.TrimRight(publicURL.Path, "/")
	mux := http.NewServeMux()
	config := humaConfig()
	config.OpenAPIPath = basePath + config.OpenAPIPath
	config.DocsPath = basePath + config.DocsPath
	config.SchemasPath = basePath + config.SchemasPath
	register(huma.NewGroup(humago.New(mux, config), basePath), store, authn, provider, authHandler, artifacts, firstString(publicBaseURL))
	metrics := newMetricsRecorder(provider)
	metrics.storage, _ = store.(api.StorageStatusReader)
	metrics.metricsPath = basePath + "/metrics"
	mux.HandleFunc(basePath+"/metrics", metrics.serveMetrics)
	mux.Handle(basePath+"/", http.StripPrefix(basePath, spaHandler(assets, basePath)))
	limited := limitHeavyReads(mux, basePath, heavyReadSlots, heavyReadWait)
	rateLimited := limitRequestRate(limited, basePath, rateLimit)
	return budgetReads(instrumentHTTP(rateLimited, metrics, basePath), storage.MaxReadBytes)
}

// specAPI builds the throwaway huma API used for spec emission: the same
// operations as New, registered against a throwaway mux with no database, so the
// document derives purely from the huma Go structs (the source of truth) and the
// registered handlers never touch the store during schema reflection.
func specAPI() huma.API {
	humaAPI := humago.New(http.NewServeMux(), humaConfig())
	authHandler := api.NewAuthHandler(nil, nil, auth.NewSessionSigner(""), auth.NewSigner(""), false, "", api.NewCodeStore(), false)
	register(humaAPI, nil, auth.New("", true, nil, nil), commit.LocalProvider{}, authHandler, service.NewArtifacts(nil, nil), "")
	return humaAPI
}

// OpenAPISpec emits the canonical OpenAPI 3.1 document as YAML. It is the
// deterministic generator for the checked-in api/openapi.yaml artifact.
func OpenAPISpec() ([]byte, error) {
	doc := specAPI().OpenAPI()
	pinGeneratedClientExtensions(doc)
	spec, err := doc.YAML()
	if err != nil {
		return nil, fmt.Errorf("emit OpenAPI YAML: %w", err)
	}
	return spec, nil
}

// OpenAPISpec30 emits the OpenAPI 3.0 downgrade as YAML, a compatibility
// artifact (api/openapi-3.0.yaml) for tools that do not support 3.1. Both
// client generators use the canonical 3.1 document.
func OpenAPISpec30() ([]byte, error) {
	doc := specAPI().OpenAPI()
	pinGeneratedClientExtensions(doc)
	pinGoClientExtensions(doc)
	spec, err := doc.DowngradeYAML()
	if err != nil {
		return nil, fmt.Errorf("emit OpenAPI 3.0 YAML: %w", err)
	}
	return spec, nil
}

func pinGeneratedClientExtensions(doc *huma.OpenAPI) {
	if doc.Components == nil || doc.Components.Schemas == nil {
		return
	}
	// Both spellings allow any JSON value. Use true so the Go generator
	// keeps arbitrary map values instead of generating map[string]struct{}.
	for _, schema := range doc.Components.Schemas.Map() {
		for _, property := range schema.Properties {
			if value, ok := property.AdditionalProperties.(*huma.Schema); ok && reflect.DeepEqual(value, &huma.Schema{}) {
				property.AdditionalProperties = true
			}
		}
	}
	// These unconstrained values must retain arbitrary JSON, not struct{}.
	for schemaName, propertyName := range map[string]string{
		"AlertEventView": "summary",
		"ErrorDetail":    "value",
	} {
		property := doc.Components.Schemas.Map()[schemaName].Properties[propertyName]
		if property.Extensions == nil {
			property.Extensions = map[string]any{}
		}
		property.Extensions["x-go-type"] = "jsontext.Value"
		property.Extensions["x-go-type-import"] = map[string]string{"path": "encoding/json/jsontext"}
	}
	series := doc.Components.Schemas.Map()["SeriesListItem"]
	if series == nil || series.Properties == nil {
		return
	}
	status := series.Properties["status"]
	if status == nil {
		return
	}
	if status.Extensions == nil {
		status.Extensions = map[string]any{}
	}
	status.Extensions["x-enum-varnames"] = []string{"Regressed", "Improved", "Stable", "Insufficient"}
}

func pinGoClientExtensions(doc *huma.OpenAPI) {
	if doc.Components == nil || doc.Components.Schemas == nil {
		return
	}
	ciReportComparison := doc.Components.Schemas.Map()["CIReportComparison"]
	if ciReportComparison == nil || ciReportComparison.Properties == nil {
		return
	}
	ciReportStatus := ciReportComparison.Properties["status"]
	if ciReportStatus == nil {
		return
	}
	if ciReportStatus.Extensions == nil {
		ciReportStatus.Extensions = map[string]any{}
	}
	ciReportStatus.Extensions["x-enum-varnames"] = []string{
		"CIReportComparisonStatusRegressed",
		"CIReportComparisonStatusImproved",
		"CIReportComparisonStatusStable",
		"CIReportComparisonStatusInsufficient",
		"CIReportComparisonStatusErrored",
		"CIReportComparisonStatusMissingBaseline",
		"CIReportComparisonStatusNotComparable",
	}
}

func humaConfig() huma.Config {
	config := huma.DefaultConfig("BenchDB", "0.1.0")
	config.Formats = map[string]huma.Format{
		"application/json": {
			Marshal:   func(w io.Writer, v any) error { return json.MarshalWrite(w, v) },
			Unmarshal: func(data []byte, v any) error { return json.Unmarshal(data, v) },
		},
	}
	// Huma resolves structured content types such as application/problem+json
	// through the suffix entry.
	config.Formats["json"] = config.Formats["application/json"]
	return config
}

// register wires the write, read, and health operations onto a huma API. New
// and OpenAPISpec share it so the served routes and the emitted spec cannot
// drift.
func register(humaAPI huma.API, store Store, authn *auth.Authenticator, provider commit.Provider, authHandler *api.AuthHandler, artifacts *service.Artifacts, publicBaseURL string) {
	reader := service.NewReader(store)
	if releases, ok := provider.(commit.ReleaseSource); ok {
		reader.WithReleases(releases)
	}
	if artifacts == nil {
		artifacts = service.NewArtifacts(store, nil)
	}
	api.NewArtifactHandler(artifacts, authn).Register(humaAPI)
	api.NewHandler(service.NewIngester(store, provider), reader, authn).Register(humaAPI)
	api.NewReadHandler(reader).Register(humaAPI)
	api.NewCIReportHandler(service.NewCIReporter(store, publicBaseURL)).Register(humaAPI)
	api.NewRunReportHandler(service.NewRunReports(store, publicBaseURL), authn).Register(humaAPI)
	api.RegisterHealth(humaAPI)
	statusReader, _ := store.(api.StorageStatusReader)
	api.RegisterStorage(humaAPI, statusReader)
	authHandler.Register(humaAPI)
	api.NewTokenHandler(store, authn).Register(humaAPI)
	api.NewAlertHandler(store, authn).Register(humaAPI)
	api.NewDashboardHandler(service.NewDashboards(store), authn).Register(humaAPI)
}

func firstString(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

// EnsureSchema applies the numbered migrations embedded in the Go binary to a
// development database. Production deployments invoke the same migrator
// through `benchdb migrate` before starting the server.
func EnsureSchema(ctx context.Context, pool *pgxpool.Pool) error {
	if err := db.Migrate(ctx, pool); err != nil {
		return fmt.Errorf("migrate schema: %w", err)
	}
	return nil
}
