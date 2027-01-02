package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/api"
	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/oidcauth/oidctestsupport"
	"go.kenn.io/benchdb/internal/storage"
)

const testSessionSecret = "test-session-secret"

func newAuthHandler(t *testing.T, iss *oidctestsupport.Issuer) (*api.AuthHandler, *db.Store, context.Context) {
	return newAuthHandlerWithAuthDisabled(t, iss, false)
}

func newAuthHandlerWithAuthDisabled(t *testing.T, iss *oidctestsupport.Issuer, authDisabled bool) (*api.AuthHandler, *db.Store, context.Context) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	h := api.NewAuthHandler(
		iss.Client(t), store,
		auth.NewSessionSigner(testSessionSecret), auth.NewSigner(testSessionSecret),
		false, "https://benchdb.example", api.NewDBCodeStore(store), authDisabled,
	)
	return h, store, ctx
}

func registerAuth(t *testing.T, h *api.AuthHandler) humatest.TestAPI {
	_, tapi := humatest.New(t)
	h.Register(tapi)
	return tapi
}

func TestLoginRedirectsAndSetsPendingCookie(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, _, _ := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	resp := tapi.Get("/api/auth/login")
	require.Equal(t, http.StatusFound, resp.Code)
	loc, err := url.Parse(resp.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "S256", loc.Query().Get("code_challenge_method"))
	assert.NotEmpty(t, loc.Query().Get("state"))

	setCookie := resp.Header().Get("Set-Cookie")
	assert.Contains(t, setCookie, "benchdb_pending=")
	assert.Contains(t, setCookie, "HttpOnly")
}

func TestCallbackCreatesUserAndSetsSession(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, store, ctx := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	// Craft the pending cookie directly (the test owns the secret), so we know
	// the nonce the issuer must echo.
	pending := api.SignPendingForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier")
	iss.SetNextIDToken(map[string]any{"nonce": "the-nonce", "email": "new@example.com", "name": "New User"})

	resp := tapi.Get("/api/auth/callback?state=the-state&code=xyz",
		"Cookie: benchdb_pending="+pending)
	require.Equal(t, http.StatusFound, resp.Code, "body=%s", resp.Body.String())

	set := resp.Header().Get("Set-Cookie")
	assert.Contains(t, set, "benchdb_session=")

	// The user now exists.
	id, err := store.GetOrCreateUserByEmail(ctx, "new@example.com", "x", "!")
	require.NoError(t, err)
	row, err := store.GetUserByID(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "New User", row.Name)
}

