// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/config"
)

func TestPortalServesCatalogShellAndAssets(t *testing.T) {
	e := newTestEnv(t, nil)

	resp, body := e.do(http.MethodGet, "/", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status=%d body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("GET / content-type=%q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("GET / cache-control=%q", cc)
	}
	html := string(body)
	for _, want := range []string{"PlayOS Store", `data-page="catalog"`, "/assets/portal.js?v=11", "/assets/i18n.js?v=1", "publisher-filter", "Content-Security-Policy", "auth-area"} {
		if !strings.Contains(html, want) {
			t.Fatalf("index.html missing %q", want)
		}
	}
	// /index.html is an alias for the storefront root.
	if resp, body := e.do(http.MethodGet, "/index.html", "", nil, ""); resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "PlayOS Store") {
		t.Fatalf("GET /index.html status=%d", resp.StatusCode)
	}
	for _, pattern := range []string{
		`<script[^>]*src="([^"]+)"`,
		`<link[^>]*rel="stylesheet"[^>]*href="([^"]+)"`,
		`<img[^>]*src="([^"]+)"`,
	} {
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(html, -1) {
			if !strings.HasPrefix(m[1], "/assets/") && !strings.HasPrefix(m[1], "data:") {
				t.Fatalf("index.html loads an external asset: %s", m[1])
			}
		}
	}

	cases := []struct {
		path string
		ct   string
	}{
		{"/assets/portal.css", "text/css; charset=utf-8"},
		{"/assets/portal.js", "text/javascript; charset=utf-8"},
		{"/assets/config.js", "text/javascript; charset=utf-8"},
		{"/assets/fonts/SpaceGrotesk-Bold.ttf", "font/ttf"},
		{"/assets/fonts/LICENSE-IBMPlex.txt", "text/plain; charset=utf-8"},
	}
	for _, tc := range cases {
		resp, data := e.do(http.MethodGet, tc.path, "", nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", tc.path, resp.StatusCode, data)
		}
		if ct := resp.Header.Get("Content-Type"); ct != tc.ct {
			t.Fatalf("GET %s content-type=%q want %q", tc.path, ct, tc.ct)
		}
		wantCC := "public, max-age=86400"
		if tc.path == "/assets/config.js" {
			wantCC = "no-cache"
		}
		if cc := resp.Header.Get("Cache-Control"); cc != wantCC {
			t.Fatalf("GET %s cache-control=%q want %q", tc.path, cc, wantCC)
		}
		if len(data) == 0 {
			t.Fatalf("GET %s returned empty body", tc.path)
		}
	}

	// HEAD on the portal page returns headers without a body.
	resp, data := e.do(http.MethodHead, "/", "", nil, "")
	if resp.StatusCode != http.StatusOK || len(data) != 0 {
		t.Fatalf("HEAD / status=%d bodylen=%d", resp.StatusCode, len(data))
	}

	// Non-GET portal methods are rejected.
	if resp, _ := e.do(http.MethodPost, "/", "", strings.NewReader(""), ""); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST / status=%d", resp.StatusCode)
	}
}

func TestPortalAppDetailAndNotFound(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")

	// Empty catalog: a valid-looking app id is a clean 404 page.
	resp, body := e.do(http.MethodGet, "/app/com.example.fixture", "", nil, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown app on empty catalog status=%d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("not-found content-type=%q", ct)
	}
	if !strings.Contains(string(body), "Page not found") {
		t.Fatalf("not-found page missing message")
	}

	// Publish the fixture app so it appears in the catalog.
	e.uploadFixture(pub)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/publish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}

	resp, body = e.do(http.MethodGet, "/app/"+fixtureApp, "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app fixture status=%d body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("app page content-type=%q", ct)
	}
	if !strings.Contains(string(body), `data-page="app"`) || !strings.Contains(string(body), `/assets/portal.js?v=11`) ||
		!strings.Contains(string(body), `/assets/portal.css?v=10`) {
		t.Fatalf("app page is not the portal shell")
	}
	// Trailing slash resolves the same app.
	if resp, _ := e.do(http.MethodGet, "/app/"+fixtureApp+"/", "", nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app fixture/ status=%d", resp.StatusCode)
	}
	// S146: the server redirects /app.html?id= to the canonical /app/<id>.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequest(http.MethodGet, e.ts.URL+"/app.html?id="+fixtureApp, nil)
	if err != nil {
		t.Fatal(err)
	}
	redirectResp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	redirectResp.Body.Close()
	if redirectResp.StatusCode != http.StatusFound || redirectResp.Header.Get("Location") != "/app/"+fixtureApp {
		t.Fatalf("GET /app.html?id=fixture status=%d location=%q want 302 /app/%s",
			redirectResp.StatusCode, redirectResp.Header.Get("Location"), fixtureApp)
	}
	for _, badQ := range []string{"/app.html", "/app.html?id=", "/app.html?id=com.example.unknown", "/app.html?id=../server.go"} {
		resp, body := e.do(http.MethodGet, badQ, "", nil, "")
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "Page not found") {
			t.Fatalf("GET %s status=%d want 404 themed page", badQ, resp.StatusCode)
		}
	}

	for _, bad := range []string{
		"/app/",
		"/app/../server.go",
		"/app/com.example.unknown",
		"/app/evil/extra",
		"/app/-leading-dash",
		"/app/bad%20id",
		"/app/" + strings.Repeat("a", 129),
	} {
		resp, body := e.do(http.MethodGet, bad, "", nil, "")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s status=%d want 404", bad, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" || !strings.Contains(string(body), "Page not found") {
			t.Fatalf("GET %s did not return the portal 404 page (ct=%q)", bad, ct)
		}
	}
}

