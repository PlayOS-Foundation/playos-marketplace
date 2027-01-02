// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/config"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/market"
)

func TestPortalAppHeadInjectionAndMetadata(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	e.uploadFixture(pub)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/prod/publish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}
	metaBody := `{"long_description":"A long description for the fixture app.","homepage":"https://playos.dev/","license":"MIT","screenshots":["https://store.playos.dev/shot1.png","https://store.playos.dev/shot2.png"]}`
	if resp, data := e.do(http.MethodPut, "/api/v1/marketplace/apps/"+fixtureApp+"/meta", pub, strings.NewReader(metaBody), "application/json"); resp.StatusCode != http.StatusOK {
		t.Fatalf("put meta status=%d body=%s", resp.StatusCode, data)
	}

	resp, body := e.do(http.MethodGet, "/app/"+fixtureApp, "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("app page status=%d body=%s", resp.StatusCode, body)
	}
	html := string(body)

	for _, want := range []string{
		"<title>",
		"</title>",
		`<link rel="canonical" href="https://store.example/app/` + fixtureApp + `">`,
		`<meta property="og:url" content="https://store.example/app/` + fixtureApp + `">`,
		`<meta property="og:image" content="https://store.example/app/` + fixtureApp + `/og.png">`,
		`<meta name="twitter:card" content="summary_large_image">`,
		`<meta name="twitter:image" content="https://store.example/app/` + fixtureApp + `/og.png">`,
		`<script type="application/ld+json">`,
		`"@type":"SoftwareApplication"`,
		`"applicationCategory":"Game"`,
		`"softwareVersion":"` + fixtureVersion + `"`,
		`"operatingSystem":"PlayOS"`,
		`"downloadUrl":"https://store.example/packages/` + fixtureApp + `/` + fixtureVersion + `/` + fixtureApp + `-` + fixtureVersion + `.gpk"`,
		`data-page="app"`,
		`id="app-detail"`,
		`id="back-link"`,
		`/assets/portal.js?v=14`,
		`/assets/portal.css?v=10`,
		`connect-src 'self' https://auth.playos.dev;`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("served app page missing %q", want)
		}
	}
	if strings.Contains(html, `<meta name="robots" content="noindex">`) {
		t.Fatalf("served app page still carries noindex")
	}
	// Metadata is present in the JSON-LD (fixture description or metadata long description).
	if !strings.Contains(html, "long description") && !strings.Contains(html, "Fixture") {
		t.Fatalf("JSON-LD missing app text: %s", html[:400])
	}
	// Normalized trailing-slash route gets the same injected head.
	if resp, slashBody := e.do(http.MethodGet, "/app/"+fixtureApp+"/", "", nil, ""); resp.StatusCode != http.StatusOK ||
		!strings.Contains(string(slashBody), `rel="canonical"`) {
		t.Fatalf("trailing slash app page not injected (status=%d)", resp.StatusCode)
	}
	// HEAD returns headers only.
	headResp, headBody := e.do(http.MethodHead, "/app/"+fixtureApp, "", nil, "")
	if headResp.StatusCode != http.StatusOK || len(headBody) != 0 {
		t.Fatalf("HEAD app page status=%d len=%d", headResp.StatusCode, len(headBody))
	}
}

