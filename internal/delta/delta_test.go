// SPDX-License-Identifier: AGPL-3.0-only

package delta

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func testPubKey() ed25519.PublicKey {
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	return ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
}

func testPrivKey() ed25519.PrivateKey {
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	return ed25519.NewKeyFromSeed(seed)
}

func TestVerifyFixtureDelta(t *testing.T) {
	res, derr := VerifyFile(filepath.Join("testdata", "fixture-1.0.0-to-1.0.1.gpd"), Options{
		AllowedPublicKeys:    []ed25519.PublicKey{testPubKey()},
		MaxAPIVersion:        1,
		AllowedArchitectures: []string{"x86_64"},
	})
	if derr != nil {
		t.Fatalf("fixture delta rejected: %s: %s", derr.Code, derr.Message)
	}
	if res.Header.AppID != "com.example.fixture" ||
		res.Header.BaseVersion != "1.0.0" ||
		res.Header.TargetVersion != "1.0.1" ||
		res.Header.BaseSHA256 != "87ab7193f6a3d77d1b5c2546c59dd3ad05c02a0aa46bf893151a2c823c48d6b7" ||
		res.Size <= 0 || res.SHA256 == "" {
		t.Fatalf("unexpected delta result: %+v", res)
	}
	if res.Header.OpCount == 0 || res.Header.FileCount == 0 {
		t.Fatalf("expected file/op counts: %+v", res.Header)
	}
}

func TestDeltaTamperAndCompatibility(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "fixture-1.0.0-to-1.0.1.gpd"))
	if err != nil {
		t.Fatal(err)
	}
	write := func(b []byte) string {
		p := filepath.Join(t.TempDir(), "d.gpd")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	opts := Options{AllowedPublicKeys: []ed25519.PublicKey{testPubKey()}, MaxAPIVersion: 1,
		AllowedArchitectures: []string{"x86_64"}}

	bad := append([]byte(nil), raw...)
	bad[len(bad)-1] ^= 1
	if _, derr := VerifyFile(write(bad), opts); derr == nil || derr.Code != "invalid_signature" {
		t.Fatalf("bad sig: got %+v", derr)
	}
	badHeader := append([]byte(nil), raw...)
	badHeader[10] ^= 1
	if _, derr := VerifyFile(write(badHeader), opts); derr == nil ||
		(derr.Code != "invalid_structure" && derr.Code != "invalid_header" && derr.Code != "invalid_signature") {
		t.Fatalf("bad header: got %+v", derr)
	}
	wrong := ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey)
	if _, derr := VerifyFile(filepath.Join("testdata", "fixture-1.0.0-to-1.0.1.gpd"), Options{
		AllowedPublicKeys: []ed25519.PublicKey{wrong}, MaxAPIVersion: 1}); derr == nil || derr.Code != "invalid_signature" {
		t.Fatalf("wrong key: got %+v", derr)
	}
	noArch := opts
	noArch.AllowedArchitectures = []string{"aarch64"}
	if _, derr := VerifyFile(filepath.Join("testdata", "fixture-1.0.0-to-1.0.1.gpd"), noArch); derr == nil || derr.Code != "arch_mismatch" {
		t.Fatalf("arch: got %+v", derr)
	}
	maxAPI := opts
	maxAPI.MaxAPIVersion = 0
	_ = maxAPI
	lowAPI := opts
	lowAPI.MaxAPIVersion = 0
	if _, derr := VerifyFile(filepath.Join("testdata", "fixture-1.0.0-to-1.0.1.gpd"), lowAPI); derr != nil {
		t.Fatalf("max_api=0 should skip compatibility: %+v", derr)
	}
	if _, derr := VerifyFile(filepath.Join("testdata", "fixture-1.0.0-to-1.0.1.gpd"), Options{
		AllowedPublicKeys: []ed25519.PublicKey{testPubKey()}, MaxAPIVersion: 1,
		AllowedArchitectures: []string{"x86_64"}, MaxUploadBytes: 10}); derr == nil || derr.Code != "delta_too_large" {
		t.Fatalf("too large: got %+v", derr)
	}
}

func TestBuildAndVerifyIndex(t *testing.T) {
	priv := testPrivKey()
	body, err := BuildSigned("official", "2026-12-28T00:00:00Z", []IndexItem{{
		AppID: "com.example.fixture", FromVersion: "1.0.0", FromSHA256: "a",
		ToVersion: "1.0.1", ToSHA256: "b", Format: "gpd-1",
		Size: 12, SHA256: "c", URL: "https://store.example/deltas/x.gpd",
	}}, priv)
	if err != nil {
		t.Fatal(err)
	}
	// Index signature verifies with the store public key; malformed item hashes
	// still parse as strings here (server constructs items from validated rows).
	idx, derr := VerifyIndex(body, priv.Public().(ed25519.PublicKey))
	if derr != nil {
		t.Fatalf("index verify: %+v", derr)
	}
	if idx.DeltasVersion != 1 || len(idx.Items) != 1 || idx.Items[0].AppID != "com.example.fixture" {
		t.Fatalf("unexpected index: %+v", idx)
	}
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	m["signature"] = "AAAA"
	bad, _ := json.Marshal(m)
	if _, derr := VerifyIndex(bad, priv.Public().(ed25519.PublicKey)); derr == nil || derr.Code != "invalid_deltas_signature" {
		t.Fatalf("tampered index: %+v", derr)
	}
}