func TestPortalDoesNotChangeAPIOrExposeAssets(t *testing.T) {
	e := newTestEnv(t, nil)

	// Unknown API paths keep the JSON 404 contract.
	resp, body := e.do(http.MethodGet, "/api/v1/marketplace/nope", "", nil, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown API status=%d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("unknown API content-type=%q", ct)
	}
	if decodeBody(t, body)["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("unknown API body=%s", body)
	}

	// Unknown non-API paths are still JSON 404 (portal exposes only its routes).
	for _, p := range []string{"/nope", "/store", "/admin", "/assets", "/assets/"} {
		resp, _ := e.do(http.MethodGet, p, "", nil, "")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s status=%d want 404", p, resp.StatusCode)
		}
	}

	// Asset traversal attempts never escape the embedded portal.
	for _, p := range []string{
		"/assets/../index.html",
		"/assets/../../go.mod",
		"/assets/%2e%2e/index.html",
		"/assets/fonts/../../portal.css",
		"/assets/missing.css",
	} {
		resp, _ := e.do(http.MethodGet, p, "", nil, "")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s status=%d want 404", p, resp.StatusCode)
		}
	}

	// The public catalog and store endpoints still work.
	resp, body = e.do(http.MethodGet, "/api/v1/marketplace/store", "", nil, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `/api/v1/marketplace/catalog.json`) {
		t.Fatalf("store endpoint broken: %d %s", resp.StatusCode, body)
	}
	resp, body = e.do(http.MethodGet, "/api/v1/marketplace/catalog.json", "", nil, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"catalog_version"`) {
		t.Fatalf("catalog endpoint broken: %d %s", resp.StatusCode, body)
	}
}

// S142: the portal shell carries the production CSP (no dev origins), the
// accessibility landmarks, URL-state/sort/paging controls, the offline and
// verification surfaces, and the ETag/cache/store-info logic in portal.js.
func TestPortalCSPAndShellMarkers(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	e.uploadFixture(pub)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/publish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}

	_, body := e.do(http.MethodGet, "/", "", nil, "")
	html := string(body)
	for _, want := range []string{
		"connect-src 'self' https://auth.playos.dev;",
		`<link rel="stylesheet" href="/assets/tokens.css?v=1">`,
		`class="skip-link" href="#main"`,
		`<main id="main">`,
		`id="sort-select"`,
		`id="load-more"`,
		`id="offline-banner"`,
		`id="store-verify"`,
		`id="store-name-footer"`,
		`id="catalog-notice"`,
		`id="shelves"`,
		`id="store-logo"`,
		`id="store-description"`,
		`id="store-homepage"`,
		"/assets/portal.js?v=11",
		"/assets/portal.css?v=10",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("index.html missing %q", want)
		}
	}
	// The result count is the only live region; the grid is not re-announced per keystroke.
	if !strings.Contains(html, `id="result-count" aria-live="polite"`) {
		t.Fatalf("result-count is not the live region")
	}
	if strings.Contains(html, `id="catalog-list" aria-live`) {
		t.Fatalf("catalog grid must not be an aria-live region")
	}
	// The served production HTML must not carry development origins.
	for _, bad := range []string{"auth.lvh.me", "playos.lan", "localhost", "127.0.0.1"} {
		if strings.Contains(html, bad) {
			t.Fatalf("index.html leaks dev origin %q", bad)
		}
	}

	_, appBody := e.do(http.MethodGet, "/app/"+fixtureApp, "", nil, "")
	appHTML := string(appBody)
	for _, want := range []string{
		"connect-src 'self' https://auth.playos.dev;",
		`<link rel="stylesheet" href="/assets/tokens.css?v=1">`,
		`class="skip-link" href="#main"`,
		`<main id="main">`,
		`id="back-link"`,
		`id="offline-banner"`,
		`id="store-verify"`,
		`id="store-name-footer"`,
	} {
		if !strings.Contains(appHTML, want) {
			t.Fatalf("app.html missing %q", want)
		}
	}
	if strings.Contains(appHTML, "localhost") || strings.Contains(appHTML, "auth.lvh.me") {
		t.Fatalf("app.html leaks dev origins")
	}

	_, jsBody := e.do(http.MethodGet, "/assets/portal.js", "", nil, "")
	js := string(jsBody)
	for _, want := range []string{
		"If-None-Match",
		"playos.catalog.v1:",
		"/api/v1/marketplace/store",
		`window.location.pathname === "/app.html"`,
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("portal.js missing %q", want)
		}
	}
}

// S142: dev/LAN stacks can opt into extra connect-src origins through config;
// the default production response and the 404 page never include them.
func TestPortalCSPInjectsConfiguredDevOrigins(t *testing.T) {
	e := newTestEnv(t, func(cfg *config.Config) {
		cfg.PortalExtraConnectSrc = []string{"https://auth.lvh.me:18443", "http://localhost:*"}
	})
	_, body := e.do(http.MethodGet, "/", "", nil, "")
	html := string(body)
	want := "connect-src 'self' https://auth.playos.dev https://auth.lvh.me:18443 http://localhost:*;"
	if !strings.Contains(html, want) {
		t.Fatalf("configured dev origins were not injected into the portal CSP")
	}
	_, nf := e.do(http.MethodGet, "/app/com.example.missing", "", nil, "")
	if strings.Contains(string(nf), "http://localhost:*") {
		t.Fatalf("notfound page must not carry portal connect-src overrides")
	}
}