func TestPortalAppHeadEscaping(t *testing.T) {
	e := newTestEnv(t, nil)
	hostileName := `</title><img src=x onerror=alert(1)>`
	hostileDesc := `"><script>alert(2)</script>`
	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.xss", Version: "1.0.0", Type: "game",
		Name: hostileName, Description: hostileDesc,
		PublisherID: "pub-a", PublisherName: `Pub </script><script>alert(3)</script>`,
	}, market.ChannelProd, time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC))
	// Rebuild the signed catalog cache so catalogHasApp sees the seeded app.
	if err := e.srv.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	pub := e.token("pub-a", "publisher")
	metaBody := `{"long_description":"</script><script>alert(4)</script>","homepage":"https://playos.dev/","license":"MIT"}`
	if resp, data := e.do(http.MethodPut, "/api/v1/marketplace/apps/com.example.xss/meta", pub, strings.NewReader(metaBody), "application/json"); resp.StatusCode != http.StatusOK {
		t.Fatalf("put meta status=%d body=%s", resp.StatusCode, data)
	}

	resp, body := e.do(http.MethodGet, "/app/com.example.xss", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("xss app page status=%d body=%s", resp.StatusCode, body)
	}
	html := string(body)
	if strings.Count(html, "</title>") != 1 {
		t.Fatalf("hostile name broke the title tag: count=%d", strings.Count(html, "</title>"))
	}
	for _, bad := range []string{"<img src=x", "<script>alert(", "</script><script"} {
		if strings.Contains(html, bad) {
			t.Fatalf("served app page contains unescaped payload %q", bad)
		}
	}
	// Escaped content still present in some encoded form.
	if !strings.Contains(html, "&lt;img src=x") && !strings.Contains(html, `\u003cimg`) {
		t.Fatalf("escaped name missing from head: %s", html[:600])
	}
	// The JSON-LD block must parse as JSON and stop before any injected script tag.
	start := strings.Index(html, `<script type="application/ld+json">`)
	if start < 0 {
		t.Fatalf("missing JSON-LD block")
	}
	rest := html[start+len(`<script type="application/ld+json">`):]
	end := strings.Index(rest, "</script>")
	if end < 0 {
		t.Fatalf("unterminated JSON-LD block")
	}
	if strings.Contains(rest[:end], "<script") {
		t.Fatalf("JSON-LD contains a raw script tag: %s", rest[:end])
	}
	var ld struct {
		Type      string `json:"@type"`
		Name      string `json:"name"`
		Desc      string `json:"description"`
		Publisher struct {
			Name string `json:"name"`
		} `json:"publisher"`
	}
	if err := json.Unmarshal([]byte(rest[:end]), &ld); err != nil {
		t.Fatalf("JSON-LD does not parse: %v", err)
	}
	if ld.Type != "SoftwareApplication" || ld.Name != hostileName {
		t.Fatalf("JSON-LD name/type wrong: %+v", ld)
	}
	if !strings.Contains(ld.Publisher.Name, "alert(3)") {
		t.Fatalf("JSON-LD publisher escaped incorrectly: %q", ld.Publisher.Name)
	}
}

func TestPortalAppHeadDevOriginsCSP(t *testing.T) {
	e := newTestEnv(t, func(cfg *config.Config) {
		cfg.PortalExtraConnectSrc = []string{"https://auth.lvh.me:18443"}
	})
	pub := e.token("pub-a", "publisher")
	e.uploadFixture(pub)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/prod/publish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}
	_, body := e.do(http.MethodGet, "/app/"+fixtureApp, "", nil, "")
	if !strings.Contains(string(body), "connect-src 'self' https://auth.playos.dev https://auth.lvh.me:18443;") {
		t.Fatalf("dev connect-src not injected into app page CSP")
	}
}

func TestPortalOGImage(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	e.uploadFixture(pub)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/prod/publish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}

	resp, body := e.do(http.MethodGet, "/app/"+fixtureApp+"/og.png", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("og.png status=%d body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("og.png content-type=%q", ct)
	}
	etag := resp.Header.Get("ETag")
	if !strings.HasPrefix(etag, `"`) || len(etag) < 10 {
		t.Fatalf("og.png etag=%q", etag)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "public, max-age=3600" {
		t.Fatalf("og.png cache-control=%q", cc)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("og.png decode: %v", err)
	}
	if format != "png" || cfg.Width != 1200 || cfg.Height != 630 {
		t.Fatalf("og.png format=%s size=%dx%d want png 1200x630", format, cfg.Width, cfg.Height)
	}

	// Conditional request + HEAD.
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/app/"+fixtureApp+"/og.png", nil)
	req.Header.Set("If-None-Match", etag)
	cond, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	cond.Body.Close()
	if cond.StatusCode != http.StatusNotModified {
		t.Fatalf("og.png conditional status=%d", cond.StatusCode)
	}
	head, headBody := e.do(http.MethodHead, "/app/"+fixtureApp+"/og.png", "", nil, "")
	if head.StatusCode != http.StatusOK || len(headBody) != 0 || head.Header.Get("ETag") != etag {
		t.Fatalf("og.png HEAD status=%d len=%d etag=%q", head.StatusCode, len(headBody), head.Header.Get("ETag"))
	}

	// Unknown app -> JSON 404.
	if resp, _ := e.do(http.MethodGet, "/app/com.example.unknown/og.png", "", nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown og.png status=%d", resp.StatusCode)
	}
	// Invalid app id -> 404.
	if resp, _ := e.do(http.MethodGet, "/app/-bad/og.png", "", nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("invalid og.png status=%d", resp.StatusCode)
	}

	// Corrupt icon falls back to a monogram image (still 200).
	if err := e.srv.store.WriteFile("packages/com.example.badicon/1.0.0/icon.png", []byte("not a png"), 0o644); err != nil {
		t.Fatal(err)
	}
	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.badicon", Version: "1.0.0", Type: "game", Name: "Broken Icon",
		PublisherID: "pub-a", PublisherName: "Pub A",
		IconPath: "packages/com.example.badicon/1.0.0/icon.png",
	}, market.ChannelProd, time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC))
	if err := e.srv.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	resp, body = e.do(http.MethodGet, "/app/com.example.badicon/og.png", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bad icon og.png status=%d", resp.StatusCode)
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(body)); err != nil {
		t.Fatalf("bad icon og.png decode: %v", err)
	}

	// Valid icon is decoded and composed.
	icon := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			icon.SetRGBA(x, y, color.RGBA{0x5c, 0xc8, 0xff, 0xff})
		}
	}
	var iconBuf bytes.Buffer
	if err := png.Encode(&iconBuf, icon); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.store.WriteFile("packages/com.example.goodicon/1.0.0/icon.png", iconBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.goodicon", Version: "1.0.0", Type: "game", Name: "Good Icon",
		PublisherID: "pub-a", PublisherName: "Pub A",
		IconPath: "packages/com.example.goodicon/1.0.0/icon.png",
	}, market.ChannelProd, time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC))
	if err := e.srv.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	resp, body = e.do(http.MethodGet, "/app/com.example.goodicon/og.png", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("good icon og.png status=%d", resp.StatusCode)
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(body)); err != nil || cfg.Width != 1200 || cfg.Height != 630 {
		t.Fatalf("good icon og.png decode: cfg=%+v err=%v", cfg, err)
	}
}

