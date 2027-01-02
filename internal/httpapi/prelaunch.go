// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Sprint 176: pre-launch store gate. With PLAYOS_MARKETPLACE_PRELAUNCH=1 the
// public storefront (portal pages, receipts, catalog metadata and downloads) is
// closed to anonymous visitors and Early Bird accounts; only a signed-in,
// non-earlybird PlayOSUniverse session (verified against the BFF
// /auth/session) can browse. The device store worker and the site snapshot
// generator stay allowlisted by User-Agent for the data endpoints.
const (
	preLaunchTTL           = 10 * time.Second
	preLaunchWorkerPrefix  = "playos-store-worker/"
	preLaunchSitegenPrefix = "playos-site-data/"
	preLaunchSitegenAlt    = "playos-sitegen/"
	preLaunchSessionCookie = "playos_session"
)

const (
	preLaunchPathNone = iota
	preLaunchPathPage
	preLaunchPathData
)

type preLaunchGate struct {
	sessionURL string
	client     *http.Client
	mu         sync.Mutex
	cache      map[string]preLaunchDecision
}

type preLaunchDecision struct {
	allowed bool
	expires time.Time
}

func newPreLaunchGate(sessionURL string) *preLaunchGate {
	return &preLaunchGate{
		sessionURL: sessionURL,
		client:     &http.Client{Timeout: 2 * time.Second},
		cache:      make(map[string]preLaunchDecision),
	}
}

// block reports whether r was handled by the gate. When it returns false the
// normal router handles the request.
func (g *preLaunchGate) block(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	switch {
	case p == "/healthz" || p == "/sw.js" || strings.HasPrefix(p, "/assets/"):
		return false
	case p == "/robots.txt":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		_, _ = io.WriteString(w, "User-agent: *\nDisallow: /\n")
		return true
	case p == "/sitemap.xml":
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return true
	}
	kind := preLaunchPathKind(r)
	if kind == preLaunchPathNone {
		return false
	}
	if kind == preLaunchPathData && preLaunchAllowlistedClient(r) {
		return false
	}
	if g.sessionAllowed(r) {
		return false
	}
	if kind == preLaunchPathPage {
		writePreLaunchPage(w)
		return true
	}
	writeError(w, http.StatusNotFound, "not_found", "not found")
	return true
}

func preLaunchPathKind(r *http.Request) int {
	p := r.URL.Path
	switch {
	case p == "/" || p == "/index.html" || p == "/app.html":
		return preLaunchPathPage
	case strings.HasPrefix(p, "/app/"):
		if strings.HasSuffix(p, "/og.png") {
			return preLaunchPathData
		}
		return preLaunchPathPage
	case p == "/api/v1/marketplace/store" || p == "/api/v1/marketplace/catalog.json" ||
		p == "/api/v1/marketplace/meta.json" || p == "/api/v1/marketplace/featured.json" ||
		p == "/api/v1/marketplace/deltas.json":
		return preLaunchPathData
	case strings.HasPrefix(p, "/api/v1/marketplace/apps/"):
		rest := strings.TrimPrefix(p, "/api/v1/marketplace/apps/")
		parts := strings.Split(rest, "/")
		if len(parts) == 1 && parts[0] != "" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			return preLaunchPathData
		}
		return preLaunchPathNone
	case strings.HasPrefix(p, "/api/v1/marketplace/packages/"):
		if r.Header.Get("Authorization") != "" {
			return preLaunchPathNone
		}
		return preLaunchPathData
	case strings.HasPrefix(p, "/packages/") || strings.HasPrefix(p, "/deltas/") || strings.HasPrefix(p, "/media/"):
		return preLaunchPathData
	}
	return preLaunchPathNone
}

func preLaunchAllowlistedClient(r *http.Request) bool {
	ua := r.UserAgent()
	return strings.HasPrefix(ua, preLaunchWorkerPrefix) ||
		strings.HasPrefix(ua, preLaunchSitegenPrefix) ||
		strings.HasPrefix(ua, preLaunchSitegenAlt)
}

func (g *preLaunchGate) sessionAllowed(r *http.Request) bool {
	cookie := r.Header.Get("Cookie")
	if cookie == "" || !strings.Contains(cookie, preLaunchSessionCookie+"=") {
		return false
	}
	now := time.Now()
	sum := sha256.Sum256([]byte(cookie))
	key := hex.EncodeToString(sum[:])
	g.mu.Lock()
	if d, ok := g.cache[key]; ok && now.Before(d.expires) {
		g.mu.Unlock()
		return d.allowed
	}
	g.mu.Unlock()
	allowed := g.checkSession(r.Context(), cookie)
	g.mu.Lock()
	if len(g.cache) > 512 {
		for k, d := range g.cache {
			if now.After(d.expires) {
				delete(g.cache, k)
			}
		}
	}
	g.cache[key] = preLaunchDecision{allowed: allowed, expires: now.Add(preLaunchTTL)}
	g.mu.Unlock()
	return allowed
}

func (g *preLaunchGate) checkSession(ctx context.Context, cookie string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.sessionURL, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Accept", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var body struct {
		Authenticated bool     `json:"authenticated"`
		EarlyBird     bool     `json:"early_bird"`
		Roles         []string `json:"roles"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&body); err != nil {
		return false
	}
	if !body.Authenticated || body.EarlyBird {
		return false
	}
	if hasRole(body.Roles, "earlybird") && !hasRole(body.Roles, "admin") && !hasRole(body.Roles, "publisher") {
		return false
	}
	return true
}

func hasRole(roles []string, want string) bool {
	for _, r := range roles {
		if r == want {
			return true
		}
	}
	return false
}

const preLaunchHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>PlayOS Store — coming soon</title>
<meta name="robots" content="noindex, nofollow">
<style>
  :root { color-scheme: dark; }
  body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: radial-gradient(1200px 600px at 50% -10%, #12305a 0%, #06142e 55%, #040b18 100%); color: #e8f1ff; font-family: system-ui, -apple-system, "Segoe UI", Roboto, sans-serif; }
  main { max-width: 560px; padding: 48px 28px; text-align: center; }
  .kicker { letter-spacing: .14em; text-transform: uppercase; font-size: 12px; color: #8fdcff; margin: 0 0 14px; }
  h1 { font-size: clamp(28px, 5vw, 42px); margin: 0 0 14px; font-weight: 700; }
  p { color: #b9cbe6; line-height: 1.55; margin: 0 0 12px; }
  a { color: #5cc8ff; font-weight: 600; text-decoration: none; }
  a:hover { text-decoration: underline; }
</style>
</head>
<body>
<main>
  <p class="kicker">PlayOSUniverse</p>
  <h1>PlayOS Store is coming soon</h1>
  <p>PlayOSUniverse is not open yet. The Store, your library and cloud services will open with your PlayOS account — thank you for your patience.</p>
  <p><a href="https://playos.dev/">Back to playos.dev</a></p>
</main>
</body>
</html>
`

func writePreLaunchPage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, preLaunchHTML)
}
