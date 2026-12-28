package api

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/storage"
)

func TestCodeStoreSweepsExpiredOnIssue(t *testing.T) {
	cs := newCodeStore()
	now := time.Date(2026, 6, 13, 12, 0, 0, 0, time.UTC)

	cs.issueAt(storage.Login{UserID: "u1"}, now) // never redeemed; expires at now+codeTTL

	// A later issue (after the first code expired) sweeps the stale entry, so an
	// abandoned login cannot accumulate in the map.
	cs.issueAt(storage.Login{UserID: "u2"}, now.Add(codeTTL+time.Second))

	cs.mu.Lock()
	n := len(cs.entries)
	cs.mu.Unlock()
	assert.Equal(t, 1, n, "expired entry swept on the next issue")
}

func TestCodeStoreIssueRedeemSingleUse(t *testing.T) {
	cs := newCodeStore()
	now := time.Date(2026, 6, 13, 12, 0, 0, 0, time.UTC)

	login := storage.Login{UserID: "user-1", SessionVersion: 3}
	code := cs.issueAt(login, now)
	require.NotEmpty(t, code)

	got, ok := cs.redeemAt(code, now.Add(time.Second))
	require.True(t, ok)
	assert.Equal(t, login, got)

	// Single use: a second redeem fails.
	_, ok = cs.redeemAt(code, now.Add(time.Second))
	assert.False(t, ok, "code is single-use")
}

func TestCodeStoreExpiredCodeIsConsumed(t *testing.T) {
	// An expired code must still be deleted on the redeem attempt (no lingering
	// state), so a later in-window retry of the same value also fails.
	cs := newCodeStore()
	now := time.Date(2026, 6, 13, 12, 0, 0, 0, time.UTC)
	code := cs.issueAt(storage.Login{UserID: "user-1"}, now)

	_, ok := cs.redeemAt(code, now.Add(codeTTL+time.Second))
	require.False(t, ok)
	_, ok = cs.redeemAt(code, now.Add(time.Second)) // earlier "now", still gone
	assert.False(t, ok, "expired code was consumed, not left behind")
}
