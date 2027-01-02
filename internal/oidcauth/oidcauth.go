// Package oidcauth wraps go-oidc and x/oauth2 into the small surface the auth
// handlers need: build an authorization-request URL (state, nonce, PKCE), and
// exchange an authorization code for a verified caller identity. ID-token
// verification (issuer, audience, expiry, signature) is delegated to go-oidc;
// nonce is returned for the caller to compare against the pending-login value.
package oidcauth

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Config is the operator-supplied OIDC configuration.
type Config struct {
	IssuerURL    string
	ClientID     string
	ClientSecret string
	RedirectURL  string
}

// Client is a configured OIDC relying party.
type Client struct {
	provider *oidc.Provider
	oauth2   *oauth2.Config
	verifier *oidc.IDTokenVerifier
}

// New performs OIDC discovery against the issuer and returns a Client. It makes
// a network call and is meant to run once at startup.
func New(ctx context.Context, cfg Config) (*Client, error) {
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery for %q: %w", cfg.IssuerURL, err)
	}
	return &Client{
		provider: provider,
		oauth2: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  cfg.RedirectURL,
			Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
	}, nil
}

// AuthCodeURL builds the authorization-request URL carrying state, nonce, and
// the S256 PKCE challenge derived from verifier.
func (c *Client) AuthCodeURL(state, nonce, verifier string) string {
	return c.oauth2.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
}

// Identity is the verified caller identity extracted from the ID token and,
// when the ID token omits email claims, the provider's UserInfo endpoint.
type Identity struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	Nonce         string
}

// flexibleBool accepts both JSON booleans and the string forms "true"/"false"
// that some OIDC providers emit for email_verified.
type flexibleBool bool

func (b *flexibleBool) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*b = false
		return nil
	}
	var v bool
	if err := json.Unmarshal(data, &v); err == nil {
		*b = flexibleBool(v)
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		switch s {
		case "true":
			*b = true
			return nil
		case "false":
			*b = false
			return nil
		}
	}
	return fmt.Errorf("expected boolean or \"true\"/\"false\", got %s", string(data))
}

type identityClaims struct {
	Email         string        `json:"email"`
	EmailVerified *flexibleBool `json:"email_verified"`
	Name          string        `json:"name"`
}

// Exchange swaps an authorization code (with its PKCE verifier) for a verified
// Identity: it exchanges at the token endpoint, then verifies the ID token's
// issuer, audience, expiry, and signature. When the ID token omits email or
// email_verified and the provider advertises a UserInfo endpoint, Exchange
// queries UserInfo and checks that its subject matches the ID token. The caller
// must still compare Nonce against the value it issued and enforce
// EmailVerified.
func (c *Client) Exchange(ctx context.Context, code, verifier string) (Identity, error) {
	tok, err := c.oauth2.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return Identity{}, fmt.Errorf("oidc token exchange: %w", err)
	}
	rawID, ok := tok.Extra("id_token").(string)
	if !ok || rawID == "" {
		return Identity{}, errors.New("oidc token response had no id_token")
	}
	idToken, err := c.verifier.Verify(ctx, rawID)
	if err != nil {
		return Identity{}, fmt.Errorf("verify id token: %w", err)
	}
	if idToken.Issuer == "" || idToken.Subject == "" {
		return Identity{}, errors.New("id token missing issuer or subject")
	}
	var claims identityClaims
	if err := idToken.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("parse id token claims: %w", err)
	}
	email := strings.TrimSpace(claims.Email)
	emailVerified := claims.EmailVerified != nil && bool(*claims.EmailVerified)
	name := strings.TrimSpace(claims.Name)

	if (email == "" || claims.EmailVerified == nil) && c.provider.UserInfoEndpoint() != "" && tok.AccessToken != "" {
		userInfo, err := c.provider.UserInfo(ctx, oauth2.StaticTokenSource(tok))
		if err != nil {
			return Identity{}, fmt.Errorf("fetch oidc userinfo: %w", err)
		}
		if userInfo.Subject != idToken.Subject {
			return Identity{}, errors.New("oidc userinfo subject mismatch")
		}
		var uiClaims identityClaims
		if err := userInfo.Claims(&uiClaims); err != nil {
			return Identity{}, fmt.Errorf("parse oidc userinfo claims: %w", err)
		}
		uiEmail := strings.TrimSpace(uiClaims.Email)
		switch {
		case email == "" && uiEmail != "":
			email = uiEmail
			emailVerified = uiClaims.EmailVerified != nil && bool(*uiClaims.EmailVerified)
		case email != "" && claims.EmailVerified == nil && uiClaims.EmailVerified != nil &&
			(uiEmail == "" || asciiEqualFold(uiEmail, email)):
			emailVerified = bool(*uiClaims.EmailVerified)
		}
		if name == "" {
			name = strings.TrimSpace(uiClaims.Name)
		}
	}

	return Identity{
		Issuer:        idToken.Issuer,
		Subject:       idToken.Subject,
		Email:         email,
		EmailVerified: emailVerified,
		Name:          name,
		Nonce:         idToken.Nonce,
	}, nil
}

// asciiEqualFold compares two strings case-insensitively on ASCII letters only
// so non-ASCII Unicode foldings (such as U+212A Kelvin sign to 'k') never match
// another user's ASCII email address.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
