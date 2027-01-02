// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/auth"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/canonical"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/catalog"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/config"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/keys"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/market"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/storage"
)

const (
	fixtureApp     = "com.example.fixture"
	fixtureVersion = "1.0.0"
	fixtureSHA     = "87ab7193f6a3d77d1b5c2546c59dd3ad05c02a0aa46bf893151a2c823c48d6b7"
	storeSeedHex   = "2122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f40"
)

var fixturePkgSeed = func() []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i + 1)
	}
	return b
}()

type testEnv struct {
	t        *testing.T
	srv      *Server
	ts       *httptest.Server
	repo     *market.MemoryRepository
	cfg      config.Config
	pkgKey   ed25519.PrivateKey
	storePub ed25519.PublicKey
	rsaKey   *rsa.PrivateKey
	now      time.Time
}

func newTestEnv(t *testing.T, mutate func(*config.Config)) *testEnv {
	t.Helper()
	storeSeed, err := keys.ParseSeed([]byte(storeSeedHex))
	if err != nil {
		t.Fatal(err)
	}
	pkgKey := ed25519.NewKeyFromSeed(append([]byte(nil), fixturePkgSeed...))
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		pub := rsaKey.PublicKey
		eb := big.NewInt(int64(pub.E)).Bytes()
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "kid": "test-kid", "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(eb),
		}}})
	}))
	t.Cleanup(jwks.Close)
	now := time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC)
	cfg := config.Config{
		HTTPAddr:            ":0",
		DataDir:             t.TempDir(),
		PublicBaseURL:       "https://store.example",
		StoreID:             "official",
		StoreName:           "PlayOS Store",
		StoreKey:            storeSeed,
		StorePublicKey:      storeSeed.Public().(ed25519.PublicKey),
		StoreKeyFingerprint: keys.Fingerprint(storeSeed.Public().(ed25519.PublicKey)),
		AllowedPublicKeys:   []ed25519.PublicKey{pkgKey.Public().(ed25519.PublicKey)},
		Issuer:              "https://auth.playos.dev/realms/playos",
		JWKSURL:             jwks.URL,
		Clients:             []string{"playos-web", "playos-publisher"},
		MaxUploadBytes:      2 * 1024 * 1024,
		MaxAPIVersion:       1,
		Architectures:       []string{"x86_64"},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	store, err := storage.NewFS(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := auth.NewVerifier(auth.Config{
		Issuer: cfg.Issuer, JWKSURL: cfg.JWKSURL, Clients: cfg.Clients,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	repo := market.NewMemoryRepository()
	srv, err := NewServer(cfg, repo, store, verifier)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetNow(func() time.Time { return now })
	if err := srv.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &testEnv{t: t, srv: srv, ts: ts, repo: repo, cfg: cfg, pkgKey: pkgKey,
		storePub: cfg.StorePublicKey, rsaKey: rsaKey, now: now}
}

func (e *testEnv) token(sub string, roles ...string) string {
	e.t.Helper()
	hb, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "test-kid"})
	claims := map[string]any{
		"iss":                "https://auth.playos.dev/realms/playos",
		"sub":                sub,
		"azp":                "playos-publisher",
		"exp":                e.now.Add(5 * time.Minute).Unix(),
		"iat":                e.now.Unix(),
		"preferred_username": sub + "-name",
		"realm_access":       map[string]any{"roles": roles},
	}
	cb, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, e.rsaKey, crypto.SHA256, digest[:])
	if err != nil {
		e.t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (e *testEnv) do(method, path, token string, body io.Reader, contentType string) (*http.Response, []byte) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.ts.URL+path, body)
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp, data
}

func decodeBody(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("invalid JSON response: %v: %s", err, data)
	}
	return m
}

