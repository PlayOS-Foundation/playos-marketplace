// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type testKey struct {
	kid  string
	priv *rsa.PrivateKey
}

func newRSAKey(t *testing.T, kid string) testKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return testKey{kid: kid, priv: priv}
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

type jwksServer struct {
	mu   sync.Mutex
	keys []testKey
	srv  *httptest.Server
	fail bool
}

func newJWKS(t *testing.T, keys ...testKey) *jwksServer {
	j := &jwksServer{keys: keys}
	j.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.fail {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		out := make([]map[string]any, 0, len(j.keys))
		for _, k := range j.keys {
			pub := k.priv.PublicKey
			eb := big.NewInt(int64(pub.E)).Bytes()
			out = append(out, map[string]any{
				"kty": "RSA", "kid": k.kid, "use": "sig", "alg": "RS256",
				"n": b64url(pub.N.Bytes()), "e": b64url(eb),
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": out})
	}))
	t.Cleanup(j.srv.Close)
	return j
}

func signJWT(t *testing.T, k testKey, claims map[string]any) string {
	t.Helper()
	hb, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": k.kid})
	cb, _ := json.Marshal(claims)
	input := b64url(hb) + "." + b64url(cb)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k.priv, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + b64url(sig)
}

func baseClaims(now time.Time) map[string]any {
	return map[string]any{
		"iss":                "https://auth.playos.dev/realms/playos",
		"sub":                "pub-account-1",
		"azp":                "playos-publisher",
		"exp":                now.Add(300 * time.Second).Unix(),
		"iat":                now.Unix(),
		"preferred_username": "publisher-one",
		"realm_access": map[string]any{
			"roles": []string{"publisher", "player"},
		},
	}
}

func TestAuthenticateValidAndRoles(t *testing.T) {
	k := newRSAKey(t, "k1")
	j := newJWKS(t, k)
	now := time.Unix(1798300000, 0)
	v, err := NewVerifier(Config{
		Issuer:  "https://auth.playos.dev/realms/playos/",
		JWKSURL: j.srv.URL,
		Clients: []string{"playos-web", "playos-publisher"},
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	id, err := v.Authenticate(context.Background(), signJWT(t, k, baseClaims(now)))
	if err != nil {
		t.Fatalf("valid publisher token rejected: %v", err)
	}
	if id.Subject != "pub-account-1" || id.Name != "publisher-one" || !id.Publisher || id.Admin {
		t.Fatalf("identity = %+v", id)
	}

	adminClaims := baseClaims(now)
	adminClaims["realm_access"] = map[string]any{"roles": []string{"admin"}}
	adminClaims["azp"] = "playos-web"
	id, err = v.Authenticate(context.Background(), signJWT(t, k, adminClaims))
	if err != nil || !id.Admin || !id.Publisher {
		t.Fatalf("admin token: %+v err=%v", id, err)
	}

	// Top-level "roles" claim also accepted.
	rolesClaims := baseClaims(now)
	delete(rolesClaims, "realm_access")
	rolesClaims["roles"] = []string{"publisher"}
	if _, err := v.Authenticate(context.Background(), signJWT(t, k, rolesClaims)); err != nil {
		t.Fatalf("top-level roles claim: %v", err)
	}
}

func TestAuthenticateNegative(t *testing.T) {
	k := newRSAKey(t, "k1")
	j := newJWKS(t, k)
	now := time.Unix(1798300000, 0)
	v, _ := NewVerifier(Config{
		Issuer:  "https://auth.playos.dev/realms/playos",
		JWKSURL: j.srv.URL,
		Clients: []string{"playos-web", "playos-publisher"},
		Now:     func() time.Time { return now },
	})
	good := signJWT(t, k, baseClaims(now))
	if _, err := v.Authenticate(context.Background(), good); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		token func() string
		want  error
	}{
		{"empty", func() string { return "" }, ErrUnauthorized},
		{"malformed", func() string { return "a.b" }, ErrUnauthorized},
		{"player only", func() string {
			c := baseClaims(now)
			c["realm_access"] = map[string]any{"roles": []string{"player"}}
			return signJWT(t, k, c)
		}, ErrForbidden},
		{"expired", func() string {
			c := baseClaims(now)
			c["exp"] = now.Add(-2 * time.Minute).Unix()
			return signJWT(t, k, c)
		}, ErrUnauthorized},
		{"not yet valid", func() string {
			c := baseClaims(now)
			c["nbf"] = now.Add(5 * time.Minute).Unix()
			return signJWT(t, k, c)
		}, ErrUnauthorized},
		{"wrong issuer", func() string {
			c := baseClaims(now)
			c["iss"] = "https://evil.example/realms/playos"
			return signJWT(t, k, c)
		}, ErrUnauthorized},
		{"wrong client", func() string {
			c := baseClaims(now)
			c["azp"] = "other-client"
			return signJWT(t, k, c)
		}, ErrUnauthorized},
		{"missing subject", func() string {
			c := baseClaims(now)
			delete(c, "sub")
			return signJWT(t, k, c)
		}, ErrUnauthorized},
		{"wrong key", func() string {
			other := newRSAKey(t, "k1")
			return signJWT(t, other, baseClaims(now))
		}, ErrUnauthorized},
		{"unknown kid", func() string {
			other := newRSAKey(t, "k-unknown")
			return signJWT(t, other, baseClaims(now))
		}, ErrUnauthorized},
		{"alg none", func() string {
			hb, _ := json.Marshal(map[string]any{"alg": "none", "kid": "k1"})
			cb, _ := json.Marshal(baseClaims(now))
			return b64url(hb) + "." + b64url(cb) + "."
		}, ErrUnauthorized},
		{"too long", func() string { return string(make([]byte, maxTokenLen+1)) }, ErrUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := v.Authenticate(context.Background(), tc.token())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err=%v want %v", err, tc.want)
			}
		})
	}
}

func TestJWKSRotationAndUnavailable(t *testing.T) {
	k1 := newRSAKey(t, "k1")
	k2 := newRSAKey(t, "k2")
	j := newJWKS(t, k1)
	now := time.Unix(1798300000, 0)
	v, _ := NewVerifier(Config{
		Issuer:  "https://auth.playos.dev/realms/playos",
		JWKSURL: j.srv.URL,
		Clients: []string{"playos-publisher"},
		Now:     func() time.Time { return now },
	})
	if _, err := v.Authenticate(context.Background(), signJWT(t, k1, baseClaims(now))); err != nil {
		t.Fatal(err)
	}
	j.mu.Lock()
	j.keys = []testKey{k1, k2}
	j.mu.Unlock()
	if _, err := v.Authenticate(context.Background(), signJWT(t, k2, baseClaims(now))); err != nil {
		t.Fatalf("rotation refresh failed: %v", err)
	}
	// JWKS unavailable: a fresh verifier returns ErrUnavailable.
	j.mu.Lock()
	j.fail = true
	j.mu.Unlock()
	v2, _ := NewVerifier(Config{
		Issuer: "https://auth.playos.dev/realms/playos", JWKSURL: j.srv.URL,
		Clients: []string{"playos-publisher"}, Now: func() time.Time { return now },
	})
	if _, err := v2.Authenticate(context.Background(), signJWT(t, k1, baseClaims(now))); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unavailable err=%v", err)
	}
}
