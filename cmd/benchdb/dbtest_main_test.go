package main

import (
	"os"
	"path/filepath"
	"testing"

	"go.kenn.io/benchdb/internal/dbtest"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == credentialHelperArg {
		os.Exit(credentialHelper(os.Args[2], os.Args[3]))
	}
	if len(os.Args) > 1 && os.Args[1] == remoteSubprocessArg {
		os.Exit(run(os.Args[2:], os.Stdout, os.Stderr))
	}
	// Tests must not read the server or tokens that a developer chose or saved.
	_ = os.Unsetenv("BENCHDB_SERVER_URL")
	credentialsPathFn = func() (string, error) {
		return filepath.Join("testdata", "no-user-config", "credentials.json"), nil
	}
	dbtest.Main(m)
}
