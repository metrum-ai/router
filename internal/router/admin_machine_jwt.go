// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

type adminMachineJWTSubject struct{ Claim, Value, Subject string }
type adminMachineJWTConfig struct {
	// Test-only hook; not a configuration key. Runtime construction leaves false.
	allowInsecureLoopback                                    bool
	outboundTLS                                              outboundTLSPolicy
	Issuer, Audience, Kind                                   string
	Algorithms                                               []string
	MaxLifetime, ClockSkew                                   time.Duration
	JWKSCacheTTL, JWKSRefreshMinInterval, JWKSRequestTimeout time.Duration
	clockSkewExplicit                                        bool // preserves configured 0s rather than applying a default
	Subjects                                                 []adminMachineJWTSubject
	// Exact additional host[:port] authorities; HTTPS port 443 is implicit.
	// No wildcard/URL entries. The issuer's own authority is always allowed.
	AllowedJWKSHosts []string
	// Per-issuer opt-in for private/special-use egress; HTTPS remains required.
	AllowPrivateNetwork bool
	// Provider compatibility opt-out for absent or generic JWT typ only.
	// Requires a dedicated admin audience; explicit id+jwt remains forbidden.
	AllowLegacyTokenType bool
}

type adminMachineJWTAuthenticator struct {
	cfg                                      adminMachineJWTConfig
	algorithms                               []jose.SignatureAlgorithm
	client                                   *http.Client
	jwksURL                                  string
	mu                                       sync.Mutex
	refreshing                               chan struct{}
	keys                                     jose.JSONWebKeySet
	expires, lastUnknownRefresh, lastAttempt time.Time
}

const machineJWKSTTL = 5 * time.Minute
const machineJWKSRefreshInterval = 30 * time.Second

func normalizeMachineJWTJWKSSettings(cfg *adminMachineJWTConfig) error {
	if cfg.JWKSCacheTTL == 0 {
		cfg.JWKSCacheTTL = machineJWKSTTL
	}
	if cfg.JWKSRefreshMinInterval == 0 {
		cfg.JWKSRefreshMinInterval = machineJWKSRefreshInterval
	}
	if cfg.JWKSRequestTimeout == 0 {
		cfg.JWKSRequestTimeout = 5 * time.Second
	}
	if cfg.JWKSCacheTTL < time.Millisecond || cfg.JWKSCacheTTL > time.Hour || cfg.JWKSRefreshMinInterval < time.Millisecond || cfg.JWKSRefreshMinInterval > cfg.JWKSCacheTTL || cfg.JWKSRequestTimeout < time.Millisecond || cfg.JWKSRequestTimeout > 30*time.Second {
		return errors.New("admin JWT JWKS settings invalid")
	}
	return nil
}

func machineIssuerEndpoint(raw string, testLoopback bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return testLoopback && u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}

func newAdminMachineJWTAuthenticator(ctx context.Context, cfg adminMachineJWTConfig, client *http.Client) (*adminMachineJWTAuthenticator, error) {
	cfg.allowInsecureLoopback = cfg.allowInsecureLoopback && client != nil
	if err := normalizeMachineJWTJWKSSettings(&cfg); err != nil {
		return nil, err
	}
	if cfg.Issuer == "" || cfg.Audience == "" || len(cfg.Subjects) == 0 || !machineIssuerEndpoint(cfg.Issuer, cfg.allowInsecureLoopback) {
		return nil, errors.New("admin JWT issuer, audience or subjects invalid")
	}
	issuerURL, _ := url.Parse(cfg.Issuer) // parsed by machineIssuerEndpoint above
	if issuerURL.RawQuery != "" {
		return nil, errors.New("admin JWT issuer query forbidden")
	}
	cfg.AllowedJWKSHosts = append([]string(nil), cfg.AllowedJWKSHosts...)
	if len(cfg.AllowedJWKSHosts) > 16 {
		return nil, errors.New("admin JWT JWKS host allowlist too large")
	}
	for _, host := range cfg.AllowedJWKSHosts {
		if _, ok := machineJWTAllowedHost(host); !ok {
			return nil, errors.New("admin JWT JWKS host allowlist invalid")
		}
	}
	if cfg.MaxLifetime == 0 {
		cfg.MaxLifetime = time.Hour
	}
	if cfg.ClockSkew == 0 && !cfg.clockSkewExplicit {
		cfg.ClockSkew = 30 * time.Second
	}
	if cfg.MaxLifetime < 0 || cfg.ClockSkew < 0 || cfg.ClockSkew > time.Minute {
		return nil, errors.New("admin JWT lifetime or skew invalid")
	}
	if cfg.Kind == "" {
		cfg.Kind = "oauth"
	}
	if cfg.Kind != "oauth" && cfg.Kind != "federated" {
		return nil, errors.New("admin JWT kind invalid")
	}
	cfg.Subjects = append([]adminMachineJWTSubject(nil), cfg.Subjects...)
	seen := map[string]string{}
	for _, mapping := range cfg.Subjects {
		if (mapping.Claim != "sub" && mapping.Claim != "client_id") || mapping.Value == "" || strings.TrimSpace(mapping.Subject) == "" {
			return nil, errors.New("admin JWT immutable subject mapping invalid")
		}
		id := mapping.Claim + "\x00" + mapping.Value
		if previous := seen[id]; previous != "" && previous != mapping.Subject {
			return nil, errors.New("admin JWT subject mapping ambiguous")
		}
		seen[id] = mapping.Subject
	}
	if len(cfg.Algorithms) == 0 {
		cfg.Algorithms = []string{"RS256", "ES256"}
	}
	a := &adminMachineJWTAuthenticator{cfg: cfg}
	for _, alg := range cfg.Algorithms {
		switch alg {
		case "RS256", "ES256":
		default:
			return nil, errors.New("admin JWT asymmetric algorithm required")
		}
		a.algorithms = append(a.algorithms, jose.SignatureAlgorithm(alg))
	}
	boundedClient, err := newMachineJWTHTTPClient(cfg, client)
	if err != nil {
		return nil, err
	}
	a.client = boundedClient
	var discovery struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := a.fetchJSON(ctx, strings.TrimRight(cfg.Issuer, "/")+"/.well-known/openid-configuration", &discovery); err != nil {
		return nil, err
	}
	if discovery.Issuer != cfg.Issuer || !machineJWTEndpointAllowed(cfg, discovery.JWKSURI) {
		return nil, errors.New("admin JWT discovery invalid")
	}
	a.jwksURL = discovery.JWKSURI
	keys, err := a.fetchKeys(ctx)
	if err != nil {
		return nil, err
	}
	a.keys = keys
	a.expires = time.Now().Add(a.cfg.JWKSCacheTTL)
	a.lastAttempt = time.Now()
	return a, nil
}

