package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgconn"

	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/storage"
)

// ReadHandler serves the result-detail and history read endpoints over the read
// service. These are unauthenticated in the walking skeleton; the SPA and CLI
// consume them directly. Like the write handler, it owns no business logic.
type ReadHandler struct {
	reader *service.Reader
}

// NewReadHandler builds a ReadHandler over the read service.
func NewReadHandler(reader *service.Reader) *ReadHandler {
	return &ReadHandler{reader: reader}
}

// Register wires the read operations onto a huma API.
func (h *ReadHandler) Register(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "get-benchmark-result",
		Summary:     "Get a benchmark result",
		Method:      http.MethodGet,
		Path:        "/api/benchmark-results/{id}",
	}, h.getResult)

	huma.Register(api, huma.Operation{
		OperationID: "get-history-for-result",
		Summary:     "Get the history series for a benchmark result",
		Method:      http.MethodGet,
		Path:        "/api/history/{benchmark_result_id}",
	}, h.getHistoryForResult)

	huma.Register(api, huma.Operation{
		OperationID: "get-history",
		Summary:     "Get a history series by fingerprint",
		Method:      http.MethodGet,
		Path:        "/api/history",
	}, h.getHistory)

	huma.Register(api, huma.Operation{
		OperationID: "compare-benchmark-results",
		Summary:     "Compare two benchmark results",
		Method:      http.MethodGet,
		Path:        "/api/compare/benchmark-results",
	}, h.getCompare)

	huma.Register(api, huma.Operation{
		OperationID: "list-benchmark-results",
		Summary:     "List and search benchmark results",
		Method:      http.MethodGet,
		Path:        "/api/benchmark-results",
	}, h.getResults)

	huma.Register(api, huma.Operation{
		OperationID: "list-recent-runs",
		Summary:     "List recent benchmark runs",
		Method:      http.MethodGet,
		Path:        "/api/runs/recent",
	}, h.getRecentRuns)

	huma.Register(api, huma.Operation{
		OperationID: "list-repositories",
		Summary:     "List repositories with benchmark results",
		Method:      http.MethodGet,
		Path:        "/api/repositories",
	}, h.getRepositories)

	huma.Register(api, huma.Operation{
		OperationID: "list-machines",
		Summary:     "List machines with benchmark history",
		Method:      http.MethodGet,
		Path:        "/api/machines",
	}, h.getMachines)

	huma.Register(api, huma.Operation{
		OperationID: "list-releases",
		Summary:     "List a repository's releases",
		Description: "Every version tag with its commit. A step in the trends happened after a release if its previous_commit is not older than committed_at.",
		Method:      http.MethodGet,
		Path:        "/api/releases",
	}, h.getReleases)

	huma.Register(api, huma.Operation{
		OperationID: "list-series",
		Summary:     "List and search benchmark series",
		Method:      http.MethodGet,
		Path:        "/api/series",
	}, h.getSeries)

	huma.Register(api, huma.Operation{
		OperationID: "get-trends",
		Summary:     "Get the history of a group of benchmarks on one machine",
		Method:      http.MethodGet,
		Path:        "/api/trends",
	}, h.getTrends)

	huma.Register(api, huma.Operation{
		OperationID: "get-table",
		Summary:     "Lay out the newest results of a group of benchmarks by two of their properties, such as machine and version",
		Method:      http.MethodGet,
		Path:        "/api/table",
	}, h.getTable)

	huma.Register(api, huma.Operation{
		OperationID: "list-benchmarks",
		Summary:     "List logical benchmarks across the fleet",
		Method:      http.MethodGet,
		Path:        "/api/benchmarks",
	}, h.getBenchmarks)

	huma.Register(api, huma.Operation{
		OperationID: "get-track-history",
		Summary:     "List the units of one benchmark on one machine, or its default-branch results in one unit, over at most 31 days",
		Method:      http.MethodGet,
		Path:        "/api/benchmark-points",
	}, h.getTrackHistory)

	huma.Register(api, huma.Operation{
		OperationID: "get-benchmark-history",
		Summary:     "Get all machine tracks for a logical benchmark",
		Method:      http.MethodGet,
		Path:        "/api/benchmarks/{benchmark_id}",
	}, h.getBenchmarkHistory)
}

// ResultPathInput is the {id} path parameter for result detail.
type ResultPathInput struct {
	ID string `path:"id" doc:"Benchmark result id."`
}

// HistoryResultPathInput is the {benchmark_result_id} path parameter; the result
// supplies the fingerprint whose history is returned.
type HistoryResultPathInput struct {
	ID string `path:"benchmark_result_id" doc:"Benchmark result id whose history to load."`
}

// HistoryQueryInput is the convenience query path: the fingerprint directly.
type HistoryQueryInput struct {
	Fingerprint string `query:"fingerprint" required:"true" doc:"History fingerprint."`
}

// ResultDetailOutput carries a result detail body.
type ResultDetailOutput struct {
	Body service.ResultDetail
}

// HistoryOutput carries a history series body.
type HistoryOutput struct {
	Body service.HistorySeries
}

func (h *ReadHandler) getResult(ctx context.Context, in *ResultPathInput) (*ResultDetailOutput, error) {
	d, err := h.reader.ResultDetail(ctx, in.ID)
	if err != nil {
		return nil, mapReadError(err)
	}
	return &ResultDetailOutput{Body: *d}, nil
}

func (h *ReadHandler) getHistoryForResult(ctx context.Context, in *HistoryResultPathInput) (*HistoryOutput, error) {
	series, err := h.reader.HistoryForResult(ctx, in.ID)
	if err != nil {
		return nil, mapReadError(err)
	}
	return &HistoryOutput{Body: *series}, nil
}

func (h *ReadHandler) getHistory(ctx context.Context, in *HistoryQueryInput) (*HistoryOutput, error) {
	series, err := h.reader.History(ctx, in.Fingerprint)
	if err != nil {
		return nil, mapReadError(err)
	}
	return &HistoryOutput{Body: *series}, nil
}

// tooLargeError tells the client that a request reads too much stored data,
// which a retry cannot fix. It returns nil for any other error.
func tooLargeError(err error) error {
	if errors.Is(err, storage.ErrReadTooLarge) {
		return huma.Error422UnprocessableEntity("the stored results this request needs are too large to load at once; add filters or ask for fewer results")
	}
	return nil
}

// mapReadError maps expected read errors to actionable responses, and leaves
// everything else for huma to render as a 500.
func mapReadError(err error) error {
	if errors.Is(err, service.ErrNotFound) {
		return huma.Error404NotFound("not found")
	}
	if tooLarge := tooLargeError(err); tooLarge != nil {
		return tooLarge
	}
	if errors.Is(err, service.ErrNotComparable) || errors.Is(err, service.ErrTooManySeries) || errors.Is(err, service.ErrTableTooLarge) {
		return huma.Error422UnprocessableEntity(err.Error())
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "57014" && strings.Contains(pgErr.Message, "statement timeout") {
		return huma.Error422UnprocessableEntity(
			"read query timed out; narrow the request, reduce page size, add filters, or retry a more specific lookup",
		)
	}
	return err
}
