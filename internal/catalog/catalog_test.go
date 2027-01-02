// SPDX-License-Identifier: AGPL-3.0-only

package catalog

import (
	"bytes"
	"crypto/ed25519"
	"os"
	"testing"
)

func testStoreKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(0x21 + i)
	}
	return ed25519.NewKeyFromSeed(seed)
}

func TestBuildSignedMatchesPythonGolden(t *testing.T) {
	priv := testStoreKey(t)
	golden, err := os.ReadFile("testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	item := Item{
		AppID:       "com.example.fixture",
		Type:        "game",
		Version:     "1.0.0",
		Size:        1217,
		SHA256:      "87ab7193f6a3d77d1b5c2546c59dd3ad05c02a0aa46bf893151a2c823c48d6b7",
		URL:         "https://store.example/packages/com.example.fixture/1.0.0/com.example.fixture-1.0.0.gpk",
		MinAPI:      1,
		Name:        "Fixture",
		Description: "Fixture game",
		IconURL:     "https://store.example/packages/com.example.fixture/1.0.0/icon.png",
	}
	got, _, err := BuildSigned("official", "2026-12-27T00:00:00Z", []Item{item}, priv)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, golden) {
		t.Fatalf("canonical catalog mismatch:\n got: %s\nwant: %s", got, golden)
	}
	pub := priv.Public().(ed25519.PublicKey)
	cat, err := Verify(golden, pub)
	if err != nil {
		t.Fatalf("verify golden: %v", err)
	}
	if cat.StoreID != "official" || len(cat.Items) != 1 || cat.Items[0].AppID != "com.example.fixture" {
		t.Fatalf("unexpected catalog: %+v", cat)
	}
	// Tamper detection.
	bad := append([]byte(nil), golden...)
	idx := bytes.Index(bad, []byte("Fixture"))
	bad[idx] = 'f'
	if _, err := Verify(bad, pub); err == nil {
		t.Fatal("tampered catalog verified")
	}
	// Wrong key.
	wrongSeed := append([]byte(nil), make([]byte, 32)...)
	if _, err := Verify(golden, ed25519.NewKeyFromSeed(wrongSeed).Public().(ed25519.PublicKey)); err == nil {
		t.Fatal("catalog verified with wrong key")
	}
}

func TestBuildSignedEmptyAndEscaping(t *testing.T) {
	priv := testStoreKey(t)
	got, sig, err := BuildSigned("official", "2026-12-27T00:00:00Z", nil, priv)
	if err != nil {
		t.Fatal(err)
	}
	if sig == "" || !bytes.Contains(got, []byte(`"items":[]`)) {
		t.Fatalf("empty catalog malformed: %s", got)
	}
	if _, err := Verify(got, priv.Public().(ed25519.PublicKey)); err != nil {
		t.Fatalf("empty catalog verify: %v", err)
	}
	// Special characters must match Python ensure_ascii=False canonical JSON.
	item := Item{AppID: "com.example.x", Type: "game", Version: "1", Size: 1,
		SHA256: "0000000000000000000000000000000000000000000000000000000000000000",
		URL:    "https://store.example/x.gpk", MinAPI: 1,
		Name: "<A&B> \"quoted\" \u00e9\x01\n"}
	b, _, err := BuildSigned("official", "2026-12-27T00:00:00Z", []Item{item}, priv)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(`\u003c`)) || bytes.Contains(b, []byte(`\u0026`)) {
		t.Fatalf("HTML escaping leaked into canonical JSON: %s", b)
	}
	if !bytes.Contains(b, []byte(`<A&B> \"quoted\" é\u0001\n`)) {
		t.Fatalf("unexpected escaping: %s", b)
	}
	if _, err := Verify(b, priv.Public().(ed25519.PublicKey)); err != nil {
		t.Fatalf("escaping catalog verify: %v", err)
	}
}

func TestVerifyRejectsMalformed(t *testing.T) {
	for _, raw := range []string{"", "not json", "[]", `{"catalog_version":1}`} {
		if _, err := Verify([]byte(raw), testStoreKey(t).Public().(ed25519.PublicKey)); err == nil {
			t.Fatalf("malformed catalog %q accepted", raw)
		}
	}
}
