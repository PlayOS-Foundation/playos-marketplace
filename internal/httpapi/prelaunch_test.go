// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/config"
)

func preLaunchGet(t *testing.T, url, cookie, ua string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(body)
}

// Sprint 176: pre-launch mode closes the public storefront to anonymous and
// Early Bird visitors, opens it for an approved session, and keeps the device
// worker / site snapshot generator allowlisted for data endpoints.
func TestPreLaunchGate(t *testing.T) {
	sessions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := r.Header.Get("Cookie")
		resp := map[string]any{"authenticated": false, "enabled": true}
		switch {
		case strings.Contains(c, "playos_session=admin-token"):
			resp = map[string]any{"authenticated": true, "early_bird": false, "roles": []string{"player", "admin"}}
		case strings.Contains(c, "playos_session=player-token"):
			resp = map[string]any{"authenticated": true, "early_bird": false, "roles": []string{"player"}}
		case strings.Contains(c, "playos_session=early-token"):
			resp = map[string]any{"authenticated": true, "early_bird": true, "roles": []string{"player", "earlybird"}}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(sessions.Close)

	e := newTestEnv(t, func(cfg *config.Config) {
		cfg.PreLaunch = true
		cfg.AuthSessionURL = sessions.URL
	})

	// Anonymous: pages show the coming-soon card; data endpoints 404.
	resp, body := preLaunchGet(t, e.ts.URL+"/", "", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "PlayOS Store is coming soon") {
		t.Fatalf("anon / = %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Robots-Tag") == "" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("anon / headers = %v", resp.Header)
	}
	if strings.Contains(body, "portal.js") {
		t.Fatalf("anon / leaked the portal shell")
	}
	for _, path := range []string{"/app.html", "/app/com.example.app00"} {
		resp, body = preLaunchGet(t, e.ts.URL+path, "", "")
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "PlayOS Store is coming soon") {
			t.Fatalf("anon %s = %d %s", path, resp.StatusCode, body)
		}
	}
	for _, path := range []string{
		"/api/v1/marketplace/store",
		"/api/v1/marketplace/catalog.json",
		"/api/v1/marketplace/meta.json",
		"/api/v1/marketplace/featured.json",
		"/api/v1/marketplace/deltas.json",
		"/api/v1/marketplace/apps/com.example.app00",
		"/api/v1/marketplace/packages/com.example.app00/1.0.0",
		"/packages/com.example.app00/1.0.0/com.example.app00-1.0.0.gpk",
		"/app/com.example.app00/og.png",
		"/sitemap.xml",
	} {
		resp, body = preLaunchGet(t, e.ts.URL+path, "", "")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("anon %s = %d %s (want 404)", path, resp.StatusCode, body)
		}
	}
	resp, body = preLaunchGet(t, e.ts.URL+"/robots.txt", "", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Disallow: /") {
		t.Fatalf("prelaunch robots = %d %s", resp.StatusCode, body)
	}
	// Static assets and the service worker stay available; health is public.
	for _, path := range []string{"/assets/portal.js", "/sw.js", "/healthz"} {
		resp, _ = preLaunchGet(t, e.ts.URL+path, "", "")
		if resp.StatusCode == http.StatusNotFound {
			t.Fatalf("prelaunch %s unexpectedly 404", path)
		}
	}

	// Early Bird session stays parked.
	resp, body = preLaunchGet(t, e.ts.URL+"/", "playos_session=early-token", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "coming soon") {
		t.Fatalf("earlybird / = %d %s", resp.StatusCode, body)
	}
	resp, _ = preLaunchGet(t, e.ts.URL+"/api/v1/marketplace/catalog.json", "playos_session=early-token", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("earlybird catalog = %d", resp.StatusCode)
	}

	// Approved sessions (admin or an opened player) see the real store.
	for _, cookie := range []string{"playos_session=admin-token", "playos_session=player-token"} {
		resp, body = preLaunchGet(t, e.ts.URL+"/", cookie, "")
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "portal.js") || strings.Contains(body, "coming soon") {
			t.Fatalf("approved %s / = %d", cookie, resp.StatusCode)
		}
		resp, body = preLaunchGet(t, e.ts.URL+"/api/v1/marketplace/catalog.json", cookie, "")
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "catalog_version") {
			t.Fatalf("approved %s catalog = %d %s", cookie, resp.StatusCode, body)
		}
	}

	// Device worker and site generator stay allowlisted for data endpoints.
	for _, ua := range []string{"playos-store-worker/1", "playos-sitegen/1"} {
		resp, body = preLaunchGet(t, e.ts.URL+"/api/v1/marketplace/catalog.json", "", ua)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "catalog_version") {
			t.Fatalf("%s catalog = %d %s", ua, resp.StatusCode, body)
		}
		resp, body = preLaunchGet(t, e.ts.URL+"/", "", ua)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "coming soon") {
			t.Fatalf("%s / = %d (page stays closed)", ua, resp.StatusCode)
		}
	}

	// Gate off by default: the public storefront works as before.
	open := newTestEnv(t, nil)
	resp, body = preLaunchGet(t, open.ts.URL+"/", "", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "portal.js") {
		t.Fatalf("default / = %d", resp.StatusCode)
	}
	resp, _ = preLaunchGet(t, open.ts.URL+"/api/v1/marketplace/catalog.json", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("default catalog = %d", resp.StatusCode)
	}
}
