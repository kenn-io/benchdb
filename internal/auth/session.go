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
	UserID string
	// Version is the user's session version at sign-in. Raising the user's
	// version ends the session, whatever the servers' clocks say.
	Version int64
}

// SessionSigner mints and verifies HMAC-signed session cookie values carrying
// a user id, session version, and expiry (Unix seconds).
type SessionSigner struct {
	signer *Signer
}

// NewSessionSigner builds a SessionSigner over the given secret.
func NewSessionSigner(secret string) *SessionSigner {
	return &SessionSigner{signer: NewSigner(secret)}
}

// Sign returns a signed session value for userID at the given session version,
// valid until expires.
func (s *SessionSigner) Sign(userID string, version int64, expires time.Time) string {
	return s.signer.Sign([]byte(
		userID + "|" + strconv.FormatInt(version, 10) + "|" + strconv.FormatInt(expires.Unix(), 10),
	))
}

// Verify checks the signature and expiry (against now) and returns the
// verified session claims.
func (s *SessionSigner) Verify(value string, now time.Time) (SessionClaims, error) {
	payload, err := s.signer.Verify(value)
	if err != nil {
		return SessionClaims{}, err
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 3 || parts[0] == "" {
		return SessionClaims{}, ErrInvalidSession
	}
	version, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return SessionClaims{}, ErrInvalidSession
	}
	expSec, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return SessionClaims{}, ErrInvalidSession
	}
	if now.After(time.Unix(expSec, 0)) {
		return SessionClaims{}, ErrInvalidSession
	}
	return SessionClaims{UserID: parts[0], Version: version}, nil
}