func (a *adminMachineJWTAuthenticator) fetchJSON(ctx context.Context, endpoint string, dest any) error {
	if !machineJWTEndpointAllowed(a.cfg, endpoint) {
		return errors.New("admin JWT endpoint forbidden")
	}
	timeout := a.cfg.JWKSRequestTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second // unnormalized direct fixture
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return errors.New("admin JWT discovery request invalid")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return errors.New("admin JWT discovery unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("admin JWT discovery rejected")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return errors.New("admin JWT discovery oversized or unreadable")
	}
	if json.Unmarshal(data, dest) != nil {
		return errors.New("admin JWT discovery malformed")
	}
	return nil
}

// fetchKeys performs bounded I/O without holding the cache lock.
func (a *adminMachineJWTAuthenticator) fetchKeys(ctx context.Context) (jose.JSONWebKeySet, error) {
	var keys jose.JSONWebKeySet
	if err := a.fetchJSON(ctx, a.jwksURL, &keys); err != nil {
		return keys, err
	}
	if len(keys.Keys) == 0 || len(keys.Keys) > 128 {
		return jose.JSONWebKeySet{}, errors.New("admin JWKS key count invalid")
	}
	return keys, nil
}

func machineJWTKeyMatches(key jose.JSONWebKey, alg string) bool {
	if !key.Valid() || !key.IsPublic() || (key.Use != "" && key.Use != "sig") || (key.Algorithm != "" && key.Algorithm != alg) {
		return false
	}
	switch k := key.Key.(type) {
	case *rsa.PublicKey:
		return k.N.BitLen() >= 2048 && k.N.BitLen() <= 8192 && alg == "RS256"
	case *ecdsa.PublicKey:
		return alg == "ES256" && k.Curve.Params().Name == "P-256"
	}
	return false
}

func (a *adminMachineJWTAuthenticator) key(ctx context.Context, kid, alg string) (jose.JSONWebKey, error) {
	for {
		if ctx.Err() != nil {
			return jose.JSONWebKey{}, ErrInvalidCredential
		}
		a.mu.Lock()
		now := time.Now()
		fresh := now.Before(a.expires)
		matching := a.keys.Key(kid)
		if fresh && len(matching) > 0 {
			a.mu.Unlock()
			if len(matching) != 1 || !machineJWTKeyMatches(matching[0], alg) {
				return jose.JSONWebKey{}, ErrInvalidCredential
			}
			return matching[0], nil
		}
		// Known keys in a fresh cache never wait for unknown-key refresh I/O.
		// Requests needing refreshed trust coalesce and can cancel independently.
		if done := a.refreshing; done != nil {
			a.mu.Unlock()
			select {
			case <-ctx.Done():
				return jose.JSONWebKey{}, ErrInvalidCredential
			case <-done:
				continue
			}
		}
		if !fresh && now.Sub(a.lastAttempt) < a.cfg.JWKSRefreshMinInterval || fresh && now.Sub(a.lastUnknownRefresh) < a.cfg.JWKSRefreshMinInterval {
			a.mu.Unlock()
			return jose.JSONWebKey{}, ErrInvalidCredential
		}
		done := make(chan struct{})
		a.refreshing = done
		a.lastAttempt = now
		if len(matching) == 0 {
			a.lastUnknownRefresh = now
		}
		a.mu.Unlock()
		// The initiating request does not own this shared refresh lifetime.
		// A disconnect must not consume the refresh slot while cancelling I/O
		// needed by other requests. All waiters, including the initiator, can
		// independently cancel; the shared work has its own bounded timeout.
		go func() {
			refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.JWKSRequestTimeout)
			defer cancel()
			keys, err := a.fetchKeys(refreshCtx)
			a.mu.Lock()
			if err == nil {
				a.keys = keys
				a.expires = time.Now().Add(a.cfg.JWKSCacheTTL)
			}
			a.refreshing = nil
			close(done)
			a.mu.Unlock()
		}()
		select {
		case <-ctx.Done():
			return jose.JSONWebKey{}, ErrInvalidCredential
		case <-done:
		}
	}
}

