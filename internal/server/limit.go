package server

import (
	"encoding/json/v2"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/benchdb/internal/storage"
)

const (
	// Each heavy read can hold storage.MaxReadBytes until its response is
	// written, so this many bound the memory anonymous readers can take.
	heavyReadSlots = 4
	// heavyReadWait covers a burst, such as several CI jobs asking for reports.
	heavyReadWait = time.Minute
	// heavyWriteTimeout frees the slot of a client that stops reading.
	heavyWriteTimeout = 2 * time.Minute
)

// budgetReads makes all the archive reads of one request share limit bytes.
func budgetReads(next http.Handler, limit int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(storage.WithReadBudget(r.Context(), limit)))
	})
}

// isHeavyRead matches the reads that load whole histories, reports, or series.
// The mux sends HEAD to the GET handler, which does the same work.
func isHeavyRead(r *http.Request, basePath string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	path := strings.TrimPrefix(r.URL.Path, basePath)
	if path == "/api/ci/report" || path == "/api/history" || path == "/api/series" || path == "/api/trends" || path == "/api/table" || path == "/api/benchmark-points" || path == "/api/compare/benchmark-results" {
		return true
	}
	for _, prefix := range []string{"/api/ci/reports/", "/api/history/", "/api/benchmarks/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// limitHeavyReads runs at most slots heavy reads at once. Others wait up to
// wait for a slot, then get a 503.
func limitHeavyReads(next http.Handler, basePath string, slots int, wait time.Duration) http.Handler {
	running := make(chan struct{}, slots)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isHeavyRead(r, basePath) {
			next.ServeHTTP(w, r)
			return
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case running <- struct{}{}:
		case <-r.Context().Done():
			return
		case <-timer.C:
			w.Header().Set("Content-Type", "application/problem+json")
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.MarshalWrite(w, huma.ErrorModel{
				Title: "Service Unavailable", Status: http.StatusServiceUnavailable,
				Detail: "too many large reads are running; try again shortly",
			})
			return
		}
		defer func() { <-running }()
		timed := &timedResponseWriter{ResponseWriter: w}
		defer timed.clear()
		next.ServeHTTP(timed, r)
	})
}

// timedResponseWriter gives the client heavyWriteTimeout to read the response,
// counted from its first byte so a slow query does not use it up.
type timedResponseWriter struct {
	http.ResponseWriter
	started bool
}

func (w *timedResponseWriter) Write(data []byte) (int, error) {
	if !w.started {
		w.started = true
		// A writer without deadlines, as in tests, is not a network client.
		_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(heavyWriteTimeout))
	}
	return w.ResponseWriter.Write(data)
}

// clear keeps the deadline off the connection's next request.
func (w *timedResponseWriter) clear() {
	if w.started {
		_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Time{})
	}
}

func (w *timedResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
