package oidcauth_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/oidcauth/oidctestsupport"
)

func TestAuthCodeURLCarriesStateNonceAndPKCE(t *testing.T) {
	iss := oidctestsupport.New(t)
	c := iss.Client(t)

	raw := c.AuthCodeURL("the-state", "the-nonce", "the-verifier")
	u, err := url.Parse(raw)
	require.NoError(t, err)
	q := u.Query()
	assert.Equal(t, "the-state", q.Get("state"))
	assert.Equal(t, "the-nonce", q.Get("nonce"))
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
	assert.NotEmpty(t, q.Get("code_challenge"))
	assert.Equal(t, oidctestsupport.ClientID, q.Get("client_id"))
	assert.Contains(t, q.Get("scope"), "openid")
}

func TestExchangeVerifiesIDTokenAndReturnsIdentity(t *testing.T) {
	iss := oidctestsupport.New(t)
	c := iss.Client(t)

	iss.SetNextIDToken(map[string]any{"nonce": "n1", "email": "x@example.com", "name": "Ex"})
	id, err := c.Exchange(t.Context(), "any-code", "the-verifier")
	require.NoError(t, err)
	assert.Equal(t, "x@example.com", id.Email)
	assert.True(t, id.EmailVerified)
	assert.Equal(t, "Ex", id.Name)
	assert.Equal(t, "n1", id.Nonce)
	// The PKCE verifier must reach the token endpoint; this fails if Exchange
	// stops sending it or sends the wrong value.
	assert.Equal(t, "the-verifier", iss.LastCodeVerifier())
}

func TestExchangeRejectsWrongAudience(t *testing.T) {
	iss := oidctestsupport.New(t)
	c := iss.Client(t)

	iss.SetNextIDToken(map[string]any{"aud": "someone-else"})
	_, err := c.Exchange(t.Context(), "any-code", "the-verifier")
	assert.Error(t, err, "audience mismatch must fail ID-token verification")
}

func TestExchangeRejectsExpiredToken(t *testing.T) {
	iss := oidctestsupport.New(t)
	c := iss.Client(t)

	iss.SetNextIDToken(map[string]any{"exp": int64(1000000000)}) // 2001
	_, err := c.Exchange(t.Context(), "any-code", "the-verifier")
	assert.Error(t, err, "expired token must fail verification")
}

func TestExchangeAcceptsStringEmailVerified(t *testing.T) {
	iss := oidctestsupport.New(t)
	c := iss.Client(t)

	iss.SetNextIDToken(map[string]any{"email": "str@example.com", "email_verified": "true"})
	id, err := c.Exchange(t.Context(), "any-code", "the-verifier")
	require.NoError(t, err)
	assert.Equal(t, "str@example.com", id.Email)
	assert.True(t, id.EmailVerified)
	assert.Equal(t, 0, iss.UserInfoCalls())

	iss.SetNextIDToken(map[string]any{"email": "str@example.com", "email_verified": "false"})
	id, err = c.Exchange(t.Context(), "any-code", "the-verifier")
	require.NoError(t, err)
	assert.False(t, id.EmailVerified)
	assert.Equal(t, 0, iss.UserInfoCalls())

	iss.SetNextIDToken(map[string]any{"email": "str@example.com", "email_verified": "yes"})
	_, err = c.Exchange(t.Context(), "any-code", "the-verifier")
	assert.Error(t, err, "non-boolean string must fail claim parsing")
}

func TestExchangeFallsBackToUserInfoWhenIDTokenOmitsEmail(t *testing.T) {
	iss := oidctestsupport.New(t)
	c := iss.Client(t)

	iss.SetNextIDToken(map[string]any{
		"sub":            "sub-authelia",
		"email":          oidctestsupport.OmitClaim,
		"email_verified": oidctestsupport.OmitClaim,
		"name":           oidctestsupport.OmitClaim,
	})
	iss.SetNextUserInfo(map[string]any{
		"sub":            "sub-authelia",
		"email":          "authelia@example.com",
		"email_verified": "true",
		"name":           "Authelia User",
	})

	id, err := c.Exchange(t.Context(), "any-code", "the-verifier")
	require.NoError(t, err)
	assert.Equal(t, "authelia@example.com", id.Email)
	assert.True(t, id.EmailVerified)
	assert.Equal(t, "Authelia User", id.Name)
	assert.Equal(t, 1, iss.UserInfoCalls())
}

