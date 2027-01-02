// Package oidctestsupport stands up a fake OIDC issuer (discovery, JWKS, token
// endpoint) for exercising the OIDC login flow without a real identity
// provider. It is test support, not production code.
package oidctestsupport

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json/v2"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/oidcauth"
)

const (
	// ClientID and ClientSecret are the fake relying-party credentials.
	ClientID     = "benchdb-client"
	ClientSecret = "benchdb-secret"
	keyID        = "test-key-1"
)

// OmitClaim removes a default claim key when passed to SetNextIDToken.
var OmitClaim = new(struct{})

// Issuer is an httptest OIDC provider whose next token response is configured
// per-test via SetNextIDToken. It records token-endpoint calls so tests can
// assert that an exchange happened (and with which PKCE verifier) or, for the
// rejection cases, that no exchange happened at all.
type Issuer struct {
	srv      *httptest.Server
	priv     *rsa.PrivateKey
	claims   map[string]any
	userInfo map[string]any

	mu                 sync.Mutex
	tokenCalls         int
	userInfoCalls      int
	userInfoStatus     int
	disableUserInfoURL bool
	authorizeError     string
	authorizeErrorDesc string
	lastVerifier       string
	lastNonce          string
}

// New starts a fake issuer and registers cleanup.
func New(t *testing.T) *Issuer {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	iss := &Issuer{priv: priv}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		base := iss.srv.URL
		doc := map[string]any{
			"issuer":                                base,
			"authorization_endpoint":                base + "/authorize",
			"token_endpoint":                        base + "/token",
			"jwks_uri":                              base + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		}
		iss.mu.Lock()
		advertiseUserInfo := !iss.disableUserInfoURL
		iss.mu.Unlock()
		if advertiseUserInfo {
			doc["userinfo_endpoint"] = base + "/userinfo"
		}
		writeJSON(w, doc)
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		u, err := url.Parse(q.Get("redirect_uri"))
		if err != nil {
			http.Error(w, "bad redirect_uri", http.StatusBadRequest)
			return
		}
		iss.mu.Lock()
		iss.lastNonce = q.Get("nonce")
		authErr := iss.authorizeError
		authDesc := iss.authorizeErrorDesc
		iss.mu.Unlock()
		rq := u.Query()
		rq.Set("state", q.Get("state"))
		if authErr != "" {
			rq.Set("error", authErr)
			if authDesc != "" {
				rq.Set("error_description", authDesc)
			}
		} else {
			rq.Set("code", "fake-auth-code")
		}
		u.RawQuery = rq.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
			Key: priv.Public(), KeyID: keyID, Algorithm: "RS256", Use: "sig",
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		verifier := ""
		if err := r.ParseForm(); err == nil {
			verifier = r.PostFormValue("code_verifier")
		}
		iss.mu.Lock()
		iss.tokenCalls++
		iss.lastVerifier = verifier
		iss.mu.Unlock()
		writeJSON(w, map[string]any{
			"access_token": "fake-access-token",
			"token_type":   "Bearer",
			"id_token":     iss.signIDToken(t),
		})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-access-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		iss.mu.Lock()
		iss.userInfoCalls++
		status := iss.userInfoStatus
		body := maps.Clone(iss.userInfo)
		if body == nil {
			body = map[string]any{"sub": iss.claims["sub"]}
		}
		iss.mu.Unlock()
		if status != 0 && status != http.StatusOK {
			http.Error(w, "userinfo error", status)
			return
		}
		writeJSON(w, body)
	})
	iss.srv = httptest.NewServer(mux)
	t.Cleanup(iss.srv.Close)
	iss.SetNextIDToken(nil) // sensible defaults until a test overrides
	return iss
}

// URL returns the issuer base URL.
func (iss *Issuer) URL() string { return iss.srv.URL }

// TokenCalls returns how many times the token endpoint has been hit. A
// rejection that happens before code exchange leaves this at zero.
func (iss *Issuer) TokenCalls() int {
	iss.mu.Lock()
	defer iss.mu.Unlock()
	return iss.tokenCalls
}