func TestCallbackRejectsStateMismatch(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, _, _ := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	// The issuer echoes the matching nonce, so the state check is the only
	// thing that can produce the 400 (otherwise the test would pass even if the
	// state check regressed, on the empty-nonce mismatch instead).
	pending := api.SignPendingForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier")
	iss.SetNextIDToken(map[string]any{"nonce": "the-nonce"})
	resp := tapi.Get("/api/auth/callback?state=WRONG&code=xyz", "Cookie: benchdb_pending="+pending)
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestCallbackRejectsMissingOrForgedPendingCookie(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, _, _ := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	// No pending cookie at all: the callback cannot trust the state/nonce, so
	// it must reject before any code exchange.
	resp := tapi.Get("/api/auth/callback?state=the-state&code=xyz")
	assert.Equal(t, http.StatusBadRequest, resp.Code, "missing pending cookie")

	// A pending cookie signed with the wrong secret must not verify.
	forged := api.SignPendingForTest("wrong-secret", "the-state", "the-nonce", "the-verifier")
	resp = tapi.Get("/api/auth/callback?state=the-state&code=xyz", "Cookie: benchdb_pending="+forged)
	assert.Equal(t, http.StatusBadRequest, resp.Code, "forged pending cookie")

	// Neither rejection may have reached the token endpoint: an untrusted
	// cookie must be refused before any code exchange, not after.
	assert.Equal(t, 0, iss.TokenCalls(), "no code exchange for missing/forged cookies")
}

func TestCallbackRejectsNonceMismatch(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, _, _ := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	pending := api.SignPendingForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier")
	iss.SetNextIDToken(map[string]any{"nonce": "DIFFERENT"})
	resp := tapi.Get("/api/auth/callback?state=the-state&code=xyz", "Cookie: benchdb_pending="+pending)
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestCallbackRejectsUnverifiedEmail(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, _, _ := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	pending := api.SignPendingForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier")
	iss.SetNextIDToken(map[string]any{"nonce": "the-nonce", "email_verified": false})
	resp := tapi.Get("/api/auth/callback?state=the-state&code=xyz", "Cookie: benchdb_pending="+pending)
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestUsersMeReturnsSessionIdentity(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, store, ctx := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	uid, err := store.GetOrCreateUserByEmail(ctx, "me@example.com", "Me", "!")
	require.NoError(t, err)
	session := auth.NewSessionSigner(testSessionSecret).Sign(uid, 0, time.Now().UTC().Add(time.Hour))

	resp := tapi.Get("/api/users/me", "Cookie: benchdb_session="+session)
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), "me@example.com")

	resp = tapi.Get("/api/users/me")
	assert.Equal(t, http.StatusUnauthorized, resp.Code, "no session => 401")
}

func TestAuthCapabilitiesReportResultWriteAvailability(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, store, ctx := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	resp := tapi.Get("/api/auth/capabilities")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.JSONEq(t, `{"signed_in":false,"auth_disabled":false,"can_write_results":false}`, resp.Body.String())

	uid, err := store.GetOrCreateUserByEmail(ctx, "cap@example.com", "Cap", "!")
	require.NoError(t, err)
	session := auth.NewSessionSigner(testSessionSecret).Sign(uid, 0, time.Now().UTC().Add(time.Hour))
	resp = tapi.Get("/api/auth/capabilities", "Cookie: benchdb_session="+session)
	require.Equal(t, http.StatusOK, resp.Code)
	assert.JSONEq(t, `{"signed_in":true,"auth_disabled":false,"can_write_results":true}`, resp.Body.String())
}

func TestAuthCapabilitiesReportAuthDisabledResultWrites(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, _, _ := newAuthHandlerWithAuthDisabled(t, iss, true)
	tapi := registerAuth(t, h)

	resp := tapi.Get("/api/auth/capabilities")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.JSONEq(t, `{"signed_in":false,"auth_disabled":true,"can_write_results":true}`, resp.Body.String())
}

func TestCLIStartWithSessionIssuesCode(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, store, ctx := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	uid, err := store.GetOrCreateUserByEmail(ctx, "dev@example.com", "Dev", "!")
	require.NoError(t, err)
	session := auth.NewSessionSigner(testSessionSecret).Sign(uid, 0, time.Now().UTC().Add(time.Hour))

	resp := tapi.Get("/api/auth/cli-start?redirect_uri=http://127.0.0.1:5000/callback&state=cli-state",
		"Cookie: benchdb_session="+session)
	require.Equal(t, http.StatusFound, resp.Code)
	loc, err := url.Parse(resp.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:5000", loc.Host)
	assert.Equal(t, "cli-state", loc.Query().Get("state"))
	assert.NotEmpty(t, loc.Query().Get("code"))
}

func TestCLIStartRejectsNonLoopbackRedirect(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, _, _ := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	for _, bad := range []string{
		"https://evil.example/callback",
		"http://localhost:5000/callback", // hostname, not a literal loopback IP
		"http://192.0.2.5:5000/callback",
	} {
		resp := tapi.Get("/api/auth/cli-start?redirect_uri=" + url.QueryEscape(bad) + "&state=s")
		assert.Equal(t, http.StatusBadRequest, resp.Code, bad)
	}
}

func TestCLIStartWithoutSessionBeginsOIDC(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, _, _ := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	resp := tapi.Get("/api/auth/cli-start?redirect_uri=http://127.0.0.1:5000/callback&state=cli-state")
	require.Equal(t, http.StatusFound, resp.Code)
	assert.Contains(t, resp.Header().Get("Location"), iss.URL(), "redirects to the IdP")
	assert.Contains(t, resp.Header().Get("Set-Cookie"), "benchdb_pending=")
}

func TestCLIExchangeMintsToken(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, store, ctx := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	uid, err := store.GetOrCreateUserByEmail(ctx, "dev@example.com", "Dev", "!")
	require.NoError(t, err)
	code := h.IssueCLICodeForTest(uid)

	resp := tapi.Post("/api/auth/cli-exchange", map[string]any{"code": code, "name": "cli laptop"})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var out struct{ ID, Name, Token, Prefix string }
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	assert.Equal(t, "cli laptop", out.Name)
	require.NotEmpty(t, out.Token)
	assert.Equal(t, out.Token[:8], out.Prefix)

	// Single-use: the same code cannot mint twice.
	resp = tapi.Post("/api/auth/cli-exchange", map[string]any{"code": code, "name": "again"})
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestCLIExchangeRedeemsCodeIssuedByAnotherHandlerInstance(t *testing.T) {
	iss := oidctestsupport.New(t)
	issuer := iss.Client(t)
	h1, store, ctx := newAuthHandler(t, iss)
	h2 := api.NewAuthHandler(
		issuer, store,
		auth.NewSessionSigner(testSessionSecret), auth.NewSigner(testSessionSecret),
		false, "https://benchdb.example", api.NewDBCodeStore(store), false,
	)
	tapi2 := registerAuth(t, h2)

	uid, err := store.GetOrCreateUserByEmail(ctx, "dev@example.com", "Dev", "!")
	require.NoError(t, err)
	code := h1.IssueCLICodeForTest(uid)

	resp := tapi2.Post("/api/auth/cli-exchange", map[string]any{"code": code, "name": "cli laptop"})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	resp = tapi2.Post("/api/auth/cli-exchange", map[string]any{"code": code, "name": "again"})
	assert.Equal(t, http.StatusBadRequest, resp.Code, "code remains single-use across handler instances")
}

func TestCLIExchangeDefaultsEmptyName(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, store, ctx := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	uid, err := store.GetOrCreateUserByEmail(ctx, "dev@example.com", "Dev", "!")
	require.NoError(t, err)
	code := h.IssueCLICodeForTest(uid)

	resp := tapi.Post("/api/auth/cli-exchange", map[string]any{"code": code, "name": ""})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var out struct{ Name string }
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	assert.Equal(t, "cli token", out.Name, "empty name defaults")
}

// TestCLIStartUnconfiguredOIDC pins that a no-session cli-start against a
// server with OIDC unconfigured returns 501 (auth endpoints are always
// registered), not a panic or 500.
func TestCLIStartUnconfiguredOIDC(t *testing.T) {
	h := api.NewAuthHandler(
		nil, nil,
		auth.NewSessionSigner(testSessionSecret), auth.NewSigner(testSessionSecret),
		false, "https://benchdb.example", api.NewCodeStore(), false,
	)
	tapi := registerAuth(t, h)

	resp := tapi.Get("/api/auth/cli-start?redirect_uri=http://127.0.0.1:5000/callback&state=s")
	assert.Equal(t, http.StatusNotImplemented, resp.Code)
}

func TestCLICallbackCompletesLoopback(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, _, _ := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	// A pending login carrying CLI context: the callback must mint the session
	// AND 302 to the loopback with a code (not to the app root).
	pending := api.SignPendingCLIForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier",
		"http://127.0.0.1:5000/callback", "cli-state")
	iss.SetNextIDToken(map[string]any{"nonce": "the-nonce", "email": "dev@example.com", "name": "Dev"})

	resp := tapi.Get("/api/auth/callback?state=the-state&code=xyz", "Cookie: benchdb_pending="+pending)
	require.Equal(t, http.StatusFound, resp.Code, resp.Body.String())
	loc, err := url.Parse(resp.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:5000", loc.Host, "callback returns to the CLI loopback")
	assert.Equal(t, "cli-state", loc.Query().Get("state"))
	assert.NotEmpty(t, loc.Query().Get("code"))
	assert.Contains(t, resp.Header().Get("Set-Cookie"), "benchdb_session=", "session still set")
}

func TestLogoutClearsSession(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, _, _ := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	resp := tapi.Post("/api/auth/logout", "")
	require.Equal(t, http.StatusNoContent, resp.Code)
	set := resp.Header().Get("Set-Cookie")
	assert.Contains(t, set, "benchdb_session=")
	assert.True(t, strings.Contains(set, "Max-Age=0") || strings.Contains(set, "Max-Age=-1"),
		"logout expires the cookie")
}

func TestLoginCookiesUnderPublicBasePath(t *testing.T) {
	iss := oidctestsupport.New(t)
	pool, _ := dbtest.NewPool(t)
	store := db.NewStore(pool)
	h := api.NewAuthHandler(iss.Client(t), store, auth.NewSessionSigner(testSessionSecret), auth.NewSigner(testSessionSecret), true, "https://example.com/tools/bench", api.NewDBCodeStore(store), false)
	tapi := registerAuth(t, h)
	login := tapi.Get("/api/auth/login")
	require.Equal(t, http.StatusFound, login.Code)
	require.Len(t, login.Result().Cookies(), 1)
	assert.Equal(t, "/tools/bench/api/auth", login.Result().Cookies()[0].Path)

	pending := api.SignPendingForTest(testSessionSecret, "state", "nonce", "verifier")
	iss.SetNextIDToken(map[string]any{"nonce": "nonce", "email": "user@example.com", "name": "User"})
	callback := tapi.Get("/api/auth/callback?state=state&code=xyz", "Cookie: benchdb_pending="+pending)
	require.Equal(t, http.StatusFound, callback.Code, callback.Body.String())
	assert.Equal(t, "https://example.com/tools/bench/", callback.Header().Get("Location"))
	cookies := callback.Result().Cookies()
	require.Len(t, cookies, 2)
	assert.Equal(t, "/tools/bench/", cookies[0].Path)
	assert.Equal(t, "/tools/bench/api/auth", cookies[1].Path)
}

func TestLogoutInvalidatesSessionAcrossAllEndpoints(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, store, ctx := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	uid, err := store.GetOrCreateUserByEmail(ctx, "dev@example.com", "Dev", "!")
	require.NoError(t, err)
	session := auth.NewSessionSigner(testSessionSecret).Sign(uid, 0, time.Now().UTC().Add(time.Hour))

	// Session works before logout.
	require.Equal(t, http.StatusOK, tapi.Get("/api/users/me", "Cookie: benchdb_session="+session).Code)

	// Logout ends the session on the server.
	logout := tapi.Post("/api/auth/logout", "", "Cookie: benchdb_session="+session)
	require.Equal(t, http.StatusNoContent, logout.Code)

	// Replaying the logged-out cookie fails everywhere, including cli-start.
	assert.Equal(t, http.StatusUnauthorized, tapi.Get("/api/users/me", "Cookie: benchdb_session="+session).Code)
	capResp := tapi.Get("/api/auth/capabilities", "Cookie: benchdb_session="+session)
	require.Equal(t, http.StatusOK, capResp.Code)
	assert.JSONEq(t, `{"signed_in":false,"auth_disabled":false,"can_write_results":false}`, capResp.Body.String())

	cliStart := tapi.Get("/api/auth/cli-start?redirect_uri=http://127.0.0.1:5000/callback&state=s",
		"Cookie: benchdb_session="+session)
	require.Equal(t, http.StatusFound, cliStart.Code)
	assert.Contains(t, cliStart.Header().Get("Location"), iss.URL(), "logged-out cookie must not issue a loopback code")

	// Signing in again through OIDC mints a fresh valid session.
	pending := api.SignPendingForTest(testSessionSecret, "st-2", "nc-2", "vf-2")
	iss.SetNextIDToken(map[string]any{"nonce": "nc-2", "sub": "sub-dev", "email": "dev@example.com", "name": "Dev"})
	cb := tapi.Get("/api/auth/callback?state=st-2&code=xyz", "Cookie: benchdb_pending="+pending)
	require.Equal(t, http.StatusFound, cb.Code, cb.Body.String())
	var freshCookie string
	for _, c := range cb.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			freshCookie = c.Value
		}
	}
	require.NotEmpty(t, freshCookie)
	assert.Equal(t, http.StatusOK, tapi.Get("/api/users/me", "Cookie: benchdb_session="+freshCookie).Code)
}

func TestOIDCBindsIssuerAndSubjectAndRejectsReassignedEmail(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, store, ctx := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	// First holder of alice@example.com signs in with sub-alice-1.
	pending1 := api.SignPendingForTest(testSessionSecret, "st-1", "nc-1", "vf-1")
	iss.SetNextIDToken(map[string]any{"nonce": "nc-1", "sub": "sub-alice-1", "email": "alice@example.com", "name": "Alice One"})
	cb1 := tapi.Get("/api/auth/callback?state=st-1&code=c1", "Cookie: benchdb_pending="+pending1)
	require.Equal(t, http.StatusFound, cb1.Code, cb1.Body.String())

	firstUser, err := store.GetUserByEmail(ctx, "alice@example.com")
	require.NoError(t, err)
	require.NotNil(t, firstUser.OIDCIssuer)
	require.NotNil(t, firstUser.OIDCSubject)
	assert.Equal(t, iss.URL(), *firstUser.OIDCIssuer)
	assert.Equal(t, "sub-alice-1", *firstUser.OIDCSubject)

	// Same subject signing in again succeeds and keeps the same account.
	pending2 := api.SignPendingForTest(testSessionSecret, "st-2", "nc-2", "vf-2")
	iss.SetNextIDToken(map[string]any{"nonce": "nc-2", "sub": "sub-alice-1", "email": "alice@example.com", "name": "Alice One"})
	cb2 := tapi.Get("/api/auth/callback?state=st-2&code=c2", "Cookie: benchdb_pending="+pending2)
	require.Equal(t, http.StatusFound, cb2.Code, cb2.Body.String())

	// A different subject presenting the reassigned email is refused instead of
	// taking over Alice One's account.
	pending3 := api.SignPendingForTest(testSessionSecret, "st-3", "nc-3", "vf-3")
	iss.SetNextIDToken(map[string]any{"nonce": "nc-3", "sub": "sub-alice-2", "email": "alice@example.com", "name": "Alice Two"})
	cb3 := tapi.Get("/api/auth/callback?state=st-3&code=c3", "Cookie: benchdb_pending="+pending3)
	assert.Equal(t, http.StatusForbidden, cb3.Code, cb3.Body.String())

	// Disabling Alice One ends the CLI login and blocks new OIDC logins.
	code := h.IssueCLICodeForTest(firstUser.ID)
	_, _, err = store.DisableUserByEmail(ctx, "alice@example.com", time.Now().UTC())
	require.NoError(t, err)

	ex := tapi.Post("/api/auth/cli-exchange", map[string]any{"code": code, "name": "laptop"})
	assert.Equal(t, http.StatusForbidden, ex.Code)

	pending4 := api.SignPendingForTest(testSessionSecret, "st-4", "nc-4", "vf-4")
	iss.SetNextIDToken(map[string]any{"nonce": "nc-4", "sub": "sub-alice-1", "email": "alice@example.com", "name": "Alice One"})
	cb4 := tapi.Get("/api/auth/callback?state=st-4&code=c4", "Cookie: benchdb_pending="+pending4)
	assert.Equal(t, http.StatusForbidden, cb4.Code)
}

// hookedUserStore lets a test fail the account lookup, or act right after an
// account has been read or a login has been matched to its account.
type hookedUserStore struct {
	*db.Store
	lookupErr     error
	afterLookup   func()
	afterResolved func()
}

func (s hookedUserStore) GetUserByID(ctx context.Context, id string) (storage.User, error) {
	if s.lookupErr != nil {
		return storage.User{}, s.lookupErr
	}
	user, err := s.Store.GetUserByID(ctx, id)
	if s.afterLookup != nil {
		s.afterLookup()
	}
	return user, err
}

func (s hookedUserStore) GetAPITokenAndUserByHash(ctx context.Context, hash string) (storage.APIToken, storage.User, error) {
	token, user, err := s.Store.GetAPITokenAndUserByHash(ctx, hash)
	if s.afterLookup != nil {
		s.afterLookup()
	}
	return token, user, err
}

func (s hookedUserStore) ResolveOIDCUser(ctx context.Context, issuer, subject, email, name, password string) (storage.User, error) {
	user, err := s.Store.ResolveOIDCUser(ctx, issuer, subject, email, name, password)
	if s.afterResolved != nil {
		s.afterResolved()
	}
	return user, err
}

func newHookedAuthHandler(t *testing.T, iss *oidctestsupport.Issuer, users hookedUserStore) *api.AuthHandler {
	return api.NewAuthHandler(
		iss.Client(t), users,
		auth.NewSessionSigner(testSessionSecret), auth.NewSigner(testSessionSecret),
		false, "https://benchdb.example", api.NewDBCodeStore(users.Store), false,
	)
}

func TestLogoutReportsWhenSessionCouldNotBeEnded(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	uid, err := store.GetOrCreateUserByEmail(ctx, "dev@example.com", "Dev", "!")
	require.NoError(t, err)
	session := auth.NewSessionSigner(testSessionSecret).Sign(uid, 0, time.Now().UTC().Add(time.Hour))
	tapi := registerAuth(t, newHookedAuthHandler(t, oidctestsupport.New(t), hookedUserStore{Store: store, lookupErr: errors.New("connection refused")}))

	resp := tapi.Post("/api/auth/logout", "", "Cookie: benchdb_session="+session)
	assert.Equal(t, http.StatusInternalServerError, resp.Code)
	assert.Empty(t, resp.Header().Values("Set-Cookie"), "the browser keeps the cookie, so logout can be tried again")

	// A cookie that no longer signs anyone in is simply dropped.
	resp = tapi.Post("/api/auth/logout", "", "Cookie: benchdb_session=garbage")
	assert.Equal(t, http.StatusNoContent, resp.Code)
	assert.Contains(t, resp.Header().Get("Set-Cookie"), "Max-Age=0")
}

func TestDisablingDuringLoginEndsThatSession(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	iss := oidctestsupport.New(t)
	tapi := registerAuth(t, newHookedAuthHandler(t, iss, hookedUserStore{Store: store, afterResolved: func() {
		// The operator's clock may be behind the server's.
		_, _, err := store.DisableUserByEmail(ctx, "dev@example.com", time.Now().UTC().Add(-time.Hour))
		require.NoError(t, err)
		_, err = store.EnableUserByEmail(ctx, "dev@example.com")
		require.NoError(t, err)
	}}))

	pending := api.SignPendingForTest(testSessionSecret, "st", "nc", "vf")
	iss.SetNextIDToken(map[string]any{"nonce": "nc", "sub": "sub-dev", "email": "dev@example.com", "name": "Dev"})
	cb := tapi.Get("/api/auth/callback?state=st&code=c", "Cookie: benchdb_pending="+pending)
	require.Equal(t, http.StatusFound, cb.Code, cb.Body.String())
	cookies := cb.Result().Cookies()
	require.Equal(t, auth.SessionCookieName, cookies[0].Name)

	me := tapi.Get("/api/users/me", "Cookie: benchdb_session="+cookies[0].Value)
	assert.Equal(t, http.StatusUnauthorized, me.Code, "re-enabling the account must not revive the session")
}

// TestDisablingDuringTokenRequestEndsIt pins that a request which was accepted
// before its account was disabled cannot produce an API token, even when the
// account is enabled again before the request finishes.
func TestDisablingDuringTokenRequestEndsIt(t *testing.T) {
	type request struct {
		api            humatest.TestAPI
		session, token string
	}
	exchange := func(t *testing.T, r request, redirect *httptest.ResponseRecorder) int {
		t.Helper()
		require.Equal(t, http.StatusFound, redirect.Code, redirect.Body.String())
		location, err := url.Parse(redirect.Header().Get("Location"))
		require.NoError(t, err)
		require.Equal(t, "127.0.0.1", location.Hostname())
		return r.api.Post("/api/auth/cli-exchange", map[string]any{"code": location.Query().Get("code"), "name": "laptop"}).Code
	}
	cases := map[string]func(t *testing.T, r request) int{
		"CLI login with a session": func(t *testing.T, r request) int {
			return exchange(t, r, r.api.Get("/api/auth/cli-start?redirect_uri=http://127.0.0.1:5000/callback&state=s",
				"Cookie: benchdb_session="+r.session))
		},
		"CLI login through the provider": func(t *testing.T, r request) int {
			pending := api.SignPendingCLIForTest(testSessionSecret, "st", "nc", "vf", "http://127.0.0.1:5000/callback", "s")
			return exchange(t, r, r.api.Get("/api/auth/callback?state=st&code=c", "Cookie: benchdb_pending="+pending))
		},
		"new token with a session": func(_ *testing.T, r request) int {
			return r.api.Post("/api/tokens", map[string]any{"name": "ci"}, "Cookie: benchdb_session="+r.session).Code
		},
		"new token with a token": func(_ *testing.T, r request) int {
			return r.api.Post("/api/tokens", map[string]any{"name": "ci"}, "Authorization: Bearer "+r.token).Code
		},
	}
	for name, send := range cases {
		t.Run(name, func(t *testing.T) {
			pool, ctx := dbtest.NewPool(t)
			store := db.NewStore(pool)
			uid, err := store.GetOrCreateUserByEmail(ctx, "dev@example.com", "Dev", "!")
			require.NoError(t, err)
			tok, err := auth.GenerateToken()
			require.NoError(t, err)
			_, err = store.CreateAPIToken(ctx, storage.InsertAPITokenParams{
				UserID: uid, Name: "old", TokenHash: tok.Hash, TokenPrefix: tok.Prefix, CreatedAt: time.Now().UTC(),
			})
			require.NoError(t, err)

			var once sync.Once
			toggle := func() {
				once.Do(func() {
					_, _, err := store.DisableUserByEmail(ctx, "dev@example.com", time.Now().UTC())
					require.NoError(t, err)
					_, err = store.EnableUserByEmail(ctx, "dev@example.com")
					require.NoError(t, err)
				})
			}
			users := hookedUserStore{Store: store, afterResolved: toggle, afterLookup: toggle}
			iss := oidctestsupport.New(t)
			iss.SetNextIDToken(map[string]any{"nonce": "nc", "sub": "sub-dev", "email": "dev@example.com", "name": "Dev"})
			tapi := registerAuth(t, newHookedAuthHandler(t, iss, users))
			sessions := auth.NewSessionSigner(testSessionSecret)
			api.NewTokenHandler(store, auth.New("", false, users, sessions)).Register(tapi)

			status := send(t, request{
				api: tapi, session: sessions.Sign(uid, 0, time.Now().UTC().Add(time.Hour)), token: tok.Plaintext,
			})
			assert.Equal(t, http.StatusForbidden, status)
			tokens, err := store.ListAPITokensByUser(ctx, uid)
			require.NoError(t, err)
			assert.Len(t, tokens, 1, "only the token from before the account was disabled")
		})
	}
}

func TestCLILoginWorksAfterAccountIsEnabledAgain(t *testing.T) {
	h, store, ctx := newAuthHandler(t, oidctestsupport.New(t))
	tapi := registerAuth(t, h)
	uid, err := store.GetOrCreateUserByEmail(ctx, "dev@example.com", "Dev", "!")
	require.NoError(t, err)
	_, _, err = store.DisableUserByEmail(ctx, "dev@example.com", time.Now().UTC())
	require.NoError(t, err)
	user, err := store.EnableUserByEmail(ctx, "dev@example.com")
	require.NoError(t, err)

	session := auth.NewSessionSigner(testSessionSecret).Sign(uid, user.SessionVersion, time.Now().UTC().Add(time.Hour))
	start := tapi.Get("/api/auth/cli-start?redirect_uri=http://127.0.0.1:5000/callback&state=s", "Cookie: benchdb_session="+session)
	location, err := url.Parse(start.Header().Get("Location"))
	require.NoError(t, err)
	resp := tapi.Post("/api/auth/cli-exchange", map[string]any{"code": location.Query().Get("code"), "name": "laptop"})
	assert.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
}

func TestCLICallbackRedirectsFailuresToLoopback(t *testing.T) {
	t.Run("provider cancellation error", func(t *testing.T) {
		iss := oidctestsupport.New(t)
		h, _, _ := newAuthHandler(t, iss)
		tapi := registerAuth(t, h)

		pending := api.SignPendingCLIForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier",
			"http://127.0.0.1:5000/callback", "cli-state")
		resp := tapi.Get("/api/auth/callback?state=the-state&error=access_denied&error_description=user+cancelled",
			"Cookie: benchdb_pending="+pending)
		require.Equal(t, http.StatusFound, resp.Code, resp.Body.String())
		loc, err := url.Parse(resp.Header().Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, "127.0.0.1:5000", loc.Host)
		assert.Equal(t, "cli-state", loc.Query().Get("state"))
		assert.Equal(t, "access_denied", loc.Query().Get("error"))
		assert.Equal(t, "user cancelled", loc.Query().Get("error_description"))
		assert.Equal(t, 0, iss.TokenCalls(), "provider error must not exchange a code")
		assert.Contains(t, resp.Header().Get("Set-Cookie"), "benchdb_pending=")
	})

	t.Run("unverified email", func(t *testing.T) {
		iss := oidctestsupport.New(t)
		h, _, _ := newAuthHandler(t, iss)
		tapi := registerAuth(t, h)

		pending := api.SignPendingCLIForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier",
			"http://127.0.0.1:5000/callback", "cli-state")
		iss.SetNextIDToken(map[string]any{"nonce": "the-nonce", "email_verified": false})
		resp := tapi.Get("/api/auth/callback?state=the-state&code=xyz", "Cookie: benchdb_pending="+pending)
		require.Equal(t, http.StatusFound, resp.Code, resp.Body.String())
		loc, err := url.Parse(resp.Header().Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, "cli-state", loc.Query().Get("state"))
		assert.Equal(t, "email_not_verified", loc.Query().Get("error"))
		assert.Equal(t, "email not verified", loc.Query().Get("error_description"))
	})

	t.Run("disabled account", func(t *testing.T) {
		iss := oidctestsupport.New(t)
		h, store, ctx := newAuthHandler(t, iss)
		tapi := registerAuth(t, h)

		_, err := store.ResolveOIDCUser(ctx, iss.URL(), "sub-disabled", "disabled@example.com", "Disabled", "!")
		require.NoError(t, err)
		_, _, err = store.DisableUserByEmail(ctx, "disabled@example.com", time.Now().UTC())
		require.NoError(t, err)

		pending := api.SignPendingCLIForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier",
			"http://127.0.0.1:5000/callback", "cli-state")
		iss.SetNextIDToken(map[string]any{"nonce": "the-nonce", "sub": "sub-disabled", "email": "disabled@example.com"})
		resp := tapi.Get("/api/auth/callback?state=the-state&code=xyz", "Cookie: benchdb_pending="+pending)
		require.Equal(t, http.StatusFound, resp.Code, resp.Body.String())
		loc, err := url.Parse(resp.Header().Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, "cli-state", loc.Query().Get("state"))
		assert.Equal(t, "account_disabled", loc.Query().Get("error"))
	})

	t.Run("email conflict", func(t *testing.T) {
		iss := oidctestsupport.New(t)
		h, store, ctx := newAuthHandler(t, iss)
		tapi := registerAuth(t, h)

		_, err := store.ResolveOIDCUser(ctx, iss.URL(), "sub-owner", "owner@example.com", "Owner", "!")
		require.NoError(t, err)

		pending := api.SignPendingCLIForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier",
			"http://127.0.0.1:5000/callback", "cli-state")
		iss.SetNextIDToken(map[string]any{"nonce": "the-nonce", "sub": "sub-other", "email": "Owner@example.com"})
		resp := tapi.Get("/api/auth/callback?state=the-state&code=xyz", "Cookie: benchdb_pending="+pending)
		require.Equal(t, http.StatusFound, resp.Code, resp.Body.String())
		loc, err := url.Parse(resp.Header().Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, "cli-state", loc.Query().Get("state"))
		assert.Equal(t, "email_conflict", loc.Query().Get("error"))
	})

	t.Run("token exchange failure", func(t *testing.T) {
		iss := oidctestsupport.New(t)
		h, _, _ := newAuthHandler(t, iss)
		tapi := registerAuth(t, h)

		pending := api.SignPendingCLIForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier",
			"http://127.0.0.1:5000/callback", "cli-state")
		iss.SetNextIDToken(map[string]any{"nonce": "the-nonce", "aud": "wrong-audience"})
		resp := tapi.Get("/api/auth/callback?state=the-state&code=xyz", "Cookie: benchdb_pending="+pending)
		require.Equal(t, http.StatusFound, resp.Code, resp.Body.String())
		loc, err := url.Parse(resp.Header().Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, "cli-state", loc.Query().Get("state"))
		assert.Equal(t, "login_failed", loc.Query().Get("error"))
	})

	t.Run("browser login still returns 400 on provider error", func(t *testing.T) {
		iss := oidctestsupport.New(t)
		h, _, _ := newAuthHandler(t, iss)
		tapi := registerAuth(t, h)

		pending := api.SignPendingForTest(testSessionSecret, "the-state", "the-nonce", "the-verifier")
		resp := tapi.Get("/api/auth/callback?state=the-state&error=access_denied", "Cookie: benchdb_pending="+pending)
		assert.Equal(t, http.StatusBadRequest, resp.Code)
		assert.Equal(t, 0, iss.TokenCalls())
	})
}

