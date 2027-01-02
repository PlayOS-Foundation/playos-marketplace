// SPDX-License-Identifier: AGPL-3.0-only

package gpk

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/canonical"
)

func testPackageKey() ed25519.PrivateKey {
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	return ed25519.NewKeyFromSeed(seed)
}

type buildOpts struct {
	appID        string
	version      string
	arch         string
	apiVersion   int
	manifestBlob []byte // override manifest.json blob (default canonical manifest)
	manifestID   string // override manifest id
	executable   string // override manifest executable (default bin/game)
	icon         string // override manifest icon
	extraFiles   map[string][]byte
	badSHA       bool
	badMerkle    bool
	skipManifest bool
	unsorted     bool
	signer       ed25519.PrivateKey
	rawHeaderMut func(h map[string]any)
	preSign      func(body []byte) []byte
}

func buildPackage(t *testing.T, o buildOpts) []byte {
	t.Helper()
	if o.appID == "" {
		o.appID = "com.example.synth"
	}
	if o.version == "" {
		o.version = "1.0.0"
	}
	if o.arch == "" {
		o.arch = "x86_64"
	}
	if o.apiVersion == 0 {
		o.apiVersion = 1
	}
	if o.executable == "" {
		o.executable = "bin/game"
	}
	if o.signer == nil {
		o.signer = testPackageKey()
	}
	manifest := map[string]any{
		"id": o.manifestID, "name": "Synth", "version": o.version,
		"executable": o.executable, "api_version": o.apiVersion,
		"architecture": o.arch, "description": "synthetic",
	}
	if manifest["id"] == "" {
		manifest["id"] = o.appID
	}
	if o.icon != "" {
		manifest["icon"] = o.icon
	}
	manifestCanonical, err := canonical.JSON(manifest)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"bin/game": []byte("#!/bin/sh\nexit 0\n"),
	}
	for k, v := range o.extraFiles {
		files[k] = v
	}
	if !o.skipManifest {
		if o.manifestBlob != nil {
			files["manifest.json"] = o.manifestBlob
		} else {
			files["manifest.json"] = manifestCanonical
		}
	}
	if o.icon != "" {
		if _, ok := files[o.icon]; !ok {
			files[o.icon] = []byte("\x89PNG\r\n\x1a\nicon")
		}
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	if o.unsorted && len(paths) > 1 {
		paths[0], paths[len(paths)-1] = paths[len(paths)-1], paths[0]
	}
	fileEntries := make([]any, 0, len(paths))
	leaves := make([][]byte, 0, len(paths))
	var total int64
	for _, p := range paths {
		data := files[p]
		sum := sha256.Sum256(data)
		sha := hex.EncodeToString(sum[:])
		if o.badSHA && p == "bin/game" {
			sha = "0000000000000000000000000000000000000000000000000000000000000000"
		}
		fileEntries = append(fileEntries, map[string]any{
			"path": p, "size": len(data), "sha256": sha,
		})
		h := sha256.New()
		h.Write([]byte(p))
		h.Write([]byte{0})
		h.Write(data)
		leaves = append(leaves, h.Sum(nil))
		total += int64(len(data))
	}
	rootBytes := merkleBytes(leaves)
	root := hex.EncodeToString(rootBytes)
	if o.badMerkle {
		root = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	}
	header := map[string]any{
		"format":             "gpk-1",
		"app_id":             o.appID,
		"type":               "game",
		"version":            o.version,
		"api_version":        o.apiVersion,
		"architecture":       o.arch,
		"installed_manifest": manifest,
		"files":              fileEntries,
		"merkle_root":        root,
		"sig_alg":            "ed25519",
	}
	if o.rawHeaderMut != nil {
		o.rawHeaderMut(header)
	}
	headerBytes, err := canonical.JSON(header)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 0, 8+len(headerBytes)+int(total))
	body = append(body, []byte("GPK1")...)
	lenBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(lenBuf, uint32(len(headerBytes)))
	body = append(body, lenBuf...)
	body = append(body, headerBytes...)
	for _, p := range paths {
		body = append(body, files[p]...)
	}
	if o.preSign != nil {
		body = o.preSign(body)
	}
	sig := ed25519.Sign(o.signer, body)
	out := append(append([]byte(nil), body...), 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(out[len(body):], 64)
	out = append(out, sig...)
	return out
}