func TestExchangeRejectsUserInfoSubjectMismatch(t *testing.T) {
	iss := oidctestsupport.New(t)
	c := iss.Client(t)

	iss.SetNextIDToken(map[string]any{
		"sub":            "sub-expected",
		"email":          oidctestsupport.OmitClaim,
		"email_verified": oidctestsupport.OmitClaim,
	})
	iss.SetNextUserInfo(map[string]any{
		"sub":            "sub-other",
		"email":          "other@example.com",
		"email_verified": true,
	})

	_, err := c.Exchange(t.Context(), "any-code", "the-verifier")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "subject mismatch")
}

func TestExchangeDoesNotOverrideExplicitFalseEmailVerified(t *testing.T) {
	iss := oidctestsupport.New(t)
	c := iss.Client(t)

	iss.SetNextIDToken(map[string]any{
		"sub":            "sub-1",
		"email":          "user@example.com",
		"email_verified": false,
	})
	iss.SetNextUserInfo(map[string]any{
		"sub":            "sub-1",
		"email":          "user@example.com",
		"email_verified": true,
	})

	id, err := c.Exchange(t.Context(), "any-code", "the-verifier")
	require.NoError(t, err)
	assert.False(t, id.EmailVerified)
	assert.Equal(t, 0, iss.UserInfoCalls())
}

func TestExchangeWithoutUserInfoEndpointReturnsEmptyEmail(t *testing.T) {
	iss := oidctestsupport.New(t)
	iss.SetDisableUserInfoEndpoint(true)
	c := iss.Client(t)

	iss.SetNextIDToken(map[string]any{
		"email":          oidctestsupport.OmitClaim,
		"email_verified": oidctestsupport.OmitClaim,
	})
	id, err := c.Exchange(t.Context(), "any-code", "the-verifier")
	require.NoError(t, err)
	assert.Empty(t, id.Email)
	assert.False(t, id.EmailVerified)
	assert.Equal(t, 0, iss.UserInfoCalls())
}

func TestExchangeUsesUserInfoWhenIDTokenOmitsEmailVerified(t *testing.T) {
	t.Run("matching ASCII email", func(t *testing.T) {
		iss := oidctestsupport.New(t)
		c := iss.Client(t)

		iss.SetNextIDToken(map[string]any{
			"sub":            "sub-1",
			"email":          "Mike@example.com",
			"email_verified": oidctestsupport.OmitClaim,
		})
		iss.SetNextUserInfo(map[string]any{
			"sub":            "sub-1",
			"email":          "mike@example.com",
			"email_verified": true,
		})

		id, err := c.Exchange(t.Context(), "any-code", "the-verifier")
		require.NoError(t, err)
		assert.Equal(t, "Mike@example.com", id.Email)
		assert.True(t, id.EmailVerified)
		assert.Equal(t, 1, iss.UserInfoCalls())
	})

	t.Run("different or non-ASCII-folded email stays unverified", func(t *testing.T) {
		for _, uiEmail := range []string{"other@example.com", "mi\u212Ae@example.com"} {
			iss := oidctestsupport.New(t)
			c := iss.Client(t)

			iss.SetNextIDToken(map[string]any{
				"sub":            "sub-1",
				"email":          "mike@example.com",
				"email_verified": oidctestsupport.OmitClaim,
			})
			iss.SetNextUserInfo(map[string]any{
				"sub":            "sub-1",
				"email":          uiEmail,
				"email_verified": true,
			})

			id, err := c.Exchange(t.Context(), "any-code", "the-verifier")
			require.NoError(t, err)
			assert.Equal(t, "mike@example.com", id.Email)
			assert.False(t, id.EmailVerified, "UserInfo email %q must not verify %q", uiEmail, id.Email)
			assert.Equal(t, 1, iss.UserInfoCalls())
		}
	})
}

func TestExchangeFailsWhenUserInfoReturnsHTTPError(t *testing.T) {
	iss := oidctestsupport.New(t)
	iss.SetUserInfoStatus(http.StatusInternalServerError)
	c := iss.Client(t)

	iss.SetNextIDToken(map[string]any{
		"sub":            "sub-err",
		"email":          oidctestsupport.OmitClaim,
		"email_verified": oidctestsupport.OmitClaim,
	})
	_, err := c.Exchange(t.Context(), "any-code", "the-verifier")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "userinfo")
	assert.Equal(t, 1, iss.UserInfoCalls())
}