// Private verified token result is not yet an authenticated Principal: a cnf
// claim still requires its sender proof before it may leave the dispatcher.
type adminVerifiedMachineJWT struct {
	principal    Principal
	confirmation json.RawMessage
	claims       map[string]json.RawMessage
}

func (a *adminMachineJWTAuthenticator) Authenticate(ctx context.Context, r *http.Request) (Principal, error) {
	if ctx == nil || ctx.Err() != nil || r == nil {
		return Principal{}, ErrInvalidCredential
	}
	raw := bearerTokenFromRequest(r)
	if raw == "" || strings.HasPrefix(raw, adminAPIKeyPrefix) {
		return Principal{}, ErrNoCredential
	}
	verified, err := a.verifyToken(ctx, raw)
	if err != nil {
		return Principal{}, err
	}
	// Standalone use continues to reject every bound token. Only the runtime
	// dispatcher can complete proof verification and return its identity.
	if len(verified.confirmation) != 0 {
		return Principal{}, ErrInvalidCredential
	}
	return verified.principal, nil
}

func (a *adminMachineJWTAuthenticator) verifyToken(ctx context.Context, raw string) (adminVerifiedMachineJWT, error) {
	var zero adminVerifiedMachineJWT
	if ctx == nil || ctx.Err() != nil || raw == "" || len(raw) > maxMachineCredentialBytes {
		return zero, ErrInvalidCredential
	}
	token, err := jwt.ParseSigned(raw, a.algorithms)
	if err != nil || len(token.Headers) != 1 || token.Headers[0].KeyID == "" {
		return zero, ErrInvalidCredential
	}
	header := token.Headers[0]
	typeValue, present := header.ExtraHeaders[jose.HeaderKey("typ")]
	tokenType, stringType := typeValue.(string)
	if present && !stringType {
		return zero, ErrInvalidCredential
	}
	switch strings.ToLower(tokenType) {
	case "at+jwt", "application/at+jwt":
	case "", "jwt":
		if !a.cfg.AllowLegacyTokenType {
			return zero, ErrInvalidCredential
		}
	default:
		return zero, ErrInvalidCredential
	}
	key, err := a.key(ctx, header.KeyID, header.Algorithm)
	if err != nil {
		return zero, ErrInvalidCredential
	}
	var claims struct {
		jwt.Claims
		ClientID     string          `json:"client_id"`
		Confirmation json.RawMessage `json:"cnf"`
	}
	var signedClaims map[string]json.RawMessage
	if token.Claims(key.Key, &claims) != nil || token.Claims(key.Key, &signedClaims) != nil {
		return zero, ErrInvalidCredential
	}
	now := time.Now()
	skew := a.cfg.ClockSkew
	if claims.Issuer != a.cfg.Issuer || !claims.Audience.Contains(a.cfg.Audience) || claims.Expiry == nil || claims.IssuedAt == nil {
		return zero, ErrInvalidCredential
	}
	exp, iat := claims.Expiry.Time(), claims.IssuedAt.Time()
	if !exp.After(iat) || exp.Sub(iat) > a.cfg.MaxLifetime || !now.Before(exp.Add(skew)) || iat.After(now.Add(skew)) || claims.NotBefore != nil && claims.NotBefore.Time().After(now.Add(skew)) {
		return zero, ErrInvalidCredential
	}
	subject, credentialID := "", ""
	for _, mapping := range a.cfg.Subjects {
		value := claims.Subject
		if mapping.Claim == "client_id" {
			value = claims.ClientID
		}
		if value != mapping.Value {
			continue
		}
		if subject != "" && subject != mapping.Subject {
			return zero, ErrInvalidCredential
		}
		subject = mapping.Subject
		credentialID = mapping.Claim + ":" + mapping.Value
	}
	if subject == "" || ctx.Err() != nil {
		return zero, ErrInvalidCredential
	}
	return adminVerifiedMachineJWT{principal: Principal{Subject: subject, Kind: a.cfg.Kind, Issuer: a.cfg.Issuer, CredentialID: credentialID}, confirmation: claims.Confirmation, claims: signedClaims}, nil
}
