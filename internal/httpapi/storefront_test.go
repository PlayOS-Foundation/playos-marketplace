// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/config"
)

func doReq(t *testing.T, method, url, token string, headers map[string]string, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Body = io.NopCloser(strings.NewReader(body))
		req.ContentLength = int64(len(body))
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func TestStorePresentationFields(t *testing.T) {
	// Unconfigured store keeps the S133 response shape (no presentation keys).
	e := newTestEnv(t, nil)
	_, data := e.do(http.MethodGet, "/api/v1/marketplace/store", "", nil, "")
	doc := decodeBody(t, data)
	for _, key := range []string{"description", "homepage", "accent", "logo_url"} {
		if _, ok := doc[key]; ok {
			t.Fatalf("unconfigured store must not include %q: %v", key, doc)
		}
	}

	e2 := newTestEnv(t, func(cfg *config.Config) {
		cfg.StoreDescription = "Community games for handhelds"
		cfg.StoreHomepage = "https://store.playos.dev/"
		cfg.StoreAccent = "#22ccff"
		cfg.StoreLogoURL = "/assets/logo.svg"
	})
	_, data = e2.do(http.MethodGet, "/api/v1/marketplace/store", "", nil, "")
	doc = decodeBody(t, data)
	if doc["description"] != "Community games for handhelds" || doc["homepage"] != "https://store.playos.dev/" ||
		doc["accent"] != "#22ccff" || doc["logo_url"] != "/assets/logo.svg" {
		t.Fatalf("configured store presentation fields: %v", doc)
	}
	if doc["store_id"] != "official" || doc["name"] != "PlayOS Store" || doc["status"] != "ok" {
		t.Fatalf("store contract fields changed: %v", doc)
	}
}

func TestFeaturedAdminAPIAndPublicJSON(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	other := e.token("pub-b", "publisher")
	admin := e.token("admin-1", "admin")
	e.uploadFixture(pub)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/publish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}

	// Public featured.json is empty before any curation.
	resp, data := e.do(http.MethodGet, "/api/v1/marketplace/featured.json", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("featured.json status=%d body=%s", resp.StatusCode, data)
	}
	fdoc := decodeBody(t, data)
	if fdoc["ok"] != true || len(fdoc["items"].([]any)) != 0 {
		t.Fatalf("empty featured.json: %s", data)
	}

	// Auth/role guards on the admin endpoint.
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/admin/featured", "", nil, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous admin featured status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/admin/featured", pub, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("publisher admin featured status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, "/api/v1/marketplace/admin/featured", pub, strings.NewReader(`{"items":[]}`), "application/json"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("publisher put featured status=%d", resp.StatusCode)
	}

	// Validation failures.
	badBodies := []string{
		`{"items":[{"app_id":"com.example.missing","blurb":""}]}`,
		`{"items":[{"app_id":"../bad","blurb":""}]}`,
		`{"items":[{"app_id":"` + fixtureApp + `","blurb":""},{"app_id":"` + fixtureApp + `","blurb":""}]}`,
		`{"items":[{"app_id":"` + fixtureApp + `","blurb":"` + strings.Repeat("x", 201) + `"}]}`,
		`{"items":[` + strings.Repeat(`{"app_id":"a","blurb":""},`, 21) + `{"app_id":"b","blurb":""}]}`,
		`{"unexpected":true}`,
		`not-json`,
	}
	for i, body := range badBodies {
		resp, _ := e.do(http.MethodPut, "/api/v1/marketplace/admin/featured", admin, strings.NewReader(body), "application/json")
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("bad featured body %d: status=%d want 400", i, resp.StatusCode)
		}
	}

	// Admin replaces the list: ordered + blurb.
	putBody := `{"items":[{"app_id":"` + fixtureApp + `","blurb":"Editor's pick"}]}`
	resp, data = e.do(http.MethodPut, "/api/v1/marketplace/admin/featured", admin, strings.NewReader(putBody), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put featured status=%d body=%s", resp.StatusCode, data)
	}
	items := decodeBody(t, data)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("put featured items=%v", items)
	}
	first := items[0].(map[string]any)
	if first["app_id"] != fixtureApp || first["position"] != float64(0) || first["blurb"] != "Editor's pick" {
		t.Fatalf("put featured first=%v", first)
	}

	// Admin GET returns the saved list.
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/admin/featured", admin, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get featured status=%d body=%s", resp.StatusCode, data)
	}
	if got := decodeBody(t, data)["items"].([]any); len(got) != 1 {
		t.Fatalf("get featured items=%v", got)
	}

	// Audit: one featured_update row for the change; a no-op PUT adds none.
	countFeaturedAudit := func() int {
		t.Helper()
		resp, data := e.do(http.MethodGet, "/api/v1/marketplace/admin/audit?kind=featured_update", admin, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("audit status=%d body=%s", resp.StatusCode, data)
		}
		events := decodeBody(t, data)["events"].([]any)
		for _, raw := range events {
			ev := raw.(map[string]any)
			if ev["actor_sub"] != "admin-1" || ev["detail"] != fixtureApp {
				t.Fatalf("featured audit event=%v", ev)
			}
		}
		return len(events)
	}
	if n := countFeaturedAudit(); n != 1 {
		t.Fatalf("featured audit rows=%d want 1", n)
	}
	resp, _ = e.do(http.MethodPut, "/api/v1/marketplace/admin/featured", admin, strings.NewReader(putBody), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("no-op put featured status=%d", resp.StatusCode)
	}
	if n := countFeaturedAudit(); n != 1 {
		t.Fatalf("no-op featured audit rows=%d want 1", n)
	}
	// Publisher cannot filter the audit log at all.
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/admin/audit?kind=featured_update", pub, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("publisher audit status=%d", resp.StatusCode)
	}

	// Public featured.json lists the published app in order with ETag/304/HEAD.
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/featured.json", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("featured.json status=%d body=%s", resp.StatusCode, data)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("featured.json headers: etag=%q cc=%q", etag, resp.Header.Get("Cache-Control"))
	}
	fdoc = decodeBody(t, data)
	fitems := fdoc["items"].([]any)
	if len(fitems) != 1 || fitems[0].(map[string]any)["app_id"] != fixtureApp || fitems[0].(map[string]any)["blurb"] != "Editor's pick" {
		t.Fatalf("featured.json items=%v", fitems)
	}
	resp, data = doReq(t, http.MethodGet, e.ts.URL+"/api/v1/marketplace/featured.json", "", map[string]string{"If-None-Match": etag}, "")
	if resp.StatusCode != http.StatusNotModified || len(data) != 0 {
		t.Fatalf("featured.json 304: status=%d len=%d", resp.StatusCode, len(data))
	}
	resp, data = e.do(http.MethodHead, "/api/v1/marketplace/featured.json", "", nil, "")
	if resp.StatusCode != http.StatusOK || len(data) != 0 || resp.Header.Get("ETag") == "" {
		t.Fatalf("featured.json HEAD: status=%d len=%d", resp.StatusCode, len(data))
	}

	// Unpublishing drops the app from featured.json (read-time filter).
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/unpublish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("unpublish status=%d body=%s", resp.StatusCode, data)
	}
	_, data = e.do(http.MethodGet, "/api/v1/marketplace/featured.json", "", nil, "")
	if got := decodeBody(t, data)["items"].([]any); len(got) != 0 {
		t.Fatalf("unpublished app still featured: %v", got)
	}
	// Admin list still stores the entry; the filter is on read.
	_, data = e.do(http.MethodGet, "/api/v1/marketplace/admin/featured", admin, nil, "")
	if got := decodeBody(t, data)["items"].([]any); len(got) != 1 {
		t.Fatalf("admin featured list lost entry: %v", got)
	}
	// Editing a still-published app for another publisher is rejected (not owner),
	// and the other publisher cannot write admin featured.
	if resp, _ := e.do(http.MethodPut, "/api/v1/marketplace/admin/featured", other, strings.NewReader(putBody), "application/json"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("other publisher put featured status=%d", resp.StatusCode)
	}
}

