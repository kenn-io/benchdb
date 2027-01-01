// Package serverapp runs the BenchDB backend: it connects to Postgres,
// optionally applies the schema and seeds demo data (for `make dev`), and serves
// the write, read, and health endpoints. Configuration is via environment:
//
//	BENCHDB_DB_URL        Postgres URL (or DATABASE_URL). Required.
//	BENCHDB_DATA_DIR      Persistent directory for managed Parquet files. Required.
//	BENCHDB_DUCKDB_EXTENSION_DIR Prepared DuckDB extension directory. Defaults to
//	                          extensions below BENCHDB_DATA_DIR.
//	BENCHDB_DUCKDB_THREADS Aggregate DuckDB execution target. Defaults to GOMAXPROCS.
//	BENCHDB_DUCKDB_MEMORY_MB Aggregate buffer memory in MiB. Defaults to 256 per
//	                          thread, with a 1024 minimum and 8192 maximum.
//	BENCHDB_DUCKDB_READERS Concurrent readers, each sharing those resource budgets.
//	                          Defaults to 1-4 readers based on the thread target.
//	BENCHDB_MAINTENANCE_INTERVAL Minimum time between archive cycles. Default 1h;
//	                          accepts durations of at least 1h, such as 6h or 24h.
//	BENCHDB_ARCHIVE_RETENTION How long unreferenced archive files stay recoverable
//	                          (Go duration covering the database backup window).
//	                          Unset or 0 pauses archive file deletion.
//	BENCHDB_ADDR          Listen address. Default ":8080". Port 0 picks a free port.
//	BENCHDB_RATE_LIMIT_RPS Sustained per-IP HTTP request rate. Default 20; 0 disables.
//	BENCHDB_RATE_LIMIT_BURST Per-IP HTTP burst size. Default 100 (or ceil(rps*5)).
//	BENCHDB_TRUSTED_PROXIES Comma-separated proxy IPs or CIDRs whose X-Forwarded-For
//	                       header is trusted for per-IP rate limiting. Default empty.
//	BENCHDB_INIT_SCHEMA   "true" applies embedded numbered migrations (dev).
//	BENCHDB_SEED          "true" seeds deterministic demo data (idempotent).
//	BENCHDB_SEED_DEV_TOKEN When set, get-or-creates a dev user and a user-attributed
//	                       api_token whose hash is HashToken(value), so dev/e2e can
//	                       exercise user-attributed endpoints. Independent of BENCHDB_SEED.
//	                       Idempotent; only the 8-char prefix is logged, never the value.
//	BENCHDB_API_TOKEN     Static operator bearer token accepted on writes.
//	                       User-attributed api_token rows also authenticate writes.
//	BENCHDB_AUTH_DISABLED "true" disables write auth (dev only).
//	GITHUB_API_TOKEN          GitHub API token(s), comma-separated. Enables remote
//	                          commit metadata enrichment.
//	BENCHDB_COMMIT_GITHUB_APP_ID GitHub App ID for renewable commit enrichment.
//	BENCHDB_COMMIT_GITHUB_APP_INSTALLATION_ID GitHub App installation ID.
//	BENCHDB_COMMIT_GITHUB_APP_PRIVATE_KEY_FILE Path to the App private-key PEM file.
//	                          Configure either the static token pool or all three App
//	                          settings. With neither, commits are synthesized locally.
//	BENCHDB_COMMIT_GITHUB_PRIVATE_REPOSITORIES Comma-separated "org/repo" list of
//	                          private repositories whose commit details may be shown.
//	BENCHDB_GITHUB_TIMEOUT   In-request GitHub enrichment budget (Go duration). Default 5s.
//	BENCHDB_OIDC_ISSUER_URL  OIDC issuer URL. When any OIDC var is set, all three
//	                          plus BENCHDB_INTENDED_BASE_URL and
//	                          BENCHDB_SESSION_SECRET are required; enables /api/auth login.
//	BENCHDB_OIDC_CLIENT_ID   OIDC relying-party client id.
//	BENCHDB_OIDC_CLIENT_SECRET OIDC relying-party client secret.
//	BENCHDB_INTENDED_BASE_URL Public base URL, including the application path prefix.
//	                          The OIDC redirect and post-login
//	                          target derive from it, and cookies are non-Secure only
//	                          when its host is localhost/127.0.0.1/::1.
//	BENCHDB_SESSION_SECRET   HMAC key for the session and pending-login cookies. When
//	                          set, a valid session cookie authenticates writes.
package serverapp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"go.kenn.io/benchdb/internal/api"
	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/blob"
	"go.kenn.io/benchdb/internal/columnar"
	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/commitauth"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/oidcauth"
	"go.kenn.io/benchdb/internal/runtimeconfig"
	"go.kenn.io/benchdb/internal/seed"
	"go.kenn.io/benchdb/internal/server"
	"go.kenn.io/benchdb/internal/service"
)

