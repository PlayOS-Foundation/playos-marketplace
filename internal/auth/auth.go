// SPDX-License-Identifier: AGPL-3.0-only

// Package auth validates Keycloak OIDC access tokens (RS256) for publisher
// and admin marketplace operations.
package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

var (
	// ErrUnauthorized marks a missing, malformed or invalid access token.
	ErrUnauthorized = errors.New("unauthorized")
	// ErrForbidden marks a valid token without publisher/admin role.
	ErrForbidden = errors.New("forbidden")
	// ErrUnavailable marks a JWKS fetch/parse failure.
	ErrUnavailable = errors.New("jwks unavailable")
)

const (
	maxTokenLen = 16 * 1024
	clockSkew   = 60 * time.Second
	maxCacheTTL = 10 * time.Minute
)

// Identity is the verified caller identity.
type Identity struct {
	Subject   string
	Name      string
	Roles     []string
	Publisher bool
	Admin     bool
}

// Config configures the verifier.
type Config struct {
	Issuer     string
	JWKSURL    string
	Clients    []string
	HTTPClient *http.Client
	Now        func() time.Time
	CacheTTL   time.Duration
}

// Verifier validates RS256 Keycloak access tokens against a JWKS endpoint.
type Verifier struct {
	cfg      Config
	client   *http.Client
	now      func() time.Time
	cacheTTL time.Duration
	clients  map[string]bool
	fetchMu  sync.Mutex
	mu       sync.RWMutex
	keys     map[string]*rsa.PublicKey
	fetched  time.Time
}