func fixtureBytes(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "gpk", "testdata", "fixture.gpk"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func multipartBody(t *testing.T, field string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile(field, "game.gpk")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

func (e *testEnv) upload(token string, data []byte) (*http.Response, []byte) {
	buf, ct := multipartBody(e.t, "file", data)
	return e.do(http.MethodPost, "/api/v1/marketplace/packages", token, buf, ct)
}

func (e *testEnv) uploadFixture(token string) map[string]any {
	resp, data := e.upload(token, fixtureBytes(e.t))
	if resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("upload status=%d body=%s", resp.StatusCode, data)
	}
	return decodeBody(e.t, data)
}

func (e *testEnv) catalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	resp, data := e.do(http.MethodGet, "/api/v1/marketplace/catalog.json", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog status=%d body=%s", resp.StatusCode, data)
	}
	cat, err := catalog.Verify(data, e.storePub)
	if err != nil {
		t.Fatalf("catalog verify: %v\n%s", err, data)
	}
	return cat
}

// buildSyntheticPackage builds a signed .gpk (test helper) for conflict/negative tests.
type synthOpts struct {
	appID, version, arch string
	apiVersion           int
	description          string
	extraFiles           map[string][]byte
	manifestPath         string
	executable           string
	skipManifest         bool
	badSHA               bool
	badMerkle            bool
	unsafePath           string
	signer               ed25519.PrivateKey
}

func buildSynthetic(t *testing.T, o synthOpts) []byte {
	t.Helper()
	if o.appID == "" {
		o.appID = fixtureApp
	}
	if o.version == "" {
		o.version = fixtureVersion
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
		o.signer = ed25519.NewKeyFromSeed(append([]byte(nil), fixturePkgSeed...))
	}
	manifest := map[string]any{
		"id": o.appID, "name": "Synthetic", "version": o.version,
		"executable": o.executable, "api_version": o.apiVersion,
		"architecture": o.arch, "description": o.description,
	}
	manifestBytes, err := canonical.JSON(manifest)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"bin/game": []byte("#!/bin/sh\n")}
	for k, v := range o.extraFiles {
		files[k] = v
	}
	if !o.skipManifest {
		files["manifest.json"] = manifestBytes
	}
	if o.manifestPath != "" {
		files["manifest.json"] = []byte(o.manifestPath)
	}
	if o.unsafePath != "" {
		files[o.unsafePath] = []byte("x")
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	entries := make([]any, 0, len(paths))
	leaves := make([][]byte, 0, len(paths))
	for _, p := range paths {
		d := files[p]
		s := sha256.Sum256(d)
		sha := hex.EncodeToString(s[:])
		if o.badSHA && p == "bin/game" {
			sha = strings.Repeat("0", 64)
		}
		entries = append(entries, map[string]any{"path": p, "size": len(d), "sha256": sha})
		h := sha256.New()
		h.Write([]byte(p))
		h.Write([]byte{0})
		h.Write(d)
		leaves = append(leaves, h.Sum(nil))
	}
	for len(leaves) > 1 {
		next := make([][]byte, 0, (len(leaves)+1)/2)
		for i := 0; i+1 < len(leaves); i += 2 {
			h := sha256.New()
			h.Write(leaves[i])
			h.Write(leaves[i+1])
			next = append(next, h.Sum(nil))
		}
		if len(leaves)%2 == 1 {
			next = append(next, leaves[len(leaves)-1])
		}
		leaves = next
	}
	root := hex.EncodeToString(leaves[0])
	if o.badMerkle {
		root = strings.Repeat("f", 64)
	}
	header := map[string]any{
		"format": "gpk-1", "app_id": o.appID, "type": "game",
		"version": o.version, "api_version": o.apiVersion,
		"architecture": o.arch, "installed_manifest": manifest,
		"files": entries, "merkle_root": root, "sig_alg": "ed25519",
	}
	hb, err := canonical.JSON(header)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("GPK1")
	lb := make([]byte, 4)
	binary.LittleEndian.PutUint32(lb, uint32(len(hb)))
	body = append(body, lb...)
	body = append(body, hb...)
	for _, p := range paths {
		body = append(body, files[p]...)
	}
	sig := ed25519.Sign(o.signer, body)
	out := append(append([]byte(nil), body...), 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(out[len(body):], 64)
	out = append(out, sig...)
	return out
}

func TestPublicEndpointsAndEmptyCatalog(t *testing.T) {
	e := newTestEnv(t, nil)
	resp, data := e.do(http.MethodGet, "/healthz", "", nil, "")
	if resp.StatusCode != 200 || decodeBody(t, data)["ok"] != true {
		t.Fatalf("health: %d %s", resp.StatusCode, data)
	}
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/store", "", nil, "")
	if resp.StatusCode != 200 {
		t.Fatalf("store: %d %s", resp.StatusCode, data)
	}
	store := decodeBody(t, data)
	if store["store_id"] != "official" || store["name"] != "PlayOS Store" ||
		store["public_key"] != keys.PublicKeyBase64(e.storePub) ||
		store["catalog_url"] != "https://store.example/api/v1/marketplace/catalog.json" ||
		store["status"] != "ok" {
		t.Fatalf("store body: %s", data)
	}
	if strings.Contains(string(data), storeSeedHex) {
		t.Fatal("store seed leaked in /store response")
	}
	cat := e.catalog(t)
	if cat.StoreID != "official" || len(cat.Items) != 0 || cat.GeneratedAt != "2026-12-27T01:02:03Z" {
		t.Fatalf("empty catalog: %+v", cat)
	}
	resp, _ = e.do(http.MethodGet, "/api/v1/marketplace/catalog.json", "", nil, "")
	etag := resp.Header.Get("ETag")
	if etag == "" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("catalog headers: %v", resp.Header)
	}
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/api/v1/marketplace/catalog.json", nil)
	req.Header.Set("If-None-Match", etag)
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotModified {
		t.Fatalf("ETag conditional status=%d", resp2.StatusCode)
	}
	if resp, data := e.do(http.MethodGet, "/api/v1/marketplace/apps/com.example.none", "", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("unknown app status=%d %s", resp.StatusCode, data)
	}
	if resp, data := e.do(http.MethodPost, "/healthz", "", nil, ""); resp.StatusCode != 405 {
		t.Fatalf("method not allowed: %d %s", resp.StatusCode, data)
	} else if m := decodeBody(t, data); m["ok"] != false || m["error"].(map[string]any)["code"] != "method_not_allowed" {
		t.Fatalf("405 body: %s", data)
	}
	if resp, data := e.do(http.MethodGet, "/nope", "", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("404: %d %s", resp.StatusCode, data)
	} else if m := decodeBody(t, data); m["ok"] != false || m["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("404 body: %s", data)
	}
}