// Run starts the BenchDB backend and blocks until it exits or ctx is canceled.
func Run(ctx context.Context) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, cfg.databaseURL)
	if err != nil {
		return errors.New("invalid database configuration")
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}

	if cfg.initSchema {
		if err := server.EnsureSchema(ctx, pool); err != nil {
			return err
		}
		log.Printf("schema ready")
	}

	engine, err := columnar.Open(ctx, pool, cfg.archive)
	if err != nil {
		return fmt.Errorf("open managed archive: %w", err)
	}
	defer func() {
		if err := engine.Close(); err != nil {
			log.Printf("close managed archive: %v", err)
		}
	}()
	store := columnar.NewStore(db.NewStore(pool), engine)
	var blobs service.ArtifactBlobs
	if bucket := os.Getenv("BENCHDB_ARTIFACT_BUCKET"); bucket != "" {
		endpoint := os.Getenv("BENCHDB_ARTIFACT_ENDPOINT")
		if endpoint == "" {
			endpoint = "https://s3.amazonaws.com"
		}
		blobs, err = blob.NewS3(endpoint, bucket, os.Getenv("AWS_REGION"), credentials.NewChainCredentials([]credentials.Provider{&credentials.EnvAWS{}, &credentials.IAM{}}))
		if err != nil {
			return fmt.Errorf("configure artifact storage: %w", err)
		}
	}
	artifacts := service.NewArtifacts(store, blobs)

	// A read-only connection, such as the production-clone harness uses,
	// treats every write as an error, so it serves stored verdicts without
	// computing new ones.
	var readOnly bool
	if err := pool.QueryRow(ctx, `SELECT current_setting('transaction_read_only') = 'on'`).Scan(&readOnly); err != nil {
		return fmt.Errorf("check database read-only mode: %w", err)
	}
	if readOnly {
		log.Printf("read-only database: archive maintenance, artifact collection, and verdict computation are disabled")
	} else {
		archiveCtx, stopArchive := context.WithCancel(ctx)
		archiveDone := make(chan struct{})
		go func() { defer close(archiveDone); engine.Run(archiveCtx) }()
		defer func() { stopArchive(); <-archiveDone }()

		collectorCtx, stopCollector := context.WithCancel(ctx)
		collectorDone := make(chan struct{})
		go func() { defer close(collectorDone); artifacts.RunCollector(collectorCtx) }()
		defer func() { stopCollector(); <-collectorDone }()

		verdictCtx, stopVerdicts := context.WithCancel(ctx)
		verdictsDone := make(chan struct{})
		go func() { defer close(verdictsDone); service.NewVerdicts(store, service.VerdictSettle).Run(verdictCtx) }()
		defer func() { stopVerdicts(); <-verdictsDone }()
	}

	var sessionSigner *auth.SessionSigner
	if cfg.sessionSecret != "" {
		sessionSigner = auth.NewSessionSigner(cfg.sessionSecret)
	}
	authn := auth.New(cfg.apiToken, cfg.authDisabled, store, sessionSigner)

	var oidcClient *oidcauth.Client
	if cfg.oidcIssuerURL != "" {
		oidcClient, err = oidcauth.New(ctx, oidcauth.Config{
			IssuerURL:    cfg.oidcIssuerURL,
			ClientID:     cfg.oidcClientID,
			ClientSecret: cfg.oidcClientSecret,
			RedirectURL:  strings.TrimRight(cfg.baseURL, "/") + "/api/auth/callback",
		})
		if err != nil {
			return fmt.Errorf("init oidc: %w", err)
		}
		log.Printf("oidc login enabled (issuer %s)", cfg.oidcIssuerURL)
	}
	authHandler := api.NewAuthHandler(oidcClient, store, sessionSigner, auth.NewSigner(cfg.sessionSecret), cfg.secureCookies, strings.TrimRight(cfg.baseURL, "/"), api.NewDBCodeStore(store), cfg.authDisabled)

	if cfg.seed {
		summary, err := seed.Run(ctx, store)
		if err != nil {
			return fmt.Errorf("seed: %w", err)
		}
		if summary.Skipped {
			log.Printf("seed: skipped (database already has results)")
		} else {
			log.Printf("seed: inserted %d results; history fingerprint %s", summary.Inserted, summary.Fingerprint)
			if err := seed.Dashboard(ctx, store); err != nil {
				return err
			}
		}
	}

	if v := os.Getenv("BENCHDB_SEED_DEV_TOKEN"); v != "" {
		prefix, err := seed.DevToken(ctx, store, v)
		if err != nil {
			return fmt.Errorf("seed dev token: %w", err)
		}
		log.Printf("seed: dev token ready (prefix %s)", prefix)
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.addr)
	if err != nil {
		return err
	}

	var provider commit.Provider = commit.LocalProvider{}
	var backfiller *commit.Backfiller
	if cfg.githubClient != nil {
		backfiller = commit.NewBackfiller(cfg.githubClient, store)
		provider = commit.NewGitHubProvider(cfg.githubClient, cfg.githubTimeout, backfiller)
		log.Printf("github commit provider enabled (budget %s)", cfg.githubTimeout)
	} else if cfg.seed {
		provider = seed.Provider{}
	}

	// Periodic workers stop on the signal; requests get a drain window.
	requestCtx, cancelRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequests()
	var connections sync.WaitGroup
	srv := &http.Server{
		Handler:           server.NewWithRateLimit(store, authn, provider, authHandler, artifacts, cfg.rateLimit, cfg.baseURL),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return requestCtx },
		ConnState: func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				connections.Add(1)
			case http.StateClosed, http.StateHijacked:
				connections.Done()
			}
		},
	}

	serveDone := make(chan struct{})
	var serveErr error
	go func() {
		defer close(serveDone)
		log.Printf("listening on %s (auth disabled: %t)", listener.Addr(), authn.Disabled())
		serveErr = srv.Serve(listener)
	}()
	unpublish, err := publishRuntime(listener.Addr(), cfg.baseURL)
	if err != nil {
		// Containers often have no writable home directory, and nothing in the
		// server depends on the record.
		log.Printf("local tools cannot discover this server: %v", err)
	}

	select {
	case <-serveDone:
	case <-ctx.Done():
		log.Printf("shutting down")
	}
	if unpublish != nil {
		if err := unpublish(); err != nil {
			log.Printf("remove local discovery record: %v", err)
		}
	}
	// Shutdown drains after ctx has ended, so it gets its own budget.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	cancelRequests()
	if err != nil {
		err = errors.Join(err, srv.Close())
	}
	<-serveDone
	// Close interrupts sockets but does not wait for their handlers to return.
	// Keep storage open until every connection has finished using it.
	connections.Wait()
	if backfiller != nil {
		backfiller.Shutdown(shutdownCtx)
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, err)
}

