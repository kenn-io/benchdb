package api_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/api"
	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/storage"
)

const testToken = "test-token"

func newAPI(t *testing.T) (humatest.TestAPI, *db.Store, context.Context) {
	t.Helper()
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	h := api.NewHandler(service.NewIngester(store, commit.LocalProvider{}), service.NewReader(store), auth.New(testToken, false, store, nil))
	_, tapi := humatest.New(t)
	h.Register(tapi)
	return tapi, store, ctx
}

// validBody is a well-formed result payload that passes huma schema validation,
// so the service layer (not huma) decides the outcome.
func validBody() map[string]any {
	return map[string]any{
		"tags":    map[string]any{"name": "bench", "source": "test"},
		"context": map[string]any{"compiler": "gcc"},
		"info":    map[string]any{"build": "release"},
		"machine_info": map[string]any{
			"name": "m1", "architecture_name": "x86_64",
			"cpu_core_count": 8, "cpu_thread_count": 16,
			"memory_bytes": 17179869184, "gpu_count": 0,
		},
		"github":    map[string]any{"commit": "abc123", "repository": "https://github.com/org/repo"},
		"run_id":    "run-1",
		"batch_id":  "batch-1",
		"timestamp": "2024-01-02T03:04:05Z",
		"stats":     map[string]any{"data": []float64{1, 2, 3}, "unit": "s"},
	}
}