func TestUploadPublishDownloadLifecycle(t *testing.T) {
	e := newTestEnv(t, nil)
	fixture := fixtureBytes(t)
	pubA := e.token("pub-a", "publisher")
	pubB := e.token("pub-b", "publisher")
	player := e.token("player-1", "player")
	admin := e.token("admin-1", "admin")

	// Unauthorized / forbidden / bad content-type.
	if resp, data := e.upload("", fixture); resp.StatusCode != 401 {
		t.Fatalf("upload no auth: %d %s", resp.StatusCode, data)
	}
	if resp, data := e.upload("garbage.token.value", fixture); resp.StatusCode != 401 {
		t.Fatalf("upload bad token: %d %s", resp.StatusCode, data)
	}
	if resp, data := e.upload(player, fixture); resp.StatusCode != 403 {
		t.Fatalf("upload player: %d %s", resp.StatusCode, data)
	} else if decodeBody(t, data)["error"].(map[string]any)["code"] != "forbidden_publisher" {
		t.Fatalf("player error body: %s", data)
	}
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages", pubA, strings.NewReader("{}"), "application/json"); resp.StatusCode != 400 {
		t.Fatalf("upload wrong CT: %d %s", resp.StatusCode, data)
	}
	buf, ct := multipartBody(t, "other", fixture)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages", pubA, buf, ct); resp.StatusCode != 400 {
		t.Fatalf("upload missing file: %d %s", resp.StatusCode, data)
	}

	// Valid draft upload.
	up := e.uploadFixture(pubA)
	if up["ok"] != true || up["app_id"] != fixtureApp || up["version"] != fixtureVersion ||
		up["sha256"] != fixtureSHA || up["status"] != "draft" || up["duplicate"] != false ||
		up["filename"] != "com.example.fixture-1.0.0.gpk" ||
		up["download_url"] != "https://store.example/packages/com.example.fixture/1.0.0/com.example.fixture-1.0.0.gpk" {
		t.Fatalf("upload response: %+v", up)
	}
	if strings.Contains(string(mustJSON(t, up)), storeSeedHex) || strings.Contains(string(mustJSON(t, up)), pubA) {
		t.Fatal("secret leaked in upload response")
	}
	// Idempotent same upload.
	resp, data := e.upload(pubA, fixture)
	if resp.StatusCode != 200 {
		t.Fatalf("duplicate upload status=%d %s", resp.StatusCode, data)
	}
	if m := decodeBody(t, data); m["duplicate"] != true || m["status"] != "draft" {
		t.Fatalf("duplicate body: %s", data)
	}
	// Conflict with a different package for the same app/version.
	conflict := buildSynthetic(t, synthOpts{description: "different bytes"})
	if resp, data := e.upload(pubA, conflict); resp.StatusCode != 409 {
		t.Fatalf("conflict upload status=%d %s", resp.StatusCode, data)
	} else if decodeBody(t, data)["error"].(map[string]any)["code"] != "package_conflict" {
		t.Fatalf("conflict body: %s", data)
	}
	// Draft not in catalog and not downloadable; owner detail works; public detail 404; other publisher forbidden.
	if cat := e.catalog(t); len(cat.Items) != 0 {
		t.Fatalf("draft leaked into catalog: %+v", cat)
	}
	if resp, _ := e.do(http.MethodGet, "/packages/com.example.fixture/1.0.0/com.example.fixture-1.0.0.gpk", "", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("draft download status=%d", resp.StatusCode)
	}
	if resp, data := e.do(http.MethodGet, "/api/v1/marketplace/packages/com.example.fixture/1.0.0", "", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("draft public detail status=%d %s", resp.StatusCode, data)
	}
	if resp, data := e.do(http.MethodGet, "/api/v1/marketplace/packages/com.example.fixture/1.0.0", pubA, nil, ""); resp.StatusCode != 200 {
		t.Fatalf("draft owner detail status=%d %s", resp.StatusCode, data)
	}
	if resp, data := e.do(http.MethodGet, "/api/v1/marketplace/packages/com.example.fixture/1.0.0", pubB, nil, ""); resp.StatusCode != 403 {
		t.Fatalf("draft other publisher detail status=%d %s", resp.StatusCode, data)
	}

	// Publish restrictions and success.
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/com.example.fixture/1.0.0/publish", pubB, nil, ""); resp.StatusCode != 403 {
		t.Fatalf("publish non-owner status=%d %s", resp.StatusCode, data)
	}
	resp, data = e.do(http.MethodPost, "/api/v1/marketplace/packages/com.example.fixture/1.0.0/publish", pubA, nil, "")
	if resp.StatusCode != 200 {
		t.Fatalf("publish status=%d %s", resp.StatusCode, data)
	}
	pubResp := decodeBody(t, data)
	if pubResp["status"] != "published" || pubResp["generated_at"] != "2026-12-27T01:02:03Z" ||
		pubResp["catalog_url"] != "https://store.example/api/v1/marketplace/catalog.json" {
		t.Fatalf("publish body: %+v", pubResp)
	}
	// Idempotent publish.
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/com.example.fixture/1.0.0/publish", pubA, nil, ""); resp.StatusCode != 200 {
		t.Fatalf("republish status=%d %s", resp.StatusCode, data)
	}

	cat := e.catalog(t)
	if len(cat.Items) != 1 {
		t.Fatalf("catalog items=%d", len(cat.Items))
	}
	it := cat.Items[0]
	if it.AppID != fixtureApp || it.Version != fixtureVersion || it.Type != "game" ||
		it.SHA256 != fixtureSHA || it.Size != 1217 || it.MinAPI != 1 || it.Name != "Fixture" ||
		it.Description != "Fixture game" ||
		it.IconURL != "https://store.example/packages/com.example.fixture/1.0.0/icon.png" ||
		it.URL != "https://store.example/packages/com.example.fixture/1.0.0/com.example.fixture-1.0.0.gpk" {
		t.Fatalf("catalog item: %+v", it)
	}

	// Apps endpoint + public detail.
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/apps/com.example.fixture", "", nil, "")
	if resp.StatusCode != 200 {
		t.Fatalf("app endpoint: %d %s", resp.StatusCode, data)
	}
	var app struct {
		AppID    string           `json:"app_id"`
		Versions []map[string]any `json:"versions"`
	}
	if err := json.Unmarshal(data, &app); err != nil || app.AppID != fixtureApp || len(app.Versions) != 1 ||
		app.Versions[0]["sha256"] != fixtureSHA {
		t.Fatalf("app body: %s", data)
	}
	if resp, data := e.do(http.MethodGet, "/api/v1/marketplace/packages/com.example.fixture/1.0.0", "", nil, ""); resp.StatusCode != 200 {
		t.Fatalf("public detail: %d %s", resp.StatusCode, data)
	} else if m := decodeBody(t, data)["package"].(map[string]any); m["status"] != "published" {
		t.Fatalf("public detail body: %s", data)
	}

	// Download bytes, HEAD, range, icon, bad filename.
	resp, data = e.do(http.MethodGet, "/packages/com.example.fixture/1.0.0/com.example.fixture-1.0.0.gpk", "", nil, "")
	if resp.StatusCode != 200 || !bytes.Equal(data, fixture) {
		t.Fatalf("download status=%d len=%d", resp.StatusCode, len(data))
	}
	if resp.Header.Get("Content-Type") != "application/octet-stream" || resp.Header.Get("ETag") != `"`+fixtureSHA+`"` {
		t.Fatalf("download headers: %v", resp.Header)
	}
	resp, data = e.do(http.MethodHead, "/packages/com.example.fixture/1.0.0/com.example.fixture-1.0.0.gpk", "", nil, "")
	if resp.StatusCode != 200 || len(data) != 0 || resp.ContentLength != int64(len(fixture)) {
		t.Fatalf("HEAD status=%d len=%d content-length=%d", resp.StatusCode, len(data), resp.ContentLength)
	}
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/packages/com.example.fixture/1.0.0/com.example.fixture-1.0.0.gpk", nil)
	req.Header.Set("Range", "bytes=0-9")
	resp3, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusPartialContent || !bytes.Equal(part, fixture[:10]) {
		t.Fatalf("range status=%d len=%d", resp3.StatusCode, len(part))
	}
	resp, data = e.do(http.MethodGet, "/packages/com.example.fixture/1.0.0/icon.png", "", nil, "")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" || len(data) != 16 {
		t.Fatalf("icon status=%d ct=%s len=%d", resp.StatusCode, resp.Header.Get("Content-Type"), len(data))
	}
	if resp, _ := e.do(http.MethodGet, "/packages/com.example.fixture/1.0.0/other.bin", "", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("bad filename status=%d", resp.StatusCode)
	}

	// Lists: publisher own, other empty, admin all, invalid status.
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/packages", pubA, nil, "")
	if resp.StatusCode != 200 || !strings.Contains(string(data), fixtureApp) {
		t.Fatalf("list own: %d %s", resp.StatusCode, data)
	}
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/packages", pubB, nil, "")
	if resp.StatusCode != 200 || strings.Contains(string(data), fixtureApp) {
		t.Fatalf("list other: %d %s", resp.StatusCode, data)
	}
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/packages?status=published", admin, nil, "")
	if resp.StatusCode != 200 || !strings.Contains(string(data), fixtureApp) {
		t.Fatalf("admin list: %d %s", resp.StatusCode, data)
	}
	if resp, data := e.do(http.MethodGet, "/api/v1/marketplace/packages?status=bogus", pubA, nil, ""); resp.StatusCode != 400 {
		t.Fatalf("bad status filter: %d %s", resp.StatusCode, data)
	}

	// Unpublish by admin (allowed) removes from catalog + download; owner can republish.
	resp, data = e.do(http.MethodPost, "/api/v1/marketplace/packages/com.example.fixture/1.0.0/unpublish", admin, nil, "")
	if resp.StatusCode != 200 {
		t.Fatalf("admin unpublish: %d %s", resp.StatusCode, data)
	} else if m := decodeBody(t, data); m["status"] != "unpublished" {
		t.Fatalf("unpublish body: %s", data)
	}
	if cat := e.catalog(t); len(cat.Items) != 0 {
		t.Fatalf("unpublished item in catalog: %+v", cat)
	}
	if resp, _ := e.do(http.MethodGet, "/packages/com.example.fixture/1.0.0/com.example.fixture-1.0.0.gpk", "", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("unpublished download status=%d", resp.StatusCode)
	}
	if resp, data := e.do(http.MethodGet, "/api/v1/marketplace/packages/com.example.fixture/1.0.0", pubA, nil, ""); resp.StatusCode != 200 {
		t.Fatalf("owner unpublished detail: %d %s", resp.StatusCode, data)
	} else if m := decodeBody(t, data)["package"].(map[string]any); m["status"] != "unpublished" {
		t.Fatalf("unpublished detail body: %s", data)
	}
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/com.example.fixture/1.0.0/publish", pubA, nil, ""); resp.StatusCode != 200 {
		t.Fatalf("republish: %d %s", resp.StatusCode, data)
	}
	if cat := e.catalog(t); len(cat.Items) != 1 {
		t.Fatalf("republished catalog items=%d", len(cat.Items))
	}
	// Unknown package publish -> 404.
	if resp, _ := e.do(http.MethodPost, "/api/v1/marketplace/packages/does.not/exist/publish", pubA, nil, ""); resp.StatusCode != 404 {
		t.Fatalf("publish unknown status=%d", resp.StatusCode)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestUploadValidationNegative(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	fixture := fixtureBytes(t)

	cases := []struct {
		name string
		data []byte
		code string
	}{
		{"tampered fixture", func() []byte {
			b := append([]byte(nil), fixture...)
			b[len(b)-69] ^= 1
			return b
		}(), "invalid_signature"},
		{"unsupported format", []byte("hello not a gpk"), "unsupported_format"},
		{"wrong signer", buildSynthetic(t, synthOpts{description: "x", signer: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))}), "invalid_signature"},
		{"arch mismatch", buildSynthetic(t, synthOpts{description: "x", arch: "aarch64"}), "arch_mismatch"},
		{"api too new", buildSynthetic(t, synthOpts{description: "x", apiVersion: 2}), "api_too_new"},
		{"unsafe path", buildSynthetic(t, synthOpts{description: "x", unsafePath: "../evil"}), "unsafe_path"},
		{"bad sha", buildSynthetic(t, synthOpts{description: "x", badSHA: true}), "hash_mismatch"},
		{"bad merkle", buildSynthetic(t, synthOpts{description: "x", badMerkle: true}), "bad_merkle"},
		{"missing manifest", buildSynthetic(t, synthOpts{description: "x", skipManifest: true}), "manifest_missing"},
		{"noncanonical manifest", buildSynthetic(t, synthOpts{description: "x", manifestPath: "{\n \"id\": \"com.example.fixture\"\n}"}), "manifest_mismatch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, data := e.upload(pub, tc.data)
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("status=%d body=%s", resp.StatusCode, data)
			}
			body := decodeBody(t, data)
			if body["ok"] != false || body["error"].(map[string]any)["code"] != tc.code {
				t.Fatalf("body=%s want code=%s", data, tc.code)
			}
		})
	}
	// No draft rows were created by rejected uploads.
	pkgs, err := e.repo.List(context.Background(), "", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 0 {
		t.Fatalf("rejected uploads left %d rows", len(pkgs))
	}
	// Staging temp files were cleaned up.
	entries, err := os.ReadDir(filepath.Join(e.cfg.DataDir, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging temp files left: %d", len(entries))
	}

	// Oversized upload -> 413.
	small := newTestEnv(t, func(c *config.Config) { c.MaxUploadBytes = 200 })
	pub2 := small.token("pub-a", "publisher")
	resp, data := small.upload(pub2, fixture)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize status=%d body=%s", resp.StatusCode, data)
	}
	if decodeBody(t, data)["error"].(map[string]any)["code"] != "payload_too_large" {
		t.Fatalf("oversize body=%s", data)
	}
}