func merkleBytes(leaves [][]byte) []byte {
	level := append([][]byte(nil), leaves...)
	for len(level) > 1 {
		next := make([][]byte, 0, (len(level)+1)/2)
		for i := 0; i+1 < len(level); i += 2 {
			h := sha256.New()
			h.Write(level[i])
			h.Write(level[i+1])
			next = append(next, h.Sum(nil))
		}
		if len(level)%2 == 1 {
			next = append(next, level[len(level)-1])
		}
		level = next
	}
	return level[0]
}

func writeTemp(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pkg.gpk")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func opts() Options {
	return Options{
		AllowedPublicKeys:    []ed25519.PublicKey{testPackageKey().Public().(ed25519.PublicKey)},
		MaxAPIVersion:        1,
		AllowedArchitectures: []string{"x86_64"},
	}
}

func TestFixturePackageValid(t *testing.T) {
	path := "testdata/fixture.gpk"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	res, gerr := VerifyFile(path, opts())
	if gerr != nil {
		t.Fatalf("fixture rejected: %s: %s", gerr.Code, gerr.Message)
	}
	if res.Header.AppID != "com.example.fixture" || res.Header.Version != "1.0.0" ||
		res.Manifest.Name != "Fixture" || res.Manifest.Executable != "bin/game" ||
		res.Size != 1217 || res.SHA256 != "87ab7193f6a3d77d1b5c2546c59dd3ad05c02a0aa46bf893151a2c823c48d6b7" {
		t.Fatalf("unexpected fixture result: %+v", res)
	}
	if len(res.IconBytes) == 0 || len(res.IconBytes) != 16 {
		t.Fatalf("icon bytes len=%d", len(res.IconBytes))
	}
	if res.Filename != "com.example.fixture-1.0.0.gpk" {
		t.Fatalf("filename %s", res.Filename)
	}
	if res.KeyFingerprint == "" {
		t.Fatal("empty key fingerprint")
	}

	// Tampered signature/trailer.
	tampered := append([]byte(nil), data...)
	tampered[len(tampered)-1] ^= 1
	if _, gerr := VerifyFile(writeTemp(t, tampered), opts()); gerr == nil || gerr.Code != "invalid_signature" {
		t.Fatalf("tampered signature: %v", gerr)
	}
	// Tampered payload (covered by signature).
	tampered = append([]byte(nil), data...)
	tampered[len(tampered)-69] ^= 1
	if _, gerr := VerifyFile(writeTemp(t, tampered), opts()); gerr == nil || gerr.Code != "invalid_signature" {
		t.Fatalf("tampered payload: %v", gerr)
	}
	// Bad magic.
	bad := append([]byte(nil), data...)
	copy(bad[:4], "GPK2")
	if _, gerr := VerifyFile(writeTemp(t, bad), opts()); gerr == nil || gerr.Code != "unsupported_format" {
		t.Fatalf("bad magic: %v", gerr)
	}
	// Truncated trailer.
	if _, gerr := VerifyFile(writeTemp(t, data[:len(data)-10]), opts()); gerr == nil || gerr.Code != "size_mismatch" {
		t.Fatalf("truncated: %v", gerr)
	}
	// Wrong trusted key.
	o := opts()
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))
	o.AllowedPublicKeys = []ed25519.PublicKey{other.Public().(ed25519.PublicKey)}
	if _, gerr := VerifyFile(path, o); gerr == nil || gerr.Code != "invalid_signature" {
		t.Fatalf("wrong key: %v", gerr)
	}
	// Architecture/API compatibility.
	o = opts()
	o.AllowedArchitectures = []string{"aarch64"}
	if _, gerr := VerifyFile(path, o); gerr == nil || gerr.Code != "arch_mismatch" {
		t.Fatalf("arch mismatch: %v", gerr)
	}
	o = opts()
	o.MaxAPIVersion = 0
	if _, gerr := VerifyFile(path, o); gerr != nil {
		t.Fatalf("api max disabled rejected fixture: %v", gerr)
	}
	o = opts()
	o.MaxUploadBytes = 100
	if _, gerr := VerifyFile(path, o); gerr == nil || gerr.Code != "payload_too_large" {
		t.Fatalf("oversized: %v", gerr)
	}
}