func TestOIDCClaimsExistingUserIgnoringEmailCase(t *testing.T) {
	iss := oidctestsupport.New(t)
	h, store, ctx := newAuthHandler(t, iss)
	tapi := registerAuth(t, h)

	preID, err := store.GetOrCreateUserByEmail(ctx, "jane.doe@example.com", "Jane (token)", "!")
	require.NoError(t, err)

	pending := api.SignPendingForTest(testSessionSecret, "st-1", "nc-1", "vf-1")
	iss.SetNextIDToken(map[string]any{
		"nonce": "nc-1",
		"sub":   "sub-jane",
		"email": "Jane.Doe@Example.com",
		"name":  "Jane Doe",
	})
	resp := tapi.Get("/api/auth/callback?state=st-1&code=c1", "Cookie: benchdb_pending="+pending)
	require.Equal(t, http.StatusFound, resp.Code, resp.Body.String())

	user, err := store.GetUserByEmail(ctx, "JANE.DOE@EXAMPLE.COM")
	require.NoError(t, err)
	assert.Equal(t, preID, user.ID, "OIDC sign-in must claim the existing user regardless of email case")
	require.NotNil(t, user.OIDCSubject)
	assert.Equal(t, "sub-jane", *user.OIDCSubject)

	// A different subject presenting a differently cased spelling is rejected.
	pending2 := api.SignPendingForTest(testSessionSecret, "st-2", "nc-2", "vf-2")
	iss.SetNextIDToken(map[string]any{
		"nonce": "nc-2",
		"sub":   "sub-other",
		"email": "jane.doe@EXAMPLE.com",
		"name":  "Other",
	})
	resp2 := tapi.Get("/api/auth/callback?state=st-2&code=c2", "Cookie: benchdb_pending="+pending2)
	assert.Equal(t, http.StatusForbidden, resp2.Code)
}