func TestCatalogOrderingAndAdminUpload(t *testing.T) {
	e := newTestEnv(t, nil)
	pubA := e.token("pub-a", "publisher")
	admin := e.token("admin-1", "admin")
	// Two apps published via admin + publisher; versions for same app.
	items := []struct{ app, version string }{
		{"com.example.zeta", "1.0.0"},
		{"com.example.alpha", "1.1.0"},
		{"com.example.alpha", "1.0.0"},
	}
	for i, it := range items {
		data := buildSynthetic(t, synthOpts{appID: it.app, version: it.version, description: "item"})
		token := pubA
		if i == 0 {
			token = admin
		}
		resp, body := e.upload(token, data)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("upload %s %s: %d %s", it.app, it.version, resp.StatusCode, body)
		}
		if resp, body := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+it.app+"/"+it.version+"/publish", token, nil, ""); resp.StatusCode != 200 {
			t.Fatalf("publish %s %s: %d %s", it.app, it.version, resp.StatusCode, body)
		}
	}
	cat := e.catalog(t)
	if len(cat.Items) != 3 {
		t.Fatalf("items=%d", len(cat.Items))
	}
	want := [][2]string{
		{"com.example.alpha", "1.0.0"},
		{"com.example.alpha", "1.1.0"},
		{"com.example.zeta", "1.0.0"},
	}
	for i, w := range want {
		if cat.Items[i].AppID != w[0] || cat.Items[i].Version != w[1] {
			t.Fatalf("item %d = %s %s, want %v", i, cat.Items[i].AppID, cat.Items[i].Version, w)
		}
	}
	// Admin sees all packages in list.
	_, data := e.do(http.MethodGet, "/api/v1/marketplace/packages", admin, nil, "")
	var out struct {
		Packages []map[string]any `json:"packages"`
	}
	if err := json.Unmarshal(data, &out); err != nil || len(out.Packages) != 3 {
		t.Fatalf("admin list: %s", data)
	}
}

func TestPublishOwnershipAndAuthMatrix(t *testing.T) {
	e := newTestEnv(t, nil)
	pubA := e.token("pub-a", "publisher")
	pubB := e.token("pub-b", "publisher")
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/marketplace/packages"},
		{http.MethodPost, "/api/v1/marketplace/packages/com.example.x/1.0.0/publish"},
		{http.MethodPost, "/api/v1/marketplace/packages/com.example.x/1.0.0/unpublish"},
	} {
		resp, data := e.do(tc.method, tc.path, "", nil, "")
		if resp.StatusCode != 401 || decodeBody(t, data)["error"].(map[string]any)["code"] != "unauthorized" {
			t.Fatalf("%s %s no auth: %d %s", tc.method, tc.path, resp.StatusCode, data)
		}
	}
	// Upload by A, then B cannot publish; A can.
	e.uploadFixture(pubA)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/com.example.fixture/1.0.0/publish", pubB, nil, ""); resp.StatusCode != 403 {
		t.Fatalf("B publish: %d %s", resp.StatusCode, data)
	}
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/com.example.fixture/1.0.0/publish", pubA, nil, ""); resp.StatusCode != 200 {
		t.Fatalf("A publish: %d %s", resp.StatusCode, data)
	}
}
