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
	val := s.Sign("user-123", now.Add(time.Hour))

	uid, err := s.Verify(val, now)
	require.NoError(t, err)
	assert.Equal(t, "user-123", uid)
}

func TestSessionSignerRejectsExpired(t *testing.T) {
	s := auth.NewSessionSigner("sek")
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, time.UTC)
	val := s.Sign("user-123", now.Add(-time.Second))

	_, err := s.Verify(val, now)
	assert.Error(t, err)
}

func TestSessionSignerRejectsWrongSecret(t *testing.T) {
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, time.UTC)
	val := auth.NewSessionSigner("sek").Sign("u", now.Add(time.Hour))
	_, err := auth.NewSessionSigner("different").Verify(val, now)
	assert.Error(t, err)
}

func TestSessionSignerVerifyClaimsPreservesIssueTimeAndRejectsLegacyFormat(t *testing.T) {
	now := time.Date(2026, 6, 12, 12, 0, 0, 123456000, time.UTC)
	s := auth.NewSessionSigner("sek")
	val := s.SignAt("user-123", now, now.Add(time.Hour))

	claims, err := s.VerifyClaims(val, now)
	require.NoError(t, err)
	assert.Equal(t, "user-123", claims.UserID)
	assert.Equal(t, now, claims.IssuedAt)
	assert.Equal(t, now.Add(time.Hour).Truncate(time.Second), claims.ExpiresAt)

	// Legacy two-field payload (userID|exp) without iat is rejected so it
	// cannot bypass sessions_valid_after.
	legacy := auth.NewSigner("sek").Sign([]byte("user-123|1893456000"))
	_, err = s.VerifyClaims(legacy, now)
	assert.ErrorIs(t, err, auth.ErrInvalidSession)
}