// NewVerifier creates a token verifier.
func NewVerifier(cfg Config) (*Verifier, error) {
	if cfg.Issuer == "" || cfg.JWKSURL == "" {
		return nil, errors.New("issuer and JWKS URL are required")
	}
	if len(cfg.Clients) == 0 {
		return nil, errors.New("at least one allowed client is required")
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	ttl := cfg.CacheTTL
	if ttl <= 0 {
		ttl = maxCacheTTL
	}
	clients := make(map[string]bool, len(cfg.Clients))
	for _, c := range cfg.Clients {
		clients[c] = true
	}
	return &Verifier{
		cfg:      cfg,
		client:   client,
		now:      now,
		cacheTTL: ttl,
		clients:  clients,
		keys:     make(map[string]*rsa.PublicKey),
	}, nil
}

// Authenticate validates a bearer token and role requirements.
func (v *Verifier) Authenticate(ctx context.Context, token string) (Identity, error) {
	token = strings.TrimSpace(token)
	if token == "" || len(token) > maxTokenLen {
		return Identity{}, fmt.Errorf("%w: missing or oversized token", ErrUnauthorized)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return Identity{}, fmt.Errorf("%w: malformed token", ErrUnauthorized)
	}
	hb, err := b64Decode(parts[0])
	if err != nil {
		return Identity{}, fmt.Errorf("%w: bad header", ErrUnauthorized)
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(hb, &header); err != nil {
		return Identity{}, fmt.Errorf("%w: bad header", ErrUnauthorized)
	}
	if header.Alg != "RS256" || header.Kid == "" {
		return Identity{}, fmt.Errorf("%w: unsupported token algorithm", ErrUnauthorized)
	}
	cb, err := b64Decode(parts[1])
	if err != nil {
		return Identity{}, fmt.Errorf("%w: bad payload", ErrUnauthorized)
	}
	sig, err := b64Decode(parts[2])
	if err != nil || len(sig) < 128 || len(sig) > 1024 {
		return Identity{}, fmt.Errorf("%w: bad signature encoding", ErrUnauthorized)
	}
	pub, err := v.keyFor(ctx, header.Kid)
	if err != nil {
		return Identity{}, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return Identity{}, fmt.Errorf("%w: invalid signature", ErrUnauthorized)
	}

	dec := json.NewDecoder(strings.NewReader(string(cb)))
	dec.UseNumber()
	var claims map[string]any
	if err := dec.Decode(&claims); err != nil {
		return Identity{}, fmt.Errorf("%w: bad payload", ErrUnauthorized)
	}
	iss, _ := claims["iss"].(string)
	if strings.TrimRight(iss, "/") != strings.TrimRight(v.cfg.Issuer, "/") {
		return Identity{}, fmt.Errorf("%w: issuer mismatch", ErrUnauthorized)
	}
	now := v.now()
	exp, ok := numericDate(claims["exp"])
	if !ok || now.After(exp.Add(clockSkew)) {
		return Identity{}, fmt.Errorf("%w: token expired", ErrUnauthorized)
	}
	if nbfRaw, present := claims["nbf"]; present {
		if nbf, ok := numericDate(nbfRaw); !ok || now.Add(clockSkew).Before(nbf) {
			return Identity{}, fmt.Errorf("%w: token not yet valid", ErrUnauthorized)
		}
	}
	sub, _ := claims["sub"].(string)
	if sub == "" || len(sub) > 256 {
		return Identity{}, fmt.Errorf("%w: invalid subject", ErrUnauthorized)
	}
	if !v.clientAllowed(claims) {
		return Identity{}, fmt.Errorf("%w: token client not allowed", ErrUnauthorized)
	}
	name, _ := claims["preferred_username"].(string)
	if name == "" {
		name, _ = claims["username"].(string)
	}
	if len(name) > 128 {
		name = name[:128]
	}
	roles := collectRoles(claims)
	id := Identity{Subject: sub, Name: name, Roles: roles}
	for _, r := range roles {
		if r == "admin" {
			id.Admin = true
			id.Publisher = true
		}
		if r == "publisher" {
			id.Publisher = true
		}
	}
	if !id.Publisher {
		return Identity{}, fmt.Errorf("%w: publisher role required", ErrForbidden)
	}
	return id, nil
}

func (v *Verifier) clientAllowed(claims map[string]any) bool {
	if azp, _ := claims["azp"].(string); azp != "" && v.clients[azp] {
		return true
	}
	switch aud := claims["aud"].(type) {
	case string:
		return v.clients[aud]
	case []any:
		for _, a := range aud {
			if s, ok := a.(string); ok && v.clients[s] {
				return true
			}
		}
	}
	return false
}

func collectRoles(claims map[string]any) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(v any) {
		arr, ok := v.([]any)
		if !ok {
			return
		}
		for _, item := range arr {
			if s, ok := item.(string); ok && s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	if ra, ok := claims["realm_access"].(map[string]any); ok {
		add(ra["roles"])
	}
	add(claims["roles"])
	return out
}

func numericDate(v any) (time.Time, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return time.Time{}, false
	}
	f, err := n.Float64()
	if err != nil {
		return time.Time{}, false
	}
	sec := int64(f)
	return time.Unix(sec, 0), true
}

func b64Decode(s string) ([]byte, error) {
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.URLEncoding.DecodeString(s)
}

func (v *Verifier) keyFor(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.RLock()
	key := v.keys[kid]
	fetched := v.fetched
	v.mu.RUnlock()
	if key != nil && v.now().Sub(fetched) < v.cacheTTL {
		return key, nil
	}
	if err := v.refresh(ctx); err != nil {
		if key != nil {
			return key, nil
		}
		return nil, err
	}
	v.mu.RLock()
	key = v.keys[kid]
	v.mu.RUnlock()
	if key == nil {
		return nil, fmt.Errorf("%w: unknown signing key %q", ErrUnauthorized, kid)
	}
	return key, nil
}

func (v *Verifier) refresh(ctx context.Context) error {
	v.fetchMu.Lock()
	defer v.fetchMu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.JWKSURL, nil)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: jwks fetch failed (HTTP %d)", ErrUnavailable, resp.StatusCode)
	}
	var doc struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			Use string `json:"use"`
			Alg string `json:"alg"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("%w: bad JWKS JSON", ErrUnavailable)
	}
	keys := make(map[string]*rsa.PublicKey)
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || k.Kid == "" {
			continue
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if k.Alg != "" && k.Alg != "RS256" {
			continue
		}
		nb, err := b64Decode(k.N)
		if err != nil {
			continue
		}
		eb, err := b64Decode(k.E)
		if err != nil {
			continue
		}
		n := new(big.Int).SetBytes(nb)
		e := new(big.Int).SetBytes(eb)
		if n.BitLen() < 1024 || !e.IsInt64() || e.Int64() < 3 || e.Int64() > 1<<31 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: n, E: int(e.Int64())}
	}
	if len(keys) == 0 {
		return fmt.Errorf("%w: JWKS has no usable RS256 keys", ErrUnavailable)
	}
	v.mu.Lock()
	v.keys = keys
	v.fetched = v.now()
	v.mu.Unlock()
	return nil
}
