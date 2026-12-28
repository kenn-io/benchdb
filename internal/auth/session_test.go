package auth_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/auth"
)

func TestSessionSignerRoundTrip(t *testing.T) {
	s := auth.NewSessionSigner("sek")
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, time.UTC)
	val := s.Sign("user-123", 7, now.Add(time.Hour))

	claims, err := s.Verify(val, now)
	require.NoError(t, err)
	assert.Equal(t, auth.SessionClaims{UserID: "user-123", Version: 7}, claims)
}

func TestSessionSignerRejectsExpired(t *testing.T) {
	s := auth.NewSessionSigner("sek")
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, time.UTC)
	val := s.Sign("user-123", 0, now.Add(-time.Second))

	_, err := s.Verify(val, now)
	assert.Error(t, err)
}

func TestSessionSignerRejectsWrongSecret(t *testing.T) {
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, time.UTC)
	val := auth.NewSessionSigner("sek").Sign("u", 0, now.Add(time.Hour))
	_, err := auth.NewSessionSigner("different").Verify(val, now)
	assert.Error(t, err)
}

func TestSessionSignerRejectsCookieWithoutVersion(t *testing.T) {
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, time.UTC)
	old := auth.NewSigner("sek").Sign([]byte("user-123|1893456000"))
	_, err := auth.NewSessionSigner("sek").Verify(old, now)
	assert.ErrorIs(t, err, auth.ErrInvalidSession)
}