type config struct {
	addr             string
	databaseURL      string
	archive          columnar.Config
	seed             bool
	initSchema       bool
	apiToken         string
	authDisabled     bool
	githubClient     *commit.GitHubClient
	githubTimeout    time.Duration
	oidcIssuerURL    string
	oidcClientID     string
	oidcClientSecret string
	baseURL          string
	sessionSecret    string
	secureCookies    bool
	rateLimit        server.RateLimitConfig
}

func loadConfig() (config, error) {
	dbURL, err := runtimeconfig.DatabaseURL(true)
	if err != nil {
		return config{}, err
	}
	apiToken, err := runtimeconfig.Secret("BENCHDB_API_TOKEN")
	if err != nil {
		return config{}, err
	}
	addr := os.Getenv("BENCHDB_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	githubTimeout := 5 * time.Second
	if v := os.Getenv("BENCHDB_GITHUB_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return config{}, fmt.Errorf("parse BENCHDB_GITHUB_TIMEOUT %q: %w", v, err)
		}
		if d <= 0 {
			return config{}, fmt.Errorf("BENCHDB_GITHUB_TIMEOUT %q must be greater than zero", v)
		}
		githubTimeout = d
	}
	githubClient, err := commitauth.Load()
	if err != nil {
		return config{}, fmt.Errorf("configure github commit enrichment: %w", err)
	}

	oidcIssuerURL := os.Getenv("BENCHDB_OIDC_ISSUER_URL")
	oidcClientID := os.Getenv("BENCHDB_OIDC_CLIENT_ID")
	oidcClientSecret, err := runtimeconfig.Secret("BENCHDB_OIDC_CLIENT_SECRET")
	if err != nil {
		return config{}, err
	}
	baseURL := os.Getenv("BENCHDB_INTENDED_BASE_URL")
	sessionSecret, err := runtimeconfig.Secret("BENCHDB_SESSION_SECRET")
	if err != nil {
		return config{}, err
	}
	if baseURL != "" {
		u, err := url.Parse(baseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
			u.EscapedPath() != u.Path || (u.Path != "" && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") && u.Path != "/") {
			return config{}, errors.New("BENCHDB_INTENDED_BASE_URL must be an absolute HTTP(S) URL with a clean, unescaped path and no credentials, query, or fragment")
		}
		baseURL = strings.TrimRight(u.String(), "/")
	}
	if err := validateOIDCConfig(oidcIssuerURL, oidcClientID, oidcClientSecret, baseURL, sessionSecret); err != nil {
		return config{}, err
	}
	if err := validateSessionSecret(sessionSecret); err != nil {
		return config{}, err
	}
	if _, err := pgxpool.ParseConfig(dbURL); err != nil {
		return config{}, errors.New("invalid database configuration")
	}
	archive, err := columnar.ConfigFromEnv()
	if err != nil {
		return config{}, err
	}
	rateLimit, err := loadRateLimitConfig()
	if err != nil {
		return config{}, err
	}

	return config{
		addr:             addr,
		databaseURL:      dbURL,
		archive:          archive,
		seed:             os.Getenv("BENCHDB_SEED") == "true",
		initSchema:       os.Getenv("BENCHDB_INIT_SCHEMA") == "true",
		apiToken:         apiToken,
		authDisabled:     os.Getenv("BENCHDB_AUTH_DISABLED") == "true",
		githubClient:     githubClient,
		githubTimeout:    githubTimeout,
		oidcIssuerURL:    oidcIssuerURL,
		oidcClientID:     oidcClientID,
		oidcClientSecret: oidcClientSecret,
		baseURL:          baseURL,
		sessionSecret:    sessionSecret,
		secureCookies:    secureFromBaseURL(baseURL),
		rateLimit:        rateLimit,
	}, nil
}

func loadRateLimitConfig() (server.RateLimitConfig, error) {
	cfg := server.RateLimitConfig{
		RequestsPerSecond: server.DefaultRateLimitRPS,
		Burst:             server.DefaultRateLimitBurst,
	}
	if raw := strings.TrimSpace(os.Getenv("BENCHDB_RATE_LIMIT_RPS")); raw != "" {
		rps, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(rps) || math.IsInf(rps, 0) || rps < 0 {
			return server.RateLimitConfig{}, fmt.Errorf("BENCHDB_RATE_LIMIT_RPS must be a non-negative finite number (got %q)", raw)
		}
		cfg.RequestsPerSecond = rps
		cfg.Burst = 0 // Derive from custom RPS unless BENCHDB_RATE_LIMIT_BURST is set.
	}
	if raw := strings.TrimSpace(os.Getenv("BENCHDB_RATE_LIMIT_BURST")); raw != "" {
		burst, err := strconv.Atoi(raw)
		if err != nil || burst <= 0 {
			return server.RateLimitConfig{}, fmt.Errorf("BENCHDB_RATE_LIMIT_BURST must be a positive integer (got %q)", raw)
		}
		cfg.Burst = burst
	}
	if raw := strings.TrimSpace(os.Getenv("BENCHDB_TRUSTED_PROXIES")); raw != "" {
		proxies, err := parseTrustedProxies(raw)
		if err != nil {
			return server.RateLimitConfig{}, err
		}
		cfg.TrustedProxies = proxies
	}
	return cfg, nil
}

func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for part := range strings.SplitSeq(raw, ",") {
		entry := strings.TrimSpace(part)
		if entry == "" {
			return nil, fmt.Errorf("BENCHDB_TRUSTED_PROXIES contains an empty entry in %q", raw)
		}
		if strings.Contains(entry, "/") {
			prefix, err := netip.ParsePrefix(entry)
			if err != nil {
				return nil, fmt.Errorf("BENCHDB_TRUSTED_PROXIES invalid CIDR %q: %w", entry, err)
			}
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("BENCHDB_TRUSTED_PROXIES invalid IP %q: %w", entry, err)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}

// validateOIDCConfig enforces all-or-nothing OIDC configuration: if any OIDC
// variable is set, the full set (issuer, client id, client secret, base URL,
// and session secret) is required, and a missing one is a named startup error.
func validateOIDCConfig(issuerURL, clientID, clientSecret, baseURL, sessionSecret string) error {
	if issuerURL == "" && clientID == "" && clientSecret == "" {
		return nil
	}
	required := []struct {
		name  string
		value string
	}{
		{"BENCHDB_OIDC_ISSUER_URL", issuerURL},
		{"BENCHDB_OIDC_CLIENT_ID", clientID},
		{"BENCHDB_OIDC_CLIENT_SECRET", clientSecret},
		{"BENCHDB_INTENDED_BASE_URL", baseURL},
		{"BENCHDB_SESSION_SECRET", sessionSecret},
	}
	for _, r := range required {
		if r.value == "" {
			return fmt.Errorf("OIDC is partially configured: %s is required", r.name)
		}
	}
	return nil
}

// minSessionSecretLen is the floor for BENCHDB_SESSION_SECRET. The signed
// session cookie is a bearer write credential whose HMAC input and signature
// are exposed to the client, so a short or low-entropy secret would let an
// attacker forge sessions by offline guessing. 32 bytes is a 256-bit floor.
const minSessionSecretLen = 32

// validateSessionSecret rejects a configured-but-weak session secret at
// startup. An empty secret is allowed (session auth is simply disabled); any
// non-empty secret must clear the entropy floor.
func validateSessionSecret(secret string) error {
	if secret == "" {
		return nil
	}
	if len(secret) < minSessionSecretLen {
		return fmt.Errorf("BENCHDB_SESSION_SECRET must be at least %d characters", minSessionSecretLen)
	}
	return nil
}

// secureFromBaseURL decides whether cookies carry the Secure attribute: true
// for any real host, false only for localhost loopback dev addresses. An
// unparseable URL defaults to secure.
func secureFromBaseURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return true
	}
	host := u.Hostname()
	return host != "localhost" && host != "127.0.0.1" && host != "::1"
}
