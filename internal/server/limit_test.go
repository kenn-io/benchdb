package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestHeavyReadsWaitForASlotAndThenAreRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		handler := limitHeavyReads(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Has("block") {
				<-release
			}
			w.WriteHeader(http.StatusNoContent)
		}), "/base", 1, time.Minute)
		request := func(method, path string) <-chan *httptest.ResponseRecorder {
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, nil))
				done <- rec
			}()
			synctest.Wait()
			return done
		}
		get := func(path string) <-chan *httptest.ResponseRecorder { return request(http.MethodGet, path) }

		first := get("/base/api/ci/report?block")
		assert.Equal(t, http.StatusNoContent, (<-get("/base/api/ping")).Code, "other requests are not limited")

		refused := <-get("/base/api/history/some-result")
		assert.Equal(t, http.StatusServiceUnavailable, refused.Code)
		assert.Equal(t, "30", refused.Header().Get("Retry-After"))
		assert.Contains(t, refused.Body.String(), "too many large reads")

		assert.Equal(t, http.StatusServiceUnavailable, (<-request(http.MethodHead, "/base/api/history/some-result")).Code,
			"HEAD runs the same read as GET")

		waiting := map[string]<-chan *httptest.ResponseRecorder{}
		for _, path := range []string{
			"/base/api/ci/reports/some-run", "/base/api/history", "/base/api/series",
			"/base/api/benchmarks/some-benchmark", "/base/api/compare/benchmark-results",
		} {
			waiting[path] = get(path)
			assert.Empty(t, waiting[path], "%s waits for the slot", path)
		}
		close(release)
		assert.Equal(t, http.StatusNoContent, (<-first).Code)
		for path, response := range waiting {
			assert.Equal(t, http.StatusNoContent, (<-response).Code, "%s takes the freed slot", path)
		}
	})
}

// deadlineRecorder records the write deadline in force at each step.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
	atWrite  time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(at time.Time) error { r.deadline = at; return nil }

func (r *deadlineRecorder) Write(data []byte) (int, error) {
	r.atWrite = r.deadline
	return r.ResponseRecorder.Write(data)
}

func TestHeavyReadLimitsHowLongAClientMayTakeToRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := limitHeavyReads(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(time.Hour) // a slow query must not use up the client's time
			_, err := io.WriteString(w, "{}")
			assert.NoError(t, err)
		}), "", 1, time.Minute)
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()

		handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/history", nil))

		assert.Equal(t, start.Add(time.Hour+2*time.Minute), rec.atWrite)
		assert.True(t, rec.deadline.IsZero(), "the next request on the connection has no deadline")
	})
}
