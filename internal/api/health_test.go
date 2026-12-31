package api_test

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/api"
)

func TestHealthPing(t *testing.T) {
	_, tapi := humatest.New(t)
	api.RegisterHealth(tapi)

	resp := tapi.Get("/api/ping")
	require.Equal(t, http.StatusOK, resp.Code, "body = %s", resp.Body.String())
	var out map[string]any
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	assert.Equal(t, "ok", out["status"])
	assert.Contains(t, out, "revision", "clients read the server's build revision from ping")
	assert.Equal(t, true, out["ok"])
	assert.Equal(t, "benchdb", out["service"])
	assert.EqualValues(t, os.Getpid(), out["pid"])
	assert.NotEmpty(t, out["version"])
}
