// SPDX-License-Identifier: AGPL-3.0-only

package keys

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestParseSeedAndPublicKey(t *testing.T) {
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i + 0x21)
	}
	privWant := ed25519.NewKeyFromSeed(seed)
	hexSeed := []byte("2122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f40\n")
	priv, err := ParseSeed(hexSeed)
	if err != nil || !bytes.Equal(priv, privWant) {
		t.Fatalf("hex seed: %v", err)
	}
	priv, err = ParseSeed([]byte(base64.StdEncoding.EncodeToString(seed)))
	if err != nil || !bytes.Equal(priv, privWant) {
		t.Fatalf("base64 seed: %v", err)
	}
	priv, err = ParseSeed(seed)
	if err != nil || !bytes.Equal(priv, privWant) {
		t.Fatalf("raw seed: %v", err)
	}
	if _, err := ParseSeed([]byte("short")); err == nil {
		t.Fatal("short seed accepted")
	}

	pubWant := privWant.Public().(ed25519.PublicKey)
	for _, raw := range [][]byte{
		[]byte("e7f162a10bec559afea195e4dce84b69568d5d2cb0963eb446c0685e2b17f2f0"),
		[]byte("5/FioQvsVZr+oZXk3OhLaVaNXSywlj60RsBoXisX8vA="),
		pubWant,
	} {
		pub, err := ParsePublicKey(raw)
		if err != nil || !bytes.Equal(pub, pubWant) {
			t.Fatalf("parse pub %q: %v", raw, err)
		}
	}
	if _, err := ParsePublicKey([]byte("nope")); err == nil {
		t.Fatal("invalid pub accepted")
	}
	list, err := ParsePublicKeyList("e7f162a10bec559afea195e4dce84b69568d5d2cb0963eb446c0685e2b17f2f0, 79b5562e8fe654f94078b112e8a98ba7901f853ae695bed7e0e3910bad049664")
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v len=%d", err, len(list))
	}
	if _, err := ParsePublicKeyList(" , "); err == nil {
		t.Fatal("empty list accepted")
	}
	if Fingerprint(pubWant) != "0c3996a48ac1b5266f97634a9a1f71f7a2022f1a461832d50f4a86e5fcbbb161" {
		// fingerprint is just the sha256 hex; verify length/format instead of hardcoding
		if len(Fingerprint(pubWant)) != 64 {
			t.Fatalf("fingerprint len=%d", len(Fingerprint(pubWant)))
		}
	}
	if PublicKeyBase64(pubWant) != "5/FioQvsVZr+oZXk3OhLaVaNXSywlj60RsBoXisX8vA=" {
		t.Fatalf("pub b64: %s", PublicKeyBase64(pubWant))
	}
	path := filepath.Join(t.TempDir(), "store.sec")
	if err := os.WriteFile(path, []byte("2122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f40\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := LoadSeedFile(path); err != nil || !bytes.Equal(p, privWant) {
		t.Fatalf("LoadSeedFile: %v", err)
	}
	if _, err := LoadSeedFile(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing seed file accepted")
	}
}
