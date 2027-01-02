// SPDX-License-Identifier: AGPL-3.0-only

// Package keys parses PlayOS Ed25519 seeds/public keys (hex, base64 or raw).
package keys

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ParseSeed accepts a 32-byte Ed25519 seed as 64 hex chars (optional trailing
// whitespace/newline), base64 (standard/raw) or raw 32 bytes.
func ParseSeed(raw []byte) (ed25519.PrivateKey, error) {
	if len(raw) == ed25519.SeedSize {
		return ed25519.NewKeyFromSeed(raw), nil
	}
	text := strings.TrimSpace(string(raw))
	if len(text) == 64 {
		if seed, err := hex.DecodeString(text); err == nil && len(seed) == ed25519.SeedSize {
			return ed25519.NewKeyFromSeed(seed), nil
		}
	}
	if seed, ok := decodeB64(text); ok && len(seed) == ed25519.SeedSize {
		return ed25519.NewKeyFromSeed(seed), nil
	}
	return nil, errors.New("invalid Ed25519 seed (expected 64 hex chars, base64 or 32 raw bytes)")
}

// ParsePublicKey accepts a 32-byte Ed25519 public key as 64 hex chars, base64
// (standard/raw) or raw 32 bytes.
func ParsePublicKey(raw []byte) (ed25519.PublicKey, error) {
	if len(raw) == ed25519.PublicKeySize {
		return ed25519.PublicKey(append([]byte(nil), raw...)), nil
	}
	text := strings.TrimSpace(string(raw))
	if len(text) == 64 {
		if key, err := hex.DecodeString(text); err == nil && len(key) == ed25519.PublicKeySize {
			return ed25519.PublicKey(key), nil
		}
	}
	if key, ok := decodeB64(text); ok && len(key) == ed25519.PublicKeySize {
		return ed25519.PublicKey(key), nil
	}
	return nil, errors.New("invalid Ed25519 public key (expected 64 hex chars, base64 or 32 raw bytes)")
}

func decodeB64(text string) ([]byte, bool) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(text); err == nil {
			return b, true
		}
	}
	return nil, false
}

// ParsePublicKeyList parses a comma-separated list of 64-hex/base64 keys.
func ParsePublicKeyList(raw string) ([]ed25519.PublicKey, error) {
	parts := strings.Split(raw, ",")
	out := make([]ed25519.PublicKey, 0, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			continue
		}
		key, err := ParsePublicKey([]byte(token))
		if err != nil {
			return nil, fmt.Errorf("allowed public key %q: %w", token, err)
		}
		out = append(out, key)
	}
	if len(out) == 0 {
		return nil, errors.New("no allowed public keys configured")
	}
	return out, nil
}

// LoadSeedFile reads a seed from a file.
func LoadSeedFile(path string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	priv, err := ParseSeed(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return priv, nil
}

// PublicKeyBase64 returns standard base64 of a 32-byte public key.
func PublicKeyBase64(pub ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub)
}

// Fingerprint returns the lowercase hex SHA-256 of a public key.
func Fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}
