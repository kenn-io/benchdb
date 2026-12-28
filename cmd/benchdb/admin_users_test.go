package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/storage"
)

func TestAdminUsersDisableAndEnableLifecycle(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	t.Setenv("BENCHDB_DB_URL", pool.Config().ConnString())

	store := db.NewStore(pool)
	userID, err := store.GetOrCreateUserByEmail(ctx, "former@example.com", "Former Member", "!")
	require.NoError(t, err)
	tok, err := auth.GenerateToken()
	require.NoError(t, err)
	_, err = store.CreateAPIToken(ctx, storage.InsertAPITokenParams{
		UserID: userID, Name: "ci", TokenHash: tok.Hash, TokenPrefix: tok.Prefix, CreatedAt: time.Now().UTC(),
	})
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	cmd := newRootCommand(&stdout, &stderr)
	cmd.SetArgs([]string{"admin", "users", "disable", "--email", "former@example.com", "--format", "json"})
	require.NoError(t, cmd.ExecuteContext(ctx), stderr.String())

	var out adminUserDisableOutput
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &out))
	assert.Equal(t, userID, out.UserID)
	assert.Equal(t, "former@example.com", out.Email)
	assert.Equal(t, int64(1), out.RevokedTokens)
	assert.False(t, out.DisabledAt.IsZero())

	// Minting a token for a disabled user is refused.
	stdout.Reset()
	stderr.Reset()
	cmd = newRootCommand(&stdout, &stderr)
	cmd.SetArgs([]string{"admin", "tokens", "create", "--email", "former@example.com", "--token-name", "new"})
	err = cmd.ExecuteContext(ctx)
	require.ErrorContains(t, err, "disabled")

	// Re-enabling clears disabled_at and allows minting a fresh token.
	stdout.Reset()
	stderr.Reset()
	cmd = newRootCommand(&stdout, &stderr)
	cmd.SetArgs([]string{"admin", "users", "enable", "--email", "former@example.com"})
	require.NoError(t, cmd.ExecuteContext(ctx), stderr.String())
	assert.Contains(t, stdout.String(), "enabled user former@example.com")

	stdout.Reset()
	stderr.Reset()
	cmd = newRootCommand(&stdout, &stderr)
	cmd.SetArgs([]string{"admin", "tokens", "create", "--email", "former@example.com", "--token-name", "fresh"})
	require.NoError(t, cmd.ExecuteContext(ctx), stderr.String())
}

func TestAdminUsersDisableRejectsUnknownEmail(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	t.Setenv("BENCHDB_DB_URL", pool.Config().ConnString())

	var stdout, stderr bytes.Buffer
	cmd := newRootCommand(&stdout, &stderr)
	cmd.SetArgs([]string{"admin", "users", "disable", "--email", "nobody@example.com"})
	err := cmd.ExecuteContext(ctx)
	require.ErrorContains(t, err, "not found")
}