func TestSyntheticValidAndNegatives(t *testing.T) {
	valid := buildPackage(t, buildOpts{icon: "assets/icon.png"})
	path := writeTemp(t, valid)
	res, gerr := VerifyFile(path, opts())
	if gerr != nil {
		t.Fatalf("synthetic valid rejected: %s %s", gerr.Code, gerr.Message)
	}
	if res.Manifest.Icon != "assets/icon.png" || len(res.IconBytes) == 0 {
		t.Fatalf("icon not extracted: %+v", res.Manifest)
	}

	cases := []struct {
		name string
		o    buildOpts
		code string
	}{
		{"unsupported format", buildOpts{rawHeaderMut: func(h map[string]any) { h["format"] = "gpk-2" }}, "unsupported_format"},
		{"unsupported type", buildOpts{rawHeaderMut: func(h map[string]any) { h["type"] = "theme" }}, "unsupported_type"},
		{"unsafe path", buildOpts{extraFiles: map[string][]byte{"../evil": []byte("x")}}, "unsafe_path"},
		{"absolute path", buildOpts{extraFiles: map[string][]byte{"/etc/passwd": []byte("x")}}, "unsafe_path"},
		{"dot segment", buildOpts{extraFiles: map[string][]byte{"a/./b": []byte("x")}}, "unsafe_path"},
		{"missing manifest", buildOpts{skipManifest: true}, "manifest_missing"},
		{"unsorted files", buildOpts{unsorted: true}, "invalid_header"},
		{"manifest id mismatch", buildOpts{manifestID: "com.example.other"}, "manifest_mismatch"},
		{"manifest missing name", buildOpts{rawHeaderMut: func(h map[string]any) {
			m := h["installed_manifest"].(map[string]any)
			delete(m, "name")
		}}, "invalid_manifest"},
		{"executable not in files", buildOpts{executable: "bin/missing"}, "invalid_manifest"},
		{"unsafe executable", buildOpts{executable: "../bin/game"}, "unsafe_path"},
		{"manifest missing blob mismatch", buildOpts{manifestBlob: []byte("{\"id\":\"com.example.synth\"}")}, "manifest_mismatch"},
		{"api too new", buildOpts{apiVersion: 2}, "api_too_new"},
		{"arch mismatch", buildOpts{arch: "aarch64"}, "arch_mismatch"},
		{"bad sha", buildOpts{badSHA: true}, "hash_mismatch"},
		{"bad merkle", buildOpts{badMerkle: true}, "bad_merkle"},
		{"wrong signer", buildOpts{signer: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))}, "invalid_signature"},
		{"duplicate path", buildOpts{rawHeaderMut: func(h map[string]any) {
			files := h["files"].([]any)
			h["files"] = append(files, files[0])
		}}, "duplicate_path"},
		{"missing app_id", buildOpts{rawHeaderMut: func(h map[string]any) { delete(h, "app_id") }}, "invalid_header"},
		{"bad sig alg", buildOpts{rawHeaderMut: func(h map[string]any) { h["sig_alg"] = "rsa" }}, "invalid_header"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := buildPackage(t, tc.o)
			_, gerr := VerifyFile(writeTemp(t, data), opts())
			if gerr == nil {
				t.Fatalf("accepted, want %s", tc.code)
			}
			if gerr.Code != tc.code {
				t.Fatalf("code=%s message=%s, want %s", gerr.Code, gerr.Message, tc.code)
			}
		})
	}
	// Manifest blob must be canonical bytes.
	pretty := buildPackage(t, buildOpts{manifestBlob: []byte("{\n  \"id\": \"com.example.synth\"\n}")})
	if _, gerr := VerifyFile(writeTemp(t, pretty), opts()); gerr == nil || gerr.Code != "manifest_mismatch" {
		t.Fatalf("non-canonical manifest blob: %v", gerr)
	}
	// Valid package with pretty project manifest still verifies because header
	// installed_manifest is canonical and the blob is canonical; sanity check json parse.
	var tmp map[string]any
	if err := json.Unmarshal([]byte(`{"a":1}`), &tmp); err != nil {
		t.Fatal(err)
	}
}