func TestPostResultsCreates(t *testing.T) {
	tapi, store, ctx := newAPI(t)

	resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, validBody())
	require.Equal(t, http.StatusCreated, resp.Code, "body = %s", resp.Body.String())
	var out struct {
		ID                 string `json:"id"`
		RunID              string `json:"run_id"`
		HistoryFingerprint string `json:"history_fingerprint"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	require.NotEmpty(t, out.ID, "missing fields in response: %s", resp.Body.String())
	assert.Equal(t, "run-1", out.RunID)
	require.NotEmpty(t, out.HistoryFingerprint, "missing fields in response: %s", resp.Body.String())

	// The result actually landed in the frozen schema.
	row, err := store.GetBenchmarkResultByID(ctx, out.ID)
	require.NoError(t, err)
	if row.Unit == nil || *row.Unit != "s" || len(row.Data) != 3 || row.CommitID == nil {
		assert.Failf(t, "stored row mismatch", "unit=%v data=%v commit=%v", row.Unit, row.Data, row.CommitID)
	}
}

func TestTallyResultsCompareAsRegression(t *testing.T) {
	for _, unit := range []string{"char", "request"} {
		t.Run(unit, func(t *testing.T) {
			tapi, _, _ := seedAPI(t)
			baseline := seedResult(t, tapi, seedOpts{sha: "tally-a", ts: day(1), unit: unit, data: []float64{110, 100}})
			contender := seedResult(t, tapi, seedOpts{sha: "tally-b", ts: day(2), unit: unit, data: []float64{210, 200}})

			resp := tapi.Get("/api/compare/benchmark-results?baseline_result_id=" + baseline + "&contender_result_id=" + contender)
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			var comparison service.CompareResult
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &comparison))
			assert.Equal(t, unit, comparison.Unit)
			assert.True(t, comparison.LessIsBetter)
			require.NotNil(t, comparison.Analysis.Pairwise)
			assert.True(t, comparison.Analysis.Pairwise.RegressionIndicated)
		})
	}
}

func TestPostResultsSubmissionConflictReturns409(t *testing.T) {
	tapi, _, _ := newAPI(t)
	body := validBody()
	body["submission_key"] = "publisher-0000000000000001"
	first := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusCreated, first.Code, "body = %s", first.Body.String())
	second := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusCreated, second.Code, "body = %s", second.Body.String())
	var firstResult, secondResult struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &firstResult))
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &secondResult))
	assert.Equal(t, firstResult.ID, secondResult.ID)

	changed := validBody()
	changed["submission_key"] = body["submission_key"]
	changed["stats"] = map[string]any{"data": []float64{4, 5, 6}, "unit": "s"}
	conflict := tapi.Post("/api/results", "Authorization: Bearer "+testToken, changed)
	assert.Equal(t, http.StatusConflict, conflict.Code, "body = %s", conflict.Body.String())
}

func TestPostResultsRejectsOversizedSubmissionKey(t *testing.T) {
	tapi, _, _ := newAPI(t)
	body := validBody()
	body["submission_key"] = strings.Repeat("x", 256)
	resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
	assert.Equal(t, http.StatusUnprocessableEntity, resp.Code, "body = %s", resp.Body.String())
}

// TestPostResultsGithubBranchAndPRNumber pins the new wire fields: explicit
// nulls are accepted (legacy allows null for both), and a stringified
// pr_number is a 422 (approved deviation from marshmallow's leniency).
func TestPostResultsGithubBranchAndPRNumber(t *testing.T) {
	tapi, _, _ := newAPI(t)

	body := validBody()
	body["github"] = map[string]any{
		"commit": "abc123", "repository": "https://github.com/org/repo",
		"branch": nil, "pr_number": nil,
	}
	resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusCreated, resp.Code, "body = %s", resp.Body.String())

	body = validBody()
	body["github"] = map[string]any{
		"commit": "abc124", "repository": "https://github.com/org/repo",
		"branch": "org:feature", "pr_number": 7,
	}
	resp = tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusCreated, resp.Code, "body = %s", resp.Body.String())

	body = validBody()
	body["github"] = map[string]any{
		"commit": "abc125", "repository": "https://github.com/org/repo",
		"pr_number": "7",
	}
	resp = tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusUnprocessableEntity, resp.Code, "stringified pr_number must be rejected; body = %s", resp.Body.String())
}

func TestPostResultsRejectsBadAuth(t *testing.T) {
	tapi, _, _ := newAPI(t)

	for _, h := range []string{"", "Bearer wrong", "Basic x"} {
		args := []any{validBody()}
		if h != "" {
			args = append([]any{"Authorization: " + h}, args...)
		}
		resp := tapi.Post("/api/results", args...)
		assert.Equal(t, http.StatusUnauthorized, resp.Code, "auth %q", h)
	}
}

func TestPostResultsValidationReturns422(t *testing.T) {
	tapi, _, _ := newAPI(t)

	body := validBody()
	body["tags"] = map[string]any{"source": "test"} // missing required "name"
	resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusUnprocessableEntity, resp.Code, "body = %s", resp.Body.String())
}

// TestSubmitErrorNullRejected422 pins that an explicit `error: null` is rejected
// at decode (legacy marshmallow refuses nulls), even though huma maps a nil map
// the same as an absent field — the JSONObject presence tracking distinguishes.
func TestSubmitStoresAFailureWithNULCharacters(t *testing.T) {
	tapi, store, ctx := newAPI(t)
	body := validBody()
	delete(body, "stats")
	body["error"] = map[string]any{"stack\x00trace": []any{"signal\x00 11"}}

	resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)

	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())
	var out struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	stored, err := store.GetBenchmarkResultByID(ctx, out.ID)
	require.NoError(t, err)
	assert.JSONEq(t, `{"stacktrace":["signal 11"]}`, string(stored.Error))
}

func TestSubmitNamesTheFieldItCannotStore(t *testing.T) {
	tapi, _, _ := newAPI(t)
	// Random text, because PostgreSQL compresses index entries.
	random := func(n int) string {
		raw := make([]byte, n)
		_, _ = rand.Read(raw)
		return hex.EncodeToString(raw)[:n]
	}
	for _, tc := range []struct {
		field string
		set   func(body map[string]any)
		want  string
	}{
		{"nested value", func(b map[string]any) { b["context"] = map[string]any{"os": []any{"linux", "a\x00b"}} }, "context.os[1] must not contain NUL"},
		{"key", func(b map[string]any) { b["info"] = map[string]any{"a\x00b": 1} }, "keys of info must not contain NUL"},
		{"run", func(b map[string]any) { b["run_id"] = "a\x00b" }, "run_id must not contain NUL"},
		{"commit", func(b map[string]any) { b["github"].(map[string]any)["commit"] = "a\x00b" }, "github.commit must not contain NUL"},
		{"unit of a failure", func(b map[string]any) {
			b["error"] = map[string]any{"message": "failed"}
			b["stats"] = map[string]any{"data": []any{}, "unit": "\x00"}
		}, "stats.unit must not contain NUL"},
		{"long commit", func(b map[string]any) { b["github"].(map[string]any)["commit"] = random(51) }, "github.commit must be at most 50 characters"},
		{"long repository", func(b map[string]any) {
			b["github"].(map[string]any)["repository"] = "https://github.com/org/" + random(300)
		}, "github.repository must be at most 300 characters"},
		{"long branch", func(b map[string]any) { b["github"].(map[string]any)["branch"] = random(511) }, "github.branch must be at most 510 characters"},
		{"large tags", func(b map[string]any) { b["tags"] = map[string]any{"name": "bench", "log": random(6000)} }, "tags are too large"},
		{"large context", func(b map[string]any) { b["context"] = map[string]any{"cpuinfo": random(6000)} }, "context is too large"},
		{"long machine name", func(b map[string]any) { b["machine_info"].(map[string]any)["name"] = random(1100) }, "machine_info is too large"},
		{"long run", func(b map[string]any) { b["run_id"] = random(6000) }, "run_id is too long"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			body := validBody()
			tc.set(body)

			resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)

			assert.Equal(t, http.StatusUnprocessableEntity, resp.Code)
			assert.Contains(t, resp.Body.String(), tc.want)
		})
	}
}

func TestUpdateRefusesNULCharacters(t *testing.T) {
	tapi, _, _ := newAPI(t)
	id := seedResult(t, tapi, seedOpts{sha: "c1", ts: day(1), data: []float64{1}, runID: "run"})

	resp := tapi.Put("/api/benchmark-results/"+id, "Authorization: Bearer "+testToken,
		map[string]any{"change_annotations": map[string]any{"note": "a\x00b"}})

	assert.Equal(t, http.StatusUnprocessableEntity, resp.Code)
	assert.Contains(t, resp.Body.String(), "change_annotations.note must not contain NUL")
}

func TestSubmitErrorNullRejected422(t *testing.T) {
	tapi, _, _ := newAPI(t)

	body := validBody()
	body["error"] = nil // marshals to "error": null
	resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusUnprocessableEntity, resp.Code, "body = %s", resp.Body.String())
	assert.Contains(t, resp.Body.String(), "error: null is not allowed")
}

// TestPostResultsAuthDisabledBypass pins the dev bypass: with auth disabled, a
// request with no token still succeeds.
func TestPostResultsAuthDisabledBypass(t *testing.T) {
	pool, _ := dbtest.NewPool(t)
	store := db.NewStore(pool)
	h := api.NewHandler(service.NewIngester(store, commit.LocalProvider{}), service.NewReader(store), auth.New("", true, store, nil))
	_, tapi := humatest.New(t)
	h.Register(tapi)

	resp := tapi.Post("/api/results", validBody())
	require.Equal(t, http.StatusCreated, resp.Code, "auth disabled; body = %s", resp.Body.String())
}

// TestPostResultsDBTokenMatrix pins the Leaf 3a acceptance set against the
// real handler stack: db token ok, revoked db token 401, static env token ok
// (the operator bootstrap path).
func TestPostResultsDBTokenMatrix(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	h := api.NewHandler(service.NewIngester(store, commit.LocalProvider{}), service.NewReader(store), auth.New(testToken, false, store, nil))
	_, tapi := humatest.New(t)
	h.Register(tapi)

	userID := dbtest.SeedUser(t, ctx, pool)
	tok, err := auth.GenerateToken()
	require.NoError(t, err)
	id, err := store.CreateAPIToken(ctx, storage.InsertAPITokenParams{
		UserID: userID, Name: "matrix", TokenHash: tok.Hash, TokenPrefix: tok.Prefix,
		CreatedAt: time.Now().UTC(),
	})
	require.NoError(t, err)

	resp := tapi.Post("/api/results", "Authorization: Bearer "+tok.Plaintext, validBody())
	require.Equal(t, http.StatusCreated, resp.Code, "db token; body = %s", resp.Body.String())

	require.NoError(t, store.RevokeAPIToken(ctx, id, time.Now().UTC()))
	resp = tapi.Post("/api/results", "Authorization: Bearer "+tok.Plaintext, validBody())
	assert.Equal(t, http.StatusUnauthorized, resp.Code, "revoked db token")

	resp = tapi.Post("/api/results", "Authorization: Bearer "+testToken, validBody())
	assert.Equal(t, http.StatusCreated, resp.Code, "static env token")
}

// TestPostResultsSessionCookie pins that a valid session cookie authorizes a
// write with no Authorization header.
func TestPostResultsSessionCookie(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	userID := dbtest.SeedUser(t, ctx, pool)
	sessions := auth.NewSessionSigner("sek")
	h := api.NewHandler(service.NewIngester(store, commit.LocalProvider{}), service.NewReader(store), auth.New("", false, store, sessions))
	_, tapi := humatest.New(t)
	h.Register(tapi)

	value := sessions.Sign(userID, 0, time.Now().UTC().Add(time.Hour))
	resp := tapi.Post("/api/results", "Cookie: benchdb_session="+value, validBody())
	require.Equal(t, http.StatusCreated, resp.Code, "valid session; body = %s", resp.Body.String())

	expired := sessions.Sign(userID, 0, time.Now().UTC().Add(-time.Hour))
	resp = tapi.Post("/api/results", "Cookie: benchdb_session="+expired, validBody())
	assert.Equal(t, http.StatusUnauthorized, resp.Code, "expired session")
}

// TestSubmitNullAnnotationFieldsTreatedAsAbsent pins the approved parity
// deviation: an explicit null for optional_benchmark_info, validation, or
// change_annotations is accepted as absent (legacy 400s on null; the stored
// outcome is identical), and a PUT change_annotations of null is a no-op merge.
func TestSubmitNullAnnotationFieldsTreatedAsAbsent(t *testing.T) {
	tapi, store, ctx := newAPI(t)

	body := validBody()
	body["optional_benchmark_info"] = nil
	body["validation"] = nil
	body["change_annotations"] = nil
	resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusCreated, resp.Code, "body = %s", resp.Body.String())
	var out struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))

	row, err := store.GetBenchmarkResultByID(ctx, out.ID)
	require.NoError(t, err)
	assert.Nil(t, row.OptionalBenchmarkInfo)
	assert.Nil(t, row.Validation)
	assert.JSONEq(t, `{}`, string(row.ChangeAnnotations))

	putResp := tapi.Put("/api/benchmark-results/"+out.ID, "Authorization: Bearer "+testToken,
		map[string]any{"change_annotations": nil})
	require.Equal(t, http.StatusOK, putResp.Code, "body = %s", putResp.Body.String())
	row, err = store.GetBenchmarkResultByID(ctx, out.ID)
	require.NoError(t, err)
	assert.JSONEq(t, `{}`, string(row.ChangeAnnotations))

	// The no-op must also hold for NON-empty stored annotations: a null PUT
	// merges nothing and must not clear existing keys.
	id2 := submitWithChangeAnnotations(t, tapi, map[string]any{"keep": "old"})
	putResp = tapi.Put("/api/benchmark-results/"+id2, "Authorization: Bearer "+testToken,
		map[string]any{"change_annotations": nil})
	require.Equal(t, http.StatusOK, putResp.Code, "body = %s", putResp.Body.String())
	row2, err := store.GetBenchmarkResultByID(ctx, id2)
	require.NoError(t, err)
	assert.JSONEq(t, `{"keep":"old"}`, string(row2.ChangeAnnotations))
}

// submitWithChangeAnnotations posts a valid result carrying the given
// change_annotations and returns its id.
func submitWithChangeAnnotations(t *testing.T, tapi humatest.TestAPI, ca map[string]any) string {
	t.Helper()
	body := validBody()
	body["change_annotations"] = ca
	resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusCreated, resp.Code, "body = %s", resp.Body.String())
	var out struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	require.NotEmpty(t, out.ID)
	return out.ID
}

func TestPutResultMergesChangeAnnotations(t *testing.T) {
	tapi, _, _ := newAPI(t)
	id := submitWithChangeAnnotations(t, tapi, map[string]any{"keep": "old", "drop": "old"})

	body := map[string]any{"change_annotations": map[string]any{"drop": nil, "new": "val"}}
	resp := tapi.Put("/api/benchmark-results/"+id, "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusOK, resp.Code, "body = %s", resp.Body.String())

	// The response is the FULL result detail, with the merged annotations.
	var d service.ResultDetail
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &d))
	assert.Equal(t, id, d.ID)
	assert.Equal(t, map[string]any{"keep": "old", "new": "val"}, d.ChangeAnnotations)
}

func TestPutResultRejectsBadAuth(t *testing.T) {
	tapi, _, _ := newAPI(t)
	id := submitWithChangeAnnotations(t, tapi, map[string]any{"keep": "old"})

	body := map[string]any{"change_annotations": map[string]any{"new": "val"}}
	resp := tapi.Put("/api/benchmark-results/"+id, body)
	assert.Equal(t, http.StatusUnauthorized, resp.Code, "body = %s", resp.Body.String())
}

func TestPutResultNotFound(t *testing.T) {
	tapi, _, _ := newAPI(t)

	body := map[string]any{"change_annotations": map[string]any{"new": "val"}}
	resp := tapi.Put("/api/benchmark-results/no-such-id", "Authorization: Bearer "+testToken, body)
	assert.Equal(t, http.StatusNotFound, resp.Code, "body = %s", resp.Body.String())
}

func TestDeleteResult(t *testing.T) {
	// newReadAPI registers both the write and read handlers, so the follow-up GET
	// routes and confirms the row is gone.
	tapi, _ := newReadAPI(t)
	id, _ := submit(t, tapi)

	resp := tapi.Delete("/api/benchmark-results/"+id, "Authorization: Bearer "+testToken)
	require.Equal(t, http.StatusNoContent, resp.Code, "body = %s", resp.Body.String())
	assert.Empty(t, resp.Body.String(), "204 carries no body")

	resp = tapi.Get("/api/benchmark-results/" + id)
	assert.Equal(t, http.StatusNotFound, resp.Code, "body = %s", resp.Body.String())
}

func TestDeleteResultIdempotent404(t *testing.T) {
	tapi, _ := newReadAPI(t)
	id, _ := submit(t, tapi)

	resp := tapi.Delete("/api/benchmark-results/"+id, "Authorization: Bearer "+testToken)
	require.Equal(t, http.StatusNoContent, resp.Code, "body = %s", resp.Body.String())

	// Deleting the same id again is a 404.
	resp = tapi.Delete("/api/benchmark-results/"+id, "Authorization: Bearer "+testToken)
	assert.Equal(t, http.StatusNotFound, resp.Code, "body = %s", resp.Body.String())
}

func TestDeleteResultRejectsBadAuth(t *testing.T) {
	tapi, _ := newReadAPI(t)
	id, _ := submit(t, tapi)

	resp := tapi.Delete("/api/benchmark-results/" + id)
	require.Equal(t, http.StatusUnauthorized, resp.Code, "body = %s", resp.Body.String())

	// 401 happens before any db work: the row is still there.
	resp = tapi.Get("/api/benchmark-results/" + id)
	assert.Equal(t, http.StatusOK, resp.Code, "row should survive an unauthenticated delete; body = %s", resp.Body.String())
}

func TestPutBaselineOverride(t *testing.T) {
	tapi, _, _ := newAPI(t)
	var ids []string
	for k, v := range []float64{4, 6} {
		body := validBody()
		body["github"] = map[string]any{"commit": "baseline-" + string(rune('a'+k)), "repository": "https://github.com/org/repo"}
		body["timestamp"] = time.Date(2024, 1, 2, 3+k, 0, 0, 0, time.UTC).Format(time.RFC3339)
		body["stats"] = map[string]any{"data": []float64{v}, "unit": "s"}
		resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, body)
		require.Equal(t, http.StatusCreated, resp.Code, "body = %s", resp.Body.String())
		var out struct{ ID string }
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
		ids = append(ids, out.ID)
	}
	path := "/api/benchmark-results/" + ids[0] + "/baseline-override"
	body := map[string]any{"through_result_id": ids[1]}

	resp := tapi.Put(path, body)
	assert.Equal(t, http.StatusUnauthorized, resp.Code, "body = %s", resp.Body.String())

	resp = tapi.Put(path, "Authorization: Bearer "+testToken, body)
	require.Equal(t, http.StatusOK, resp.Code, "body = %s", resp.Body.String())
	var d service.ResultDetail
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &d))
	assert.Equal(t, map[string]any{"value": 5.0, "through_result_id": ids[1], "result_count": 2.0}, d.ChangeAnnotations["baseline_override"])

	resp = tapi.Put("/api/benchmark-results/"+ids[1]+"/baseline-override", "Authorization: Bearer "+testToken,
		map[string]any{"through_result_id": ids[0]})
	assert.Equal(t, http.StatusUnprocessableEntity, resp.Code, "body = %s", resp.Body.String())
}

// TestSubmitPreservesLargeNumericTags covers #355: JSON integer tags above
// 2^53 (about 9 quadrillion) must keep their exact digits instead of rounding
// through float64 and merging distinct benchmarks into one history.
func TestSubmitPreservesLargeNumericTags(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	reader := service.NewReader(store)
	_, tapi := humatest.New(t)
	api.NewHandler(service.NewIngester(store, commit.LocalProvider{}), reader, auth.New(testToken, false, store, nil)).Register(tapi)
	api.NewReadHandler(reader).Register(tapi)

	submitRaw := func(seedJSON, ctxIDJSON, runID, subKey string) *http.Response {
		t.Helper()
		extra := ""
		if subKey != "" {
			extra = `"submission_key": "` + subKey + `",`
		}
		raw := `{` + extra + `
			"tags": {"name": "seeded-bench", "seed": ` + seedJSON + `, "whole": 2.0, "frac": 1.5, "neg": -9007199254740993},
			"context": {"compiler": "gcc", "id": ` + ctxIDJSON + `},
			"machine_info": {"name": "m1"},
			"github": {"commit": "abc123", "repository": "https://github.com/org/repo"},
			"run_id": "` + runID + `",
			"timestamp": "2024-01-02T03:04:05Z",
			"stats": {"data": [1, 2, 3], "unit": "s"}
		}`
		return tapi.Post("/api/results", "Authorization: Bearer "+testToken, strings.NewReader(raw)).Result()
	}
	submitOK := func(seedJSON, ctxIDJSON, runID, subKey string) (id, fp string) {
		t.Helper()
		extra := ""
		if subKey != "" {
			extra = `"submission_key": "` + subKey + `",`
		}
		raw := `{` + extra + `
			"tags": {"name": "seeded-bench", "seed": ` + seedJSON + `, "whole": 2.0, "frac": 1.5, "neg": -9007199254740993},
			"context": {"compiler": "gcc", "id": ` + ctxIDJSON + `},
			"machine_info": {"name": "m1"},
			"github": {"commit": "abc123", "repository": "https://github.com/org/repo"},
			"run_id": "` + runID + `",
			"timestamp": "2024-01-02T03:04:05Z",
			"stats": {"data": [1, 2, 3], "unit": "s"}
		}`
		resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, strings.NewReader(raw))
		require.Equal(t, http.StatusCreated, resp.Code, "body = %s", resp.Body.String())
		var out struct {
			ID                 string `json:"id"`
			HistoryFingerprint string `json:"history_fingerprint"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
		return out.ID, out.HistoryFingerprint
	}

	id1, fp1 := submitOK("1700000000000000000", "1700000000000000000", "run-seed-0", "sub-seed")
	id2, fp2 := submitOK("1700000000000000001", "1700000000000000000", "run-seed-1", "")
	_, fp3 := submitOK("1700000000000000000", "1700000000000000001", "run-seed-2", "")
	assert.NotEqual(t, fp1, fp2, "adjacent integer tags above 2^53 must stay separate benchmarks")
	assert.NotEqual(t, fp1, fp3, "adjacent integer context values above 2^53 must stay separate series")

	// Reusing submission_key with an adjacent large integer must conflict (409), not replay.
	conflictResp := submitRaw("1700000000000000001", "1700000000000000000", "run-seed-0", "sub-seed")
	_ = conflictResp.Body.Close()
	assert.Equal(t, http.StatusConflict, conflictResp.StatusCode)

	// Reusing submission_key with equivalent numeric spelling (2 vs 2.0) replays cleanly.
	replayRaw := `{
		"submission_key": "sub-seed",
		"tags": {"name": "seeded-bench", "seed": 1700000000000000000e0, "whole": 2, "frac": 1.50, "neg": -9007199254740993},
		"context": {"compiler": "gcc", "id": 1700000000000000000.0},
		"machine_info": {"name": "m1"},
		"github": {"commit": "abc123", "repository": "https://github.com/org/repo"},
		"run_id": "run-seed-0",
		"timestamp": "2024-01-02T03:04:05Z",
		"stats": {"data": [1, 2, 3], "unit": "s"}
	}`
	replayResp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, strings.NewReader(replayRaw))
	require.Equal(t, http.StatusCreated, replayResp.Code, "equivalent numeric spelling must replay: %s", replayResp.Body.String())
	var replayed struct{ ID string }
	require.NoError(t, json.Unmarshal(replayResp.Body.Bytes(), &replayed))
	assert.Equal(t, id1, replayed.ID)

	// Scientific notation, high-precision decimals, and subnormal exponents keep exact digits.
	_, fpSci0 := submitOK("1700000000000000000e0", "1700000000000000000", "run-sci-0", "")
	_, fpSci1 := submitOK("1700000000000000001e0", "1700000000000000000", "run-sci-1", "")
	assert.Equal(t, fp1, fpSci0, "1700000000000000000e0 must match 1700000000000000000")
	assert.Equal(t, fp2, fpSci1, "1700000000000000001e0 must match 1700000000000000001")
	assert.NotEqual(t, fpSci0, fpSci1)

	_, fpPrec1 := submitOK("1", "1", "run-prec-1", "")
	_, fpPrec2 := submitOK("1.000000000000000001", "1", "run-prec-2", "")
	assert.NotEqual(t, fpPrec1, fpPrec2, "high-precision decimal must not collapse to 1")

	_, fpZero := submitOK("0", "1", "run-zero", "")
	_, fpTiny := submitOK("1e-500", "1", "run-tiny", "")
	assert.NotEqual(t, fpZero, fpTiny, "tiny positive exponent must not collapse to 0")

	// Extreme exponents and PostgreSQL scale limits return 4xx, never 500.
	for _, tc := range []struct {
		name   string
		ctxVal string
	}{
		{"negative_exponent_underflow", "1e-99999"},
		{"fractional_scale_overflow", "1.2e-16383"},
		{"trailing_zero_scale_overflow", "1.0e-16383"},
		{"zero_scale_overflow", "0e-99999"},
	} {
		badResp := submitRaw("1", tc.ctxVal, "run-bad-"+tc.name, "")
		_ = badResp.Body.Close()
		assert.Equal(t, http.StatusUnprocessableEntity, badResp.StatusCode, "%s (%s) must return 422", tc.name, tc.ctxVal)
	}
	overflowResp := submitRaw("1", "1e200000", "run-extreme-high", "")
	_ = overflowResp.Body.Close()
	assert.True(t, overflowResp.StatusCode == http.StatusBadRequest || overflowResp.StatusCode == http.StatusUnprocessableEntity,
		"extreme positive exponent must return 400 or 422, got %d", overflowResp.StatusCode)

	// Numbers that float64 represents losslessly keep their legacy tag string
	// so existing benchmark histories do not split.
	idLegacyFloat, _ := submitOK("1000000.5", "1", "run-legacy-float", "")
	respLegacyFloat := tapi.Get("/api/benchmark-results/" + idLegacyFloat)
	require.Equal(t, http.StatusOK, respLegacyFloat.Code, "body = %s", respLegacyFloat.Body.String())
	var legacyDetail service.ResultDetail
	require.NoError(t, json.Unmarshal(respLegacyFloat.Body.Bytes(), &legacyDetail))
	assert.Equal(t, "1.0000005e+06", legacyDetail.Tags["seed"])

	// Legacy submission_key hashes computed via float64 JSON decoding still
	// replay cleanly for unaffected payloads (including small scientific floats
	// and negative zero in stats.data).
	legacyPayload := `{
		"submission_key": "sub-legacy-float-compat",
		"tags": {"name": "legacy-hash-bench", "scale": 1000000.5, "small": 0.00001},
		"context": {"compiler": "gcc", "eps": 1e-7},
		"machine_info": {"name": "m1"},
		"github": {"commit": "abc123", "repository": "https://github.com/org/repo"},
		"run_id": "run-legacy-hash",
		"timestamp": "2024-01-02T03:04:05Z",
		"stats": {"data": [-0.0, 0.00001, 1e-7], "unit": "s"}
	}`
	legacyFirst := tapi.Post("/api/results", "Authorization: Bearer "+testToken, strings.NewReader(legacyPayload))
	require.Equal(t, http.StatusCreated, legacyFirst.Code, "body = %s", legacyFirst.Body.String())
	var legacyFirstOut struct{ ID string }
	require.NoError(t, json.Unmarshal(legacyFirst.Body.Bytes(), &legacyFirstOut))
	// Verify the stored hash matches the pre-change float64 canonicalization.
	var storedHash string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT submission_payload_sha256 FROM benchmark_result WHERE id = $1`, legacyFirstOut.ID).Scan(&storedHash))
	var legacyReq service.SubmitRequest
	require.NoError(t, json.Unmarshal([]byte(legacyPayload), &legacyReq))
	// Re-decode via pre-change encoding/json/v2 float64 semantics and hash.
	legacyMarshaled, err := jsonv2.Marshal(legacyReq)
	require.NoError(t, err)
	var floatObj map[string]any
	require.NoError(t, jsonv2.Unmarshal(legacyMarshaled, &floatObj))
	delete(floatObj, "submission_key")
	legacyCanon, err := jsonv2.Marshal(floatObj, jsonv2.Deterministic(true))
	require.NoError(t, err)
	expectedLegacySum := sha256.Sum256(legacyCanon)
	assert.Equal(t, hex.EncodeToString(expectedLegacySum[:]), storedHash,
		"submission payload hash must stay compatible with existing float64-hashed keys")

	for _, tc := range []struct {
		id      string
		wantTag string
		wantCtx string
	}{
		{id1, "1700000000000000000", "1700000000000000000"},
		{id2, "1700000000000000001", "1700000000000000000"},
	} {
		resp := tapi.Get("/api/benchmark-results/" + tc.id)
		require.Equal(t, http.StatusOK, resp.Code, "body = %s", resp.Body.String())
		var detail service.ResultDetail
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &detail))
		assert.Equal(t, tc.wantTag, detail.Tags["seed"])
		assert.Equal(t, "2", detail.Tags["whole"])
		assert.Equal(t, "1.5", detail.Tags["frac"])
		assert.Equal(t, "-9007199254740993", detail.Tags["neg"])
	}

	// MinInt64 tag exponent with a submission key must not overflow or return 500.
	minExpID, _ := submitOK("1e-9223372036854775808", "1", "run-min-int64-exp", "sub-min-int64-exp")
	assert.NotEmpty(t, minExpID)

	// GET preserves exact large integer digits in context too, including in
	// saved CI run reports.
	id3, _ := submitOK("1700000000000000000", "1700000000000000001", "run-ctx-exact", "")
	resp3 := tapi.Get("/api/benchmark-results/" + id3)
	require.Equal(t, http.StatusOK, resp3.Code, "body = %s", resp3.Body.String())
	compact := strings.ReplaceAll(strings.ReplaceAll(resp3.Body.String(), " ", ""), "\n", "")
	assert.Contains(t, compact, `"id":1700000000000000001`, "context read must preserve exact digits")

	runReports := service.NewRunReports(store, "")
	_, err = runReports.Finalize(ctx, "run-ctx-exact", []string{id3}, service.CIReportBaselineExplicitRun, "run-seed-0")
	require.NoError(t, err)
	savedReport, err := runReports.Get(ctx, "run-ctx-exact", 1)
	require.NoError(t, err)
	savedReportJSON, err := jsonv2.Marshal(savedReport)
	require.NoError(t, err)
	assert.Contains(t, string(savedReportJSON), `"id":1700000000000000001`,
		"saved CI report must preserve exact context digits")
	_, err = runReports.Reevaluate(ctx, "run-ctx-exact")
	require.NoError(t, err)
	reevalReport, err := runReports.Get(ctx, "run-ctx-exact", 2)
	require.NoError(t, err)
	reevalReportJSON, err := jsonv2.Marshal(reevalReport)
	require.NoError(t, err)
	assert.Contains(t, string(reevalReportJSON), `"id":1700000000000000001`,
		"reevaluated CI report must preserve exact context digits")
}

// TestReadsSurviveStoredFarFutureTimestampAndNonFiniteStats covers #334 and
// #366 for rows already stored before ingest validation: a result dated past
// year 9999 or carrying Infinity/NaN aggregates must not crash JSON encoding
// on result, list, run, series, benchmark, or history endpoints.
func TestReadsSurviveStoredFarFutureTimestampAndNonFiniteStats(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	reader := service.NewReader(store)
	_, tapi := humatest.New(t)
	api.NewHandler(service.NewIngester(store, commit.LocalProvider{}), reader, auth.New(testToken, false, store, nil)).Register(tapi)
	api.NewReadHandler(reader).Register(tapi)
	api.NewCIReportHandler(service.NewCIReporter(store, "")).Register(tapi)

	// New submissions with year 10000 or samples whose stdev overflows are
	// refused with 422.
	farFutureBody := validBody()
	farFutureBody["timestamp"] = "9999-12-31T23:59:59-12:00"
	resp := tapi.Post("/api/results", "Authorization: Bearer "+testToken, farFutureBody)
	assert.Equal(t, http.StatusUnprocessableEntity, resp.Code)

	hugeSamplesBody := validBody()
	hugeSamplesBody["stats"] = map[string]any{"data": []float64{1, 2, 1e308}, "unit": "s"}
	resp = tapi.Post("/api/results", "Authorization: Bearer "+testToken, hugeSamplesBody)
	assert.Equal(t, http.StatusUnprocessableEntity, resp.Code)

	// Simulate pre-existing rows stored directly in PostgreSQL before ingest
	// validation existed.
	caseID, err := store.GetOrCreateCase(ctx, "preexisting-extreme", []byte(`{}`))
	require.NoError(t, err)
	contextID, err := store.GetOrCreateContext(ctx, []byte(`{}`))
	require.NoError(t, err)
	infoID, err := store.GetOrCreateInfo(ctx, []byte(`{}`))
	require.NoError(t, err)
	hwID, err := store.GetOrCreateHardware(ctx, storage.InsertHardwareParams{
		Type: "machine", Name: "legacy-host", Hash: "legacy-host",
	})
	require.NoError(t, err)
	farFuture := time.Date(10000, 1, 1, 11, 59, 59, 0, time.UTC)
	sha := "abcdef1234567890abcdef1234567890abcdef12"
	repo := "https://github.com/org/repo"
	commitID, err := store.GetOrCreateCommit(ctx, storage.InsertCommitParams{
		Sha: sha, Repository: repo, Timestamp: &farFuture, ForkPointSha: &sha,
	})
	require.NoError(t, err)
	fp := "preexisting-extreme-fp"
	posInf := math.Inf(1)
	nanVal := math.NaN()
	unit := "s"
	resultID, err := store.InsertBenchmarkResult(ctx, storage.InsertBenchmarkResultParams{
		CaseID: caseID, ContextID: contextID, InfoID: infoID, HardwareID: hwID,
		RunID: "legacy-extreme-run", RunTags: []byte(`{}`),
		CommitID: &commitID, CommitRepoUrl: repo, HistoryFingerprint: fp,
		Timestamp: farFuture, Unit: &unit,
		Data:  []*float64{new(1.0), new(2.0), &posInf},
		Mean:  &posInf,
		Stdev: &posInf,
		Iqr:   &nanVal,
		Min:   new(1.0),
		Max:   new(1e308),
	})
	require.NoError(t, err)

	// Also seed a second series with a negative-year timestamp to verify lower
	// bound clamping and series cursor pagination past year 10000.
	case2ID, err := store.GetOrCreateCase(ctx, "preexisting-ancient", []byte(`{}`))
	require.NoError(t, err)
	ancient := time.Date(-5, 1, 1, 0, 0, 0, 0, time.UTC)
	sha2 := "1234567890abcdef1234567890abcdef12345678"
	commit2ID, err := store.GetOrCreateCommit(ctx, storage.InsertCommitParams{
		Sha: sha2, Repository: repo, Timestamp: &ancient, ForkPointSha: &sha2,
	})
	require.NoError(t, err)
	ancientID, err := store.InsertBenchmarkResult(ctx, storage.InsertBenchmarkResultParams{
		CaseID: case2ID, ContextID: contextID, InfoID: infoID, HardwareID: hwID,
		RunID: "legacy-ancient-run", RunTags: []byte(`{}`),
		CommitID: &commit2ID, CommitRepoUrl: repo, HistoryFingerprint: "preexisting-ancient-fp",
		Timestamp: ancient, Unit: &unit,
		Data: []*float64{new(2.0), new(3.0), new(4.0)},
		Mean: new(3.0),
	})
	require.NoError(t, err)

	// Drain benchmark verdicts so /api/benchmarks has materialized rows for
	// both out-of-range commits too.
	verdicts := service.NewVerdicts(store, 0)
	for {
		claimed, err := verdicts.Process(ctx)
		require.NoError(t, err)
		if claimed == 0 {
			break
		}
	}

	// 1. Result detail: 200 OK, non-finite stats/data omitted as null, timestamps clamped.
	resp = tapi.Get("/api/benchmark-results/" + resultID)
	require.Equal(t, http.StatusOK, resp.Code, "result detail: %s", resp.Body.String())
	var detail service.ResultDetail
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &detail))
	assert.Nil(t, detail.Stats.Mean, "infinite mean must be omitted")
	assert.Nil(t, detail.Stats.Stdev, "infinite stdev must be omitted")
	assert.Nil(t, detail.Stats.Iqr, "NaN iqr must be omitted")
	require.NotNil(t, detail.Stats.Min)
	assert.InDelta(t, 1.0, *detail.Stats.Min, 0)
	assert.Equal(t, 9999, detail.Timestamp.Year())
	require.NotNil(t, detail.Commit)
	require.NotNil(t, detail.Commit.Timestamp)
	assert.Equal(t, 9999, detail.Commit.Timestamp.Year())

	ancientResp := tapi.Get("/api/benchmark-results/" + ancientID)
	require.Equal(t, http.StatusOK, ancientResp.Code, "ancient detail: %s", ancientResp.Body.String())
	var ancientDetail service.ResultDetail
	require.NoError(t, json.Unmarshal(ancientResp.Body.Bytes(), &ancientDetail))
	assert.Equal(t, 0, ancientDetail.Timestamp.Year(), "negative year must clamp to year 0")

	// 2. Shared listing, history, trends, and CI report endpoints return 200 with
	// valid JSON and actually include the sanitized fixture rows.
	for _, tc := range []struct {
		endpoint string
		mustHave string
	}{
		{"/api/benchmark-results", resultID},
		{"/api/runs/recent", "legacy-extreme-run"},
		{"/api/series", fp},
		{"/api/benchmarks", detail.BenchmarkID},
		{"/api/history/" + resultID, resultID},
		{"/api/history?fingerprint=" + fp, resultID},
		{"/api/benchmarks/" + detail.BenchmarkID, resultID},
		{"/api/trends?repository=" + repo + "&hardware=legacy-host&name=preexisting-extreme", resultID},
		{"/api/ci/report?run_ids=legacy-extreme-run", "legacy-extreme-run"},
	} {
		resp := tapi.Get(tc.endpoint)
		require.Equal(t, http.StatusOK, resp.Code, "%s: %s", tc.endpoint, resp.Body.String())
		assert.True(t, json.Valid(resp.Body.Bytes()), "%s returned invalid JSON", tc.endpoint)
		assert.Contains(t, resp.Body.String(), tc.mustHave, "%s must include fixture row", tc.endpoint)
	}

	// 3. Series pagination cursor round-trips losslessly across a year-10000 row.
	page1Resp := tapi.Get("/api/series?page_size=1")
	require.Equal(t, http.StatusOK, page1Resp.Code, page1Resp.Body.String())
	var page1 struct {
		Series         []service.SeriesListItem `json:"series"`
		NextPageCursor *string                  `json:"next_page_cursor"`
	}
	require.NoError(t, json.Unmarshal(page1Resp.Body.Bytes(), &page1))
	require.Len(t, page1.Series, 1)
	assert.Equal(t, fp, page1.Series[0].HistoryFingerprint)
	require.NotNil(t, page1.NextPageCursor)

	page2Resp := tapi.Get("/api/series?page_size=1&cursor=" + *page1.NextPageCursor)
	require.Equal(t, http.StatusOK, page2Resp.Code, page2Resp.Body.String())
	var page2 struct {
		Series []service.SeriesListItem `json:"series"`
	}
	require.NoError(t, json.Unmarshal(page2Resp.Body.Bytes(), &page2))
	require.Len(t, page2.Series, 1)
	assert.Equal(t, "preexisting-ancient-fp", page2.Series[0].HistoryFingerprint)
}