// UserInfoCalls returns how many times the UserInfo endpoint has been hit.
func (iss *Issuer) UserInfoCalls() int {
	iss.mu.Lock()
	defer iss.mu.Unlock()
	return iss.userInfoCalls
}

// LastCodeVerifier returns the PKCE code_verifier posted on the most recent
// token request, so tests can prove the client sent it.
func (iss *Issuer) LastCodeVerifier() string {
	iss.mu.Lock()
	defer iss.mu.Unlock()
	return iss.lastVerifier
}

// SetNextIDToken configures the claims the token endpoint signs next; passed
// keys override the defaults (nonce, email, email_verified, aud, exp, ...).
// Passing OmitClaim deletes that default key from the signed token.
func (iss *Issuer) SetNextIDToken(claims map[string]any) {
	base := map[string]any{
		"iss":            iss.srv.URL,
		"aud":            ClientID,
		"sub":            "subject-123",
		"exp":            time.Now().Add(time.Hour).Unix(),
		"iat":            time.Now().Unix(),
		"email":          "dev@example.com",
		"email_verified": true,
		"name":           "Dev User",
	}
	for k, v := range claims {
		if v == OmitClaim {
			delete(base, k)
			continue
		}
		base[k] = v
	}
	iss.mu.Lock()
	iss.claims = base
	iss.mu.Unlock()
}

// SetNextUserInfo configures the JSON claims returned by /userinfo.
func (iss *Issuer) SetNextUserInfo(claims map[string]any) {
	iss.mu.Lock()
	iss.userInfo = maps.Clone(claims)
	iss.userInfoStatus = http.StatusOK
	iss.mu.Unlock()
}

// SetUserInfoStatus forces /userinfo to respond with the given HTTP status.
func (iss *Issuer) SetUserInfoStatus(status int) {
	iss.mu.Lock()
	iss.userInfoStatus = status
	iss.mu.Unlock()
}

// SetDisableUserInfoEndpoint omits userinfo_endpoint from discovery responses.
func (iss *Issuer) SetDisableUserInfoEndpoint(disabled bool) {
	iss.mu.Lock()
	iss.disableUserInfoURL = disabled
	iss.mu.Unlock()
}

// SetNextAuthorizeError makes /authorize redirect back with OAuth error params
// instead of an authorization code.
func (iss *Issuer) SetNextAuthorizeError(code, description string) {
	iss.mu.Lock()
	iss.authorizeError = code
	iss.authorizeErrorDesc = description
	iss.mu.Unlock()
}

// Client builds an oidcauth.Client pointed at this issuer with a default,
// unreachable redirect URL — fine for tests that craft the pending cookie and
// hit /callback directly without a real browser round-trip.
func (iss *Issuer) Client(t *testing.T) *oidcauth.Client {
	return iss.ClientWithRedirect(t, "https://benchdb.example/api/auth/callback")
}

// ClientWithRedirect builds an oidcauth.Client whose OIDC redirect_uri is
// redirectURL. The full loopback login test must point this at the live test
// server's callback so the IdP redirects the browser somewhere it can reach.
func (iss *Issuer) ClientWithRedirect(t *testing.T, redirectURL string) *oidcauth.Client {
	t.Helper()
	c, err := oidcauth.New(t.Context(), oidcauth.Config{
		IssuerURL: iss.srv.URL, ClientID: ClientID, ClientSecret: ClientSecret,
		RedirectURL: redirectURL,
	})
	require.NoError(t, err)
	return c
}

func (iss *Issuer) signIDToken(t *testing.T) string {
	t.Helper()
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: iss.priv},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", keyID),
	)
	require.NoError(t, err)
	iss.mu.Lock()
	claims := maps.Clone(iss.claims)
	if iss.lastNonce != "" {
		claims["nonce"] = iss.lastNonce
	}
	iss.mu.Unlock()
	payload, err := json.Marshal(claims)
	require.NoError(t, err)
	jws, err := signer.Sign(payload)
	require.NoError(t, err)
	compact, err := jws.CompactSerialize()
	require.NoError(t, err)
	return compact
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, v)
}
