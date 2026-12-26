package auth

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// SessionCookieName is the name of the signed session cookie.
const SessionCookieName = "benchdb_session"

// SessionMaxAge is how long a freshly minted session is valid.
const SessionMaxAge = 30 * 24 * time.Hour

// ErrInvalidSession is returned when a session value is malformed or expired.
var ErrInvalidSession = errors.New("invalid session")

// SessionClaims are the verified claims carried by a signed session cookie.
type SessionClaims struct {
	UserID    string
	IssuedAt  time.Time
	ExpiresAt time.Time
}

// SessionSigner mints and verifies HMAC-signed session cookie values carrying
// a user id, issue timestamp (UTC microseconds), and expiry (Unix seconds).
type SessionSigner struct {
	signer *Signer
}

// NewSessionSigner builds a SessionSigner over the given secret.
func NewSessionSigner(secret string) *SessionSigner {
	return &SessionSigner{signer: NewSigner(secret)}
}

// Sign returns a signed session value for userID issued now and valid until
// expires.
func (s *SessionSigner) Sign(userID string, expires time.Time) string {
	return s.SignAt(userID, time.Now().UTC(), expires)
}

// SignAt returns a signed session value for userID issued at issuedAt (UTC,
// microsecond precision) and valid until expires.
func (s *SessionSigner) SignAt(userID string, issuedAt, expires time.Time) string {
	iat := issuedAt.UTC().Truncate(time.Microsecond)
	return s.signer.Sign([]byte(
		userID + "|" + strconv.FormatInt(iat.UnixMicro(), 10) + "|" + strconv.FormatInt(expires.Unix(), 10),
	))
}

// Verify checks the signature and expiry (against now) and returns the user id.
func (s *SessionSigner) Verify(value string, now time.Time) (string, error) {
	claims, err := s.VerifyClaims(value, now)
	if err != nil {
		return "", err
	}
	return claims.UserID, nil
}

// VerifyClaims checks the signature and expiry (against now) and returns the
// verified session claims.
func (s *SessionSigner) VerifyClaims(value string, now time.Time) (SessionClaims, error) {
	payload, err := s.signer.Verify(value)
	if err != nil {
		return SessionClaims{}, err
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 3 || parts[0] == "" {
		return SessionClaims{}, ErrInvalidSession
	}
	iatMicro, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return SessionClaims{}, ErrInvalidSession
	}
	expSec, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return SessionClaims{}, ErrInvalidSession
	}
	expiresAt := time.Unix(expSec, 0).UTC()
	if now.After(expiresAt) {
		return SessionClaims{}, ErrInvalidSession
	}
	return SessionClaims{
		UserID:    parts[0],
		IssuedAt:  time.UnixMicro(iatMicro).UTC(),
		ExpiresAt: expiresAt,
	}, nil
}
