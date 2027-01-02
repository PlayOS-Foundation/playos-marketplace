// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/delta"
)

func TestDeltaUploadIndexDownload(t *testing.T) {
	e := newTestEnv(t, nil)
	pubA := e.token("pub-a", "publisher")
	player := e.token("player", "player")
	e.uploadFixture(pubA)
	if resp, body := e.do(http.MethodPost, "/api/v1/marketplace/packages/com.example.fixture/1.0.0/publish", pubA, strings.NewReader(""), "application/json"); resp.StatusCode != 200 {
		t.Fatalf("publish base: %d %s", resp.StatusCode, body)
	}
	target, err := os.ReadFile(filepath.Join("..", "delta", "testdata", "fixture-1.0.1.gpk"))
	if err != nil {
		t.Fatal(err)
	}
	if resp, body := e.upload(pubA, target); resp.StatusCode != 201 {
		t.Fatalf("upload target: %d %s", resp.StatusCode, body)
	}
	if resp, body := e.do(http.MethodPost, "/api/v1/marketplace/packages/com.example.fixture/1.0.1/publish", pubA, strings.NewReader(""), "application/json"); resp.StatusCode != 200 {
		t.Fatalf("publish target: %d %s", resp.StatusCode, body)
	}
	deltaData, err := os.ReadFile(filepath.Join("..", "delta", "testdata", "fixture-1.0.0-to-1.0.1.gpd"))
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/marketplace/packages/com.example.fixture/1.0.1/deltas"
	if resp, body := e.do(http.MethodPost, path, "", strings.NewReader(""), "application/json"); resp.StatusCode != 401 {
		t.Fatalf("no auth: %d %s", resp.StatusCode, body)
	}
	if resp, body := e.do(http.MethodPost, path, player, strings.NewReader(""), "application/json"); resp.StatusCode != 403 {
		t.Fatalf("player upload: %d %s", resp.StatusCode, body)
	}
	uploadDelta := func(token, route string, data []byte) (*http.Response, []byte) {
		buf, ct := multipartBody(t, "file", data)
		return e.do(http.MethodPost, route, token, buf, ct)
	}
	resp, body := uploadDelta(pubA, path, deltaData)
	if resp.StatusCode != 201 {
		t.Fatalf("delta upload: %d %s", resp.StatusCode, body)
	}
	up := decodeBody(t, body)
	if up["ok"] != true || up["app_id"] != "com.example.fixture" ||
		up["from_version"] != "1.0.0" || up["to_version"] != "1.0.1" ||
		up["format"] != "gpd-1" || up["duplicate"] != false {
		t.Fatalf("unexpected upload response: %+v", up)
	}
	// Duplicate same delta is idempotent.
	resp, body = uploadDelta(pubA, path, deltaData)
	if resp.StatusCode != 200 {
		t.Fatalf("duplicate delta: %d %s", resp.StatusCode, body)
	}
	if decodeBody(t, body)["duplicate"] != true {
		t.Fatalf("duplicate flag missing: %s", body)
	}
	// Tampered delta removes signature validity.
	bad := append([]byte(nil), deltaData...)
	bad[len(bad)-1] ^= 1
	resp, body = uploadDelta(pubA, path, bad)
	if resp.StatusCode != 422 || decodeBody(t, body)["error"].(map[string]any)["code"] != "invalid_signature" {
		t.Fatalf("bad delta upload: %d %s", resp.StatusCode, body)
	}
	// Wrong route target is rejected.
	resp, body = uploadDelta(pubA, "/api/v1/marketplace/packages/com.example.fixture/1.0.0/deltas", deltaData)
	if resp.StatusCode != 422 || decodeBody(t, body)["error"].(map[string]any)["code"] != "delta_target_mismatch" {
		t.Fatalf("target mismatch: %d %s", resp.StatusCode, body)
	}
	// Signed deltas.json index.
	resp, body = e.do(http.MethodGet, "/api/v1/marketplace/deltas.json", "", nil, "")
	if resp.StatusCode != 200 {
		t.Fatalf("deltas.json: %d %s", resp.StatusCode, body)
	}
	idx, derr := delta.VerifyIndex(body, e.storePub)
	if derr != nil {
		t.Fatalf("deltas index verify: %+v\n%s", derr, body)
	}
	if idx.DeltasVersion != 1 || idx.StoreID != "official" || len(idx.Items) != 1 {
		t.Fatalf("unexpected index: %+v", idx)
	}
	it := idx.Items[0]
	if it.AppID != "com.example.fixture" || it.FromVersion != "1.0.0" || it.ToVersion != "1.0.1" ||
		it.FromSHA256 != fixtureSHA || it.URL == "" {
		t.Fatalf("unexpected item: %+v", it)
	}
	// Delta download and ETag/range.
	parts := strings.SplitN(strings.TrimPrefix(it.URL, "https://store.example/"), "/", 5)
	resp, body = e.do(http.MethodGet, "/"+strings.Join(parts, "/"), "", nil, "")
	if resp.StatusCode != 200 || len(body) != len(deltaData) {
		t.Fatalf("download delta: %d len=%d", resp.StatusCode, len(body))
	}
	if resp.Header.Get("ETag") == "" {
		t.Fatal("missing delta ETag")
	}
	// Unpublish target removes delta from the index.
	if resp, body := e.do(http.MethodPost, "/api/v1/marketplace/packages/com.example.fixture/1.0.1/unpublish", pubA, strings.NewReader(""), "application/json"); resp.StatusCode != 200 {
		t.Fatalf("unpublish: %d %s", resp.StatusCode, body)
	}
	resp, body = e.do(http.MethodGet, "/api/v1/marketplace/deltas.json", "", nil, "")
	if resp.StatusCode != 200 {
		t.Fatalf("deltas.json after unpublish: %d %s", resp.StatusCode, body)
	}
	idx, derr = delta.VerifyIndex(body, e.storePub)
	if derr != nil || len(idx.Items) != 0 {
		t.Fatalf("expected empty delta index after unpublish: %+v / %+v", idx, derr)
	}
}