func TestPortalRobotsAndSitemap(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	e.uploadFixture(pub)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/prod/publish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}
	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.second", Version: "1.0.0", Type: "theme", Name: "Second App",
		PublisherID: "pub-a", PublisherName: "Pub A",
	}, market.ChannelProd, time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC))
	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.draft", Version: "1.0.0", Type: "game", Name: "Draft App",
		PublisherID: "pub-a", PublisherName: "Pub A",
	}, "", time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC))
	if err := e.srv.Init(context.Background()); err != nil {
		t.Fatal(err)
	}

	resp, body := e.do(http.MethodGet, "/robots.txt", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("robots status=%d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("robots content-type=%q", ct)
	}
	robots := string(body)
	for _, want := range []string{"User-agent: *", "Allow: /app/", "Disallow: /api/", "Sitemap: https://store.example/sitemap.xml"} {
		if !strings.Contains(robots, want) {
			t.Fatalf("robots.txt missing %q:\n%s", want, robots)
		}
	}

	resp, body = e.do(http.MethodGet, "/sitemap.xml", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sitemap status=%d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/xml; charset=utf-8" {
		t.Fatalf("sitemap content-type=%q", ct)
	}
	etag := resp.Header.Get("ETag")
	if !strings.HasPrefix(etag, `"`) {
		t.Fatalf("sitemap etag=%q", etag)
	}
	var parsed struct {
		XMLName xml.Name `xml:"urlset"`
		URLs    []struct {
			Loc     string `xml:"loc"`
			LastMod string `xml:"lastmod"`
		} `xml:"url"`
	}
	if err := xml.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("sitemap xml: %v\n%s", err, body)
	}
	locs := make(map[string]string)
	for _, u := range parsed.URLs {
		locs[u.Loc] = u.LastMod
	}
	if len(locs) != 2 {
		t.Fatalf("sitemap locs=%v", locs)
	}
	if _, ok := locs["https://store.example/app/"+fixtureApp]; !ok {
		t.Fatalf("sitemap missing fixture app: %v", locs)
	}
	if _, ok := locs["https://store.example/app/com.example.second"]; !ok {
		t.Fatalf("sitemap missing second app: %v", locs)
	}
	if _, ok := locs["https://store.example/app/com.example.draft"]; ok {
		t.Fatalf("sitemap leaked draft app")
	}
	if lm := locs["https://store.example/app/com.example.second"]; lm != "2026-12-22T10:00:00Z" {
		t.Fatalf("sitemap lastmod=%q want 2026-12-22T10:00:00Z", lm)
	}

	// Conditional fetch returns 304 and HEAD returns headers only.
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/sitemap.xml", nil)
	req.Header.Set("If-None-Match", etag)
	cond, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	cond.Body.Close()
	if cond.StatusCode != http.StatusNotModified {
		t.Fatalf("sitemap conditional status=%d", cond.StatusCode)
	}
	head, headBody := e.do(http.MethodHead, "/sitemap.xml", "", nil, "")
	if head.StatusCode != http.StatusOK || len(headBody) != 0 {
		t.Fatalf("sitemap HEAD status=%d len=%d", head.StatusCode, len(headBody))
	}
}
