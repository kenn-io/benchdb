package api

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/storage"
)

// codeTTL bounds an unredeemed CLI login code. It is deliberately short: the
// CLI redeems it over its own connection within seconds of the loopback
// redirect.
const codeTTL = 60 * time.Second

type codeEntry struct {
	login   storage.Login
	expires time.Time
}

// CLICodeStore issues and consumes the short-lived one-time codes used by the
// CLI loopback login exchange.
type CLICodeStore interface {
	Issue(ctx context.Context, login storage.Login) (string, error)
	Redeem(ctx context.Context, code string) (storage.Login, bool, error)
}

// CodeStore is an in-process map of one-time CLI login codes to logins.
// Codes are single-use (deleted on redeem) and short-lived. Production uses
// DBCodeStore; this implementation is for tests and schema/spec-only wiring.
type CodeStore struct {
	mu      sync.Mutex
	entries map[string]codeEntry
}

func newCodeStore() *CodeStore {
	return &CodeStore{entries: make(map[string]codeEntry)}
}

// NewCodeStore builds an empty code store.
func NewCodeStore() *CodeStore { return newCodeStore() }

// Issue mints a fresh single-use code for the user, valid for codeTTL.
func (c *CodeStore) Issue(_ context.Context, login storage.Login) (string, error) {
	return c.issueAt(login, time.Now().UTC()), nil
}

func (c *CodeStore) issueAt(login storage.Login, now time.Time) string {
	code := auth.RandomToken()
	c.mu.Lock()
	c.sweepLocked(now)
	c.entries[code] = codeEntry{login: login, expires: now.Add(codeTTL)}
	c.mu.Unlock()
	return code
}

// sweepLocked deletes expired entries. The caller must hold c.mu. Sweeping on
// every issue bounds the map to the codes issued within one codeTTL window, so
// abandoned (never-redeemed) logins cannot leak memory indefinitely.
func (c *CodeStore) sweepLocked(now time.Time) {
	for code, e := range c.entries {
		if now.After(e.expires) {
			delete(c.entries, code)
		}
	}
}

// Redeem consumes a code and returns its login, or ok false when the code
// is unknown, expired, or already used.
func (c *CodeStore) Redeem(_ context.Context, code string) (storage.Login, bool, error) {
	login, ok := c.redeemAt(code, time.Now().UTC())
	return login, ok, nil
}

func (c *CodeStore) redeemAt(code string, now time.Time) (storage.Login, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[code]
	if !ok {
		return storage.Login{}, false
	}
	delete(c.entries, code) // single use, even if expired
	if now.After(e.expires) {
		return storage.Login{}, false
	}
	return e.login, true
}

// SharedCodeStore is the DB surface DBCodeStore needs. *db.Store satisfies it.
type SharedCodeStore interface {
	DeleteExpiredCLILoginCodes(ctx context.Context, now time.Time) error
	InsertCLILoginCode(ctx context.Context, codeHash string, login storage.Login, createdAt, expiresAt time.Time) error
	RedeemCLILoginCode(ctx context.Context, codeHash string, now time.Time) (storage.Login, bool, error)
}

// DBCodeStore stores one-time CLI login codes in Postgres so cli-start and
// cli-exchange can land on different server replicas.
type DBCodeStore struct {
	store SharedCodeStore
}

// NewDBCodeStore builds a shared code store backed by the app database.
func NewDBCodeStore(store SharedCodeStore) *DBCodeStore { return &DBCodeStore{store: store} }

// Issue mints a fresh plaintext code, stores only its hash, and sweeps expired
// codes from prior abandoned login attempts.
func (s *DBCodeStore) Issue(ctx context.Context, login storage.Login) (string, error) {
	if s == nil || s.store == nil {
		return "", errors.New("CLI code store is not configured")
	}
	now := time.Now().UTC()
	if err := s.store.DeleteExpiredCLILoginCodes(ctx, now); err != nil {
		return "", fmt.Errorf("sweep expired CLI login codes: %w", err)
	}
	code := auth.RandomToken()
	if err := s.store.InsertCLILoginCode(ctx, auth.HashToken(code), login, now, now.Add(codeTTL)); err != nil {
		return "", fmt.Errorf("store CLI login code: %w", err)
	}
	return code, nil
}

// Redeem consumes a code and returns its login, or ok false when the
// code is unknown, expired, or already redeemed.
func (s *DBCodeStore) Redeem(ctx context.Context, code string) (storage.Login, bool, error) {
	if s == nil || s.store == nil {
		return storage.Login{}, false, errors.New("CLI code store is not configured")
	}
	login, ok, err := s.store.RedeemCLILoginCode(ctx, auth.HashToken(code), time.Now().UTC())
	if err != nil {
		return storage.Login{}, false, fmt.Errorf("redeem CLI login code: %w", err)
	}
	return login, ok, nil
}
