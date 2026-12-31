package serverapp

import (
	"context"
	"encoding/json/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/daemon"
	"go.kenn.io/kit/hometest"
	"go.kenn.io/kit/stacktest"

	"go.kenn.io/benchdb/internal/dbtest"
)

const runtimeTestSecret = "operator-token-for-the-runtime-test"

// startRun runs the server and returns a function that stops it.
func startRun(t *testing.T, addr string, prepare func()) func() {
	t.Helper()
	pool, ctx := dbtest.NewPool(t)
	extensions := os.Getenv("BENCHDB_DUCKDB_EXTENSION_DIR")
	isolateLoadConfigEnv(t)
	t.Setenv("BENCHDB_DB_URL", pool.Config().ConnString())
	t.Setenv("BENCHDB_DUCKDB_EXTENSION_DIR", extensions)
	t.Setenv("BENCHDB_API_TOKEN", runtimeTestSecret)
	t.Setenv("BENCHDB_INTENDED_BASE_URL", "https://example.com/tools/bench")
	t.Setenv("BENCHDB_ADDR", addr)
	for _, key := range []string{"BENCHDB_ARTIFACT_BUCKET", "BENCHDB_SEED", "BENCHDB_INIT_SCHEMA", "BENCHDB_SEED_DEV_TOKEN"} {
		t.Setenv(key, "")
	}
	if prepare != nil {
		prepare()
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	stopped := false
	stop := func() {
		cancel()
		if stopped {
			return
		}
		stopped = true
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(15 * time.Second):
			stacktest.Dump(t)
			assert.Fail(t, "server did not stop")
		}
	}
	t.Cleanup(stop)
	go func() { done <- Run(runCtx) }()
	return stop
}

func TestRunPublishesItsEphemeralAddressUntilShutdown(t *testing.T) {
	stop := startRun(t, "127.0.0.1:0", nil)
	config, err := os.UserConfigDir()
	require.NoError(t, err)
	store := daemon.RuntimeStore{Dir: filepath.Join(config, "benchdb", "runtime")}
	var records []daemon.RuntimeRecord
	require.Eventually(t, func() bool {
		records, err = store.List()
		return err == nil && len(records) == 1
	}, 20*time.Second, 50*time.Millisecond)

	record := records[0]
	assert.Equal(t, "benchdb", record.Service)
	assert.Equal(t, os.Getpid(), record.PID)
	assert.NotEmpty(t, record.Version)
	host, port, err := net.SplitHostPort(record.Address)
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1", host)
	assert.NotEqual(t, "0", port)
	assert.Equal(t, "/tools/bench", record.Metadata["base_path"])
	assert.Equal(t, "http://"+record.Address+"/tools/bench", record.Metadata["base_url"])
	raw, err := os.ReadFile(record.SourcePath)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), runtimeTestSecret)
	assert.NotContains(t, record.Metadata, "token_path")

	response, err := get(t, &http.Client{Timeout: 15 * time.Second}, record.Metadata["base_url"]+"/api/ping")
	require.NoError(t, err)
	defer response.Body.Close()
	var ping daemon.PingInfo
	require.NoError(t, json.UnmarshalRead(response.Body, &ping))
	assert.Equal(t, daemon.PingInfo{OK: true, Service: "benchdb", Version: record.Version, PID: record.PID}, ping)

	stop()
	assert.NoFileExists(t, record.SourcePath)
}

func TestRunServesWithoutAWritableConfigDirectory(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	startRun(t, address, func() {
		// A file in the place of the directory fails for every user, root included.
		config, err := os.UserConfigDir()
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(config), 0o700))
		require.NoError(t, os.WriteFile(config, nil, 0o600))
	})

	client := &http.Client{Timeout: 15 * time.Second}
	require.Eventually(t, func() bool {
		response, err := get(t, client, "http://"+address+"/tools/bench/api/ping")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		return response.StatusCode == http.StatusOK
	}, 20*time.Second, 50*time.Millisecond)
}

func TestPublishRuntimeRecordsADialableAddress(t *testing.T) {
	hometest.Isolate(t)
	config, err := os.UserConfigDir()
	require.NoError(t, err)
	unpublish, err := publishRuntime(&net.TCPAddr{IP: net.IPv4zero, Port: 8080}, "")
	require.NoError(t, err)
	records, err := daemon.RuntimeStore{Dir: filepath.Join(config, "benchdb", "runtime")}.List()
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, "127.0.0.1:8080", records[0].Address)
	assert.Equal(t, "http://127.0.0.1:8080", records[0].Metadata["base_url"])
	require.NoError(t, unpublish())
}