func waitDownloads(t *testing.T, e *testEnv, token, want string) {
	t.Helper()
	path := "/api/v1/marketplace/packages/" + fixtureApp + "/" + fixtureVersion + "/stats"
	deadline := time.Now().Add(2 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		_, data := e.do(http.MethodGet, path, token, nil, "")
		last = string(data)
		if strings.Contains(last, `"downloads":`+want) {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("downloads never reached %s; last=%s", want, last)
}

func TestDownloadCountersAndStats(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	other := e.token("pub-b", "publisher")
	admin := e.token("admin-1", "admin")
	e.uploadFixture(pub)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/prod/publish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}
	gpkPath := "/packages/" + fixtureApp + "/" + fixtureVersion + "/" + fixtureApp + "-" + fixtureVersion + ".gpk"
	statsPath := "/api/v1/marketplace/packages/" + fixtureApp + "/" + fixtureVersion + "/stats"

	// Stats auth: anonymous 401, other publisher 403, unknown package 404.
	if resp, _ := e.do(http.MethodGet, statsPath, "", nil, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous stats status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, statsPath, other, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("other publisher stats status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/packages/"+fixtureApp+"/9.9.9/stats", pub, nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown package stats status=%d", resp.StatusCode)
	}

	// Before any download the owner sees 0.
	if _, data := e.do(http.MethodGet, statsPath, pub, nil, ""); !strings.Contains(string(data), `"downloads":0`) {
		t.Fatalf("initial stats=%s", data)
	}

	// HEAD, Range (206) and 404 do not count.
	resp, _ := e.do(http.MethodHead, gpkPath, "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD download status=%d", resp.StatusCode)
	}
	resp, _ = doReq(t, http.MethodGet, e.ts.URL+gpkPath, "", map[string]string{"Range": "bytes=0-3"}, "")
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("range download status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/packages/"+fixtureApp+"/"+fixtureVersion+"/missing.gpk", "", nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing file status=%d", resp.StatusCode)
	}
	time.Sleep(60 * time.Millisecond)
	if _, data := e.do(http.MethodGet, statsPath, pub, nil, ""); !strings.Contains(string(data), `"downloads":0`) {
		t.Fatalf("non-200 requests counted: %s", data)
	}

	// A full GET counts once.
	resp, data := e.do(http.MethodGet, gpkPath, "", nil, "")
	if resp.StatusCode != http.StatusOK || len(data) == 0 {
		t.Fatalf("download status=%d len=%d", resp.StatusCode, len(data))
	}
	waitDownloads(t, e, pub, "1")
	// A second full GET counts again; admin also sees the count.
	resp, _ = e.do(http.MethodGet, gpkPath, "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second download status=%d", resp.StatusCode)
	}
	waitDownloads(t, e, admin, "2")

	// Public prod-published detail must NOT expose downloads.
	_, data = e.do(http.MethodGet, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion, "", nil, "")
	pkg := decodeBody(t, data)["package"].(map[string]any)
	if _, ok := pkg["downloads"]; ok {
		t.Fatalf("public package detail exposes downloads: %v", pkg)
	}
	// Owner detail includes downloads.
	_, data = e.do(http.MethodGet, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion, pub, nil, "")
	pkg = decodeBody(t, data)["package"].(map[string]any)
	if pkg["downloads"] != float64(2) {
		t.Fatalf("owner package detail downloads=%v", pkg["downloads"])
	}
	// Package list includes downloads for the owner.
	_, data = e.do(http.MethodGet, "/api/v1/marketplace/packages", pub, nil, "")
	pkgs := decodeBody(t, data)["packages"].([]any)
	if len(pkgs) != 1 || pkgs[0].(map[string]any)["downloads"] != float64(2) {
		t.Fatalf("package list downloads=%v", pkgs)
	}
}

func TestServiceWorkerRoute(t *testing.T) {
	e := newTestEnv(t, nil)
	resp, data := e.do(http.MethodGet, "/sw.js", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sw.js status=%d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Fatalf("sw.js content-type=%q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("sw.js cache-control=%q", cc)
	}
	if scope := resp.Header.Get("Service-Worker-Allowed"); scope != "/" {
		t.Fatalf("sw.js allowed=%q", scope)
	}
	if !strings.Contains(string(data), "playos-store-v") || !strings.Contains(string(data), "addEventListener(\"fetch\"") {
		t.Fatalf("sw.js body unexpected: %s", data[:min(len(data), 120)])
	}
	resp, head := e.do(http.MethodHead, "/sw.js", "", nil, "")
	if resp.StatusCode != http.StatusOK || len(head) != 0 {
		t.Fatalf("sw.js HEAD status=%d len=%d", resp.StatusCode, len(head))
	}
	if resp, _ := e.do(http.MethodPost, "/sw.js", "", nil, ""); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("sw.js POST status=%d", resp.StatusCode)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
