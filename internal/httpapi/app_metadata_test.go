// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/market"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.10.0", "1.9.0", 1},
		{"1.9.0", "1.10.0", -1},
		{"1.0.0", "1.0.0", 0},
		{"2.0", "2.0.1", -1},
		{"1.0.10", "1.0.9", 1},
		{"1.0.0-alpha", "1.0.0-beta", -1},
		{"", "", 0},
	}
	for _, tc := range cases {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Fatalf("compareVersions(%q,%q)=%d want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestAppMetadataUpdateAndExtendedAppView(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	admin := e.token("admin-1", "admin")
	e.uploadFixture(pub)
	resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/prod/publish", pub, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}

	body := `{"long_description":"A longer description\nwith two lines","homepage":"https://playos.dev/","license":"MIT","screenshots":["https://media.example/shot1.png","https://media.example/shot2.png"]}`
	resp, data = e.do(http.MethodPut, "/api/v1/marketplace/apps/"+fixtureApp+"/meta", pub, strings.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put meta status=%d body=%s", resp.StatusCode, data)
	}
	doc := decodeBody(t, data)
	if doc["ok"] != true || doc["app_id"] != fixtureApp {
		t.Fatalf("put meta body=%s", data)
	}
	meta := doc["metadata"].(map[string]any)
	if meta["long_description"] != "A longer description\nwith two lines" ||
		meta["homepage"] != "https://playos.dev/" || meta["license"] != "MIT" ||
		meta["publisher"] != "pub-a-name" {
		t.Fatalf("put meta metadata=%v", meta)
	}
	shots := meta["screenshots"].([]any)
	if len(shots) != 2 || shots[0] != "https://media.example/shot1.png" {
		t.Fatalf("put meta screenshots=%v", shots)
	}
	if meta["updated_at"] != "2026-12-27T01:02:03Z" {
		t.Fatalf("put meta updated_at=%v", meta["updated_at"])
	}
	if cats, ok := meta["categories"].([]any); !ok || len(cats) != 0 {
		t.Fatalf("put meta categories=%v", meta["categories"])
	}

	countAppMetadataAudit := func() int {
		t.Helper()
		resp, data := e.do(http.MethodGet, "/api/v1/marketplace/admin/audit?app_id="+fixtureApp, admin, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("audit status=%d body=%s", resp.StatusCode, data)
		}
		n := 0
		for _, raw := range decodeBody(t, data)["events"].([]any) {
			ev := raw.(map[string]any)
			if ev["kind"] != market.AuditAppMetadataUpdate {
				continue
			}
			if ev["app_id"] != fixtureApp || ev["version"] != "" || ev["channel"] != "" || ev["actor_sub"] != "pub-a" {
				t.Fatalf("audit event=%v", ev)
			}
			n++
		}
		return n
	}
	if n := countAppMetadataAudit(); n != 1 {
		t.Fatalf("app metadata audit events=%d want 1", n)
	}

	// Identical payload does not append another audit event.
	resp, data = e.do(http.MethodPut, "/api/v1/marketplace/apps/"+fixtureApp+"/meta", pub, strings.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("no-op put meta status=%d body=%s", resp.StatusCode, data)
	}
	if n := countAppMetadataAudit(); n != 1 {
		t.Fatalf("no-op put meta audit events=%d want 1", n)
	}

	// Partial update keeps the other stored fields.
	resp, data = e.do(http.MethodPut, "/api/v1/marketplace/apps/"+fixtureApp+"/meta", pub, strings.NewReader(`{"homepage":"https://playos.dev/install.html"}`), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("partial put meta status=%d body=%s", resp.StatusCode, data)
	}
	meta = decodeBody(t, data)["metadata"].(map[string]any)
	if meta["homepage"] != "https://playos.dev/install.html" || meta["license"] != "MIT" ||
		meta["long_description"] != "A longer description\nwith two lines" {
		t.Fatalf("partial put meta metadata=%v", meta)
	}
	if n := countAppMetadataAudit(); n != 2 {
		t.Fatalf("partial put meta audit events=%d want 2", n)
	}

	// Extended public app view keeps existing keys and adds metadata/channels/architecture.
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/apps/"+fixtureApp, "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("app view status=%d body=%s", resp.StatusCode, data)
	}
	app := decodeBody(t, data)
	if app["ok"] != true || app["app_id"] != fixtureApp {
		t.Fatalf("app view body=%s", data)
	}
	viewMeta := app["metadata"].(map[string]any)
	if viewMeta["homepage"] != "https://playos.dev/install.html" || viewMeta["license"] != "MIT" {
		t.Fatalf("app view metadata=%v", viewMeta)
	}
	if viewMeta["updated_at"] != "2026-12-27T01:02:03Z" {
		t.Fatalf("app view metadata updated_at=%v", viewMeta["updated_at"])
	}
	versions := app["versions"].([]any)
	if len(versions) != 1 {
		t.Fatalf("app view versions=%v", versions)
	}
	v := versions[0].(map[string]any)
	for _, key := range []string{"version", "type", "size", "sha256", "url", "min_api", "published_at"} {
		if _, ok := v[key]; !ok {
			t.Fatalf("app view version missing %q: %v", key, v)
		}
	}
	if v["architecture"] != "x86_64" {
		t.Fatalf("app view version architecture=%v", v["architecture"])
	}
	chans := v["channels"].([]any)
	if len(chans) != 1 || chans[0] != "prod" {
		t.Fatalf("app view version channels=%v", chans)
	}
}

func TestAppMetadataPublisherAndCategories(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	admin := e.token("admin-1", "admin")
	e.uploadFixture(pub)
	publish := func(path string) {
		t.Helper()
		resp, data := e.do(http.MethodPost, path, pub, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("publish %s status=%d body=%s", path, resp.StatusCode, data)
		}
	}
	publish("/api/v1/marketplace/packages/" + fixtureApp + "/" + fixtureVersion + "/channels/prod/publish")
	// Package-level categories from S126 stay supported; the app view unions them.
	resp, data := e.do(http.MethodPut, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/metadata", pub,
		strings.NewReader(`{"categories":["demo","game"]}`), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("package metadata status=%d body=%s", resp.StatusCode, data)
	}

	metaPath := "/api/v1/marketplace/apps/" + fixtureApp + "/meta"
	resp, data = e.do(http.MethodPut, metaPath, pub,
		strings.NewReader(`{"publisher":"PlayOS Team","categories":["sdk-sample","game"]}`), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put meta status=%d body=%s", resp.StatusCode, data)
	}
	meta := decodeBody(t, data)["metadata"].(map[string]any)
	if meta["publisher"] != "PlayOS Team" {
		t.Fatalf("publisher override=%v", meta["publisher"])
	}
	cats := meta["categories"].([]any)
	if len(cats) != 3 || cats[0] != "demo" || cats[1] != "game" || cats[2] != "sdk-sample" {
		t.Fatalf("categories union=%v", cats)
	}

	// Public meta.json reflects the override and the union, and its ETag changes.
	metaResp, metaBody := e.do(http.MethodGet, "/api/v1/marketplace/meta.json", "", nil, "")
	if metaResp.StatusCode != http.StatusOK {
		t.Fatalf("meta.json status=%d", metaResp.StatusCode)
	}
	entry := decodeBody(t, metaBody)["apps"].(map[string]any)[fixtureApp].(map[string]any)
	if entry["publisher"] != "PlayOS Team" {
		t.Fatalf("meta.json publisher=%v", entry["publisher"])
	}
	mcats := entry["categories"].([]any)
	if len(mcats) != 3 || mcats[0] != "demo" || mcats[1] != "game" || mcats[2] != "sdk-sample" {
		t.Fatalf("meta.json categories=%v", mcats)
	}
	etag := metaResp.Header.Get("ETag")

	// Public app view carries the same display metadata.
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/apps/"+fixtureApp, "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("app view status=%d body=%s", resp.StatusCode, data)
	}
	viewMeta := decodeBody(t, data)["metadata"].(map[string]any)
	if viewMeta["publisher"] != "PlayOS Team" {
		t.Fatalf("app view publisher=%v", viewMeta["publisher"])
	}

	countAudit := func() int {
		t.Helper()
		resp, data := e.do(http.MethodGet, "/api/v1/marketplace/admin/audit?app_id="+fixtureApp, admin, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("audit status=%d body=%s", resp.StatusCode, data)
		}
		n := 0
		for _, raw := range decodeBody(t, data)["events"].([]any) {
			if raw.(map[string]any)["kind"] == market.AuditAppMetadataUpdate {
				n++
			}
		}
		return n
	}
	if n := countAudit(); n != 1 {
		t.Fatalf("initial app metadata audits=%d want 1", n)
	}
	// Identical payload is a no-op (no audit row, same ETag).
	resp, _ = e.do(http.MethodPut, metaPath, pub,
		strings.NewReader(`{"publisher":"PlayOS Team","categories":["sdk-sample","game"]}`), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("no-op put meta status=%d", resp.StatusCode)
	}
	if n := countAudit(); n != 1 {
		t.Fatalf("no-op app metadata audits=%d want 1", n)
	}
	resp, metaBody = e.do(http.MethodGet, "/api/v1/marketplace/meta.json", "", nil, "")
	if resp.Header.Get("ETag") != etag {
		t.Fatalf("no-op meta.json ETag changed")
	}

	// Clearing both falls back to the package publisher_name and package categories.
	resp, data = e.do(http.MethodPut, metaPath, pub, strings.NewReader(`{"publisher":"","categories":[]}`), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear meta status=%d body=%s", resp.StatusCode, data)
	}
	meta = decodeBody(t, data)["metadata"].(map[string]any)
	if meta["publisher"] != "pub-a-name" {
		t.Fatalf("fallback publisher=%v", meta["publisher"])
	}
	cats = meta["categories"].([]any)
	if len(cats) != 2 || cats[0] != "demo" || cats[1] != "game" {
		t.Fatalf("fallback categories=%v", cats)
	}
	if n := countAudit(); n != 2 {
		t.Fatalf("clear app metadata audits=%d want 2", n)
	}
	resp, metaBody = e.do(http.MethodGet, "/api/v1/marketplace/meta.json", "", nil, "")
	if resp.Header.Get("ETag") == etag {
		t.Fatalf("meta.json ETag did not change after metadata update")
	}
	if entry := decodeBody(t, metaBody)["apps"].(map[string]any)[fixtureApp].(map[string]any); entry["publisher"] != "pub-a-name" {
		t.Fatalf("meta.json fallback publisher=%v", entry["publisher"])
	}
	// Admin can set the display name for any app.
	resp, _ = e.do(http.MethodPut, metaPath, admin, strings.NewReader(`{"publisher":"PlayOS Samples"}`), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin publisher status=%d", resp.StatusCode)
	}
}

func TestAppMetadataValidationNegatives(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	e.uploadFixture(pub)
	resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/prod/publish", pub, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}
	nine := make([]string, 9)
	for i := range nine {
		nine[i] = "https://media.example/shot.png"
	}
	nineJSON, _ := json.Marshal(map[string]any{"screenshots": nine})
	longDesc, _ := json.Marshal(map[string]any{"long_description": strings.Repeat("x", 4001)})
	longLicense, _ := json.Marshal(map[string]any{"license": strings.Repeat("l", 201)})
	longShot, _ := json.Marshal(map[string]any{"screenshots": []string{"https://media.example/" + strings.Repeat("s", 500)}})

	cases := []struct {
		name   string
		body   string
		code   string
		status int
	}{
		{"http screenshot", `{"screenshots":["http://media.example/shot.png"]}`, "invalid_metadata", http.StatusBadRequest},
		{"javascript screenshot", `{"screenshots":["javascript:alert(1)"]}`, "invalid_metadata", http.StatusBadRequest},
		{"credential screenshot", `{"screenshots":["https://user:pass@media.example/shot.png"]}`, "invalid_metadata", http.StatusBadRequest},
		{"nine screenshots", string(nineJSON), "invalid_metadata", http.StatusBadRequest},
		{"long description", string(longDesc), "invalid_metadata", http.StatusBadRequest},
		{"long license", string(longLicense), "invalid_metadata", http.StatusBadRequest},
		{"long screenshot url", string(longShot), "invalid_metadata", http.StatusBadRequest},
		{"http homepage", `{"homepage":"http://playos.dev/"}`, "invalid_metadata", http.StatusBadRequest},
		{"homepage credentials", `{"homepage":"https://user:pass@playos.dev/"}`, "invalid_metadata", http.StatusBadRequest},
		{"control char license", `{"license":"MIT\u0001"}`, "invalid_metadata", http.StatusBadRequest},
		{"long publisher", `{"publisher":"` + strings.Repeat("p", 81) + `"}`, "invalid_metadata", http.StatusBadRequest},
		{"publisher newline", `{"publisher":"Team\nName"}`, "invalid_metadata", http.StatusBadRequest},
		{"publisher control char", `{"publisher":"Team\u0001"}`, "invalid_metadata", http.StatusBadRequest},
		{"bad category slug", `{"categories":["Bad Cat"]}`, "invalid_metadata", http.StatusBadRequest},
		{"uppercase category", `{"categories":["Game"]}`, "invalid_metadata", http.StatusBadRequest},
		{"too many categories", `{"categories":["a1","a2","a3","a4","a5","a6","a7","a8","a9"]}`, "invalid_metadata", http.StatusBadRequest},
		{"duplicate categories", `{"categories":["game","game"]}`, "invalid_metadata", http.StatusBadRequest},
		{"categories wrong type", `{"categories":"game"}`, "bad_request", http.StatusBadRequest},
		{"unknown field", `{"unknown":1}`, "bad_request", http.StatusBadRequest},
		{"invalid json", `{`, "bad_request", http.StatusBadRequest},
		{"oversized body", `{"long_description":"` + strings.Repeat("x", 33*1024) + `"}`, "bad_request", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, data := e.do(http.MethodPut, "/api/v1/marketplace/apps/"+fixtureApp+"/meta", pub, strings.NewReader(tc.body), "application/json")
			if resp.StatusCode != tc.status {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.status, data)
			}
			doc := decodeBody(t, data)
			errObj, _ := doc["error"].(map[string]any)
			if doc["ok"] != false || errObj["code"] != tc.code {
				t.Fatalf("body=%s want code %s", data, tc.code)
			}
		})
	}
}

func TestAppMetadataAuthOwnershipAndRoutes(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	other := e.token("pub-b", "publisher")
	admin := e.token("admin-1", "admin")
	e.uploadFixture(pub)

	path := "/api/v1/marketplace/apps/" + fixtureApp + "/meta"
	payload := `{"license":"MIT"}`

	if resp, _ := e.do(http.MethodPut, path, "", strings.NewReader(payload), "application/json"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, path, other, strings.NewReader(payload), "application/json"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("other publisher status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, path, pub, strings.NewReader(payload), "application/json"); resp.StatusCode != http.StatusOK {
		t.Fatalf("owner status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, path, admin, strings.NewReader(`{"license":"Apache-2.0"}`), "application/json"); resp.StatusCode != http.StatusOK {
		t.Fatalf("admin status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, "/api/v1/marketplace/apps/com.example.missing/meta", pub, strings.NewReader(payload), "application/json"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing app status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, "/api/v1/marketplace/apps/../bad/meta", pub, strings.NewReader(payload), "application/json"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("invalid app id status=%d", resp.StatusCode)
	}

	// Route dispatch.
	if resp, _ := e.do(http.MethodGet, path, "", nil, ""); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET app meta status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/apps/"+fixtureApp+"/other", "", nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("apps unknown suffix status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/apps/", "", nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("apps empty id status=%d", resp.StatusCode)
	}
}

func seedMarketPackage(t *testing.T, e *testEnv, p market.Package, publishChannel string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if p.SHA256 == "" {
		p.SHA256 = strings.Repeat("a", 64)
	}
	if p.SizeBytes == 0 {
		p.SizeBytes = 100
	}
	if p.APIVersion == 0 {
		p.APIVersion = 1
	}
	if p.Architecture == "" {
		p.Architecture = "x86_64"
	}
	if p.MinAPI == 0 {
		p.MinAPI = 1
	}
	if p.Type == "" {
		p.Type = "game"
	}
	if p.Status == "" {
		p.Status = market.StatusDraft
	}
	if p.Manifest == nil {
		p.Manifest = json.RawMessage(`{}`)
	}
	if p.StoragePath == "" {
		p.StoragePath = "packages/" + p.AppID + "/" + p.Version + "/" + p.AppID + "-" + p.Version + ".gpk"
	}
	created, err := e.repo.Insert(ctx, &p)
	if err != nil || !created {
		t.Fatalf("seed insert %s/%s: created=%v err=%v", p.AppID, p.Version, created, err)
	}
	if publishChannel != "" {
		if _, err := e.repo.SetChannel(ctx, p.AppID, p.Version, publishChannel, true, p.PublisherID, p.PublisherName, at); err != nil {
			t.Fatalf("seed publish %s/%s: %v", p.AppID, p.Version, err)
		}
	}
}

func TestMetaJSONEndpoint(t *testing.T) {
	e := newTestEnv(t, nil)
	t2 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	t4 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.multi", Version: "1.9.0", Type: "game",
		Name: "Multi Nine", Description: "old description", PublisherID: "pub-a", PublisherName: "Publisher A",
		Categories: []string{"beta-cat", "alpha"},
	}, market.ChannelProd, t2)
	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.multi", Version: "1.10.0", Type: "game",
		Name: "Multi Ten", Description: "latest description", IconURL: "https://store.example/icon.png",
		PublisherID: "pub-a", PublisherName: "Publisher A", Categories: []string{"alpha", "gamma"},
	}, market.ChannelProd, t3)
	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.theme", Version: "1.0.0", Type: "theme",
		Name: "Theme One", Description: "theme description", PublisherID: "pub-b", PublisherName: "Publisher B",
	}, market.ChannelProd, t2)
	// Not prod-published: must never appear.
	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.draft", Version: "1.0.0", Type: "game",
		Name: "Draft", PublisherID: "pub-a", PublisherName: "Publisher A",
	}, "", t2)
	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.beta", Version: "1.0.0", Type: "game",
		Name: "Beta Only", PublisherID: "pub-a", PublisherName: "Publisher A",
	}, market.ChannelBeta, t2)
	seedMarketPackage(t, e, market.Package{
		AppID: "com.example.gone", Version: "1.0.0", Type: "game",
		Name: "Unpublished", PublisherID: "pub-a", PublisherName: "Publisher A",
	}, "", t2)
	if _, err := e.repo.SetChannel(context.Background(), "com.example.gone", "1.0.0", market.ChannelProd, true, "pub-a", "Publisher A", t2); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.SetChannel(context.Background(), "com.example.gone", "1.0.0", market.ChannelProd, false, "pub-a", "Publisher A", t2); err != nil {
		t.Fatal(err)
	}
	// App-level metadata row newer than the latest package version updates updated_at.
	if _, err := e.repo.UpsertAppMetadata(context.Background(), &market.AppMetadata{
		AppID: "com.example.theme", LongDescription: "theme long description",
		Publisher: "Theme Studio", Categories: []string{"puzzle", "game"},
	}, "pub-b", "Publisher B", t4); err != nil {
		t.Fatal(err)
	}

	resp, data := e.do(http.MethodGet, "/api/v1/marketplace/meta.json", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("meta.json status=%d body=%s", resp.StatusCode, data)
	}
	etag := resp.Header.Get("ETag")
	if !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) || len(etag) < 10 {
		t.Fatalf("meta.json etag=%q", etag)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("meta.json cache-control=%q", cc)
	}
	doc := decodeBody(t, data)
	if doc["ok"] != true || doc["generated_at"] != "2026-12-27T01:02:03Z" {
		t.Fatalf("meta.json body=%s", data)
	}
	apps := doc["apps"].(map[string]any)
	if len(apps) != 2 {
		t.Fatalf("meta.json apps=%v", apps)
	}
	for _, hidden := range []string{"com.example.draft", "com.example.beta", "com.example.gone"} {
		if _, ok := apps[hidden]; ok {
			t.Fatalf("meta.json leaked %s", hidden)
		}
	}
	multi := apps["com.example.multi"].(map[string]any)
	if multi["name"] != "Multi Ten" || multi["description"] != "latest description" ||
		multi["publisher"] != "Publisher A" || multi["type"] != "game" ||
		multi["icon_url"] != "https://store.example/icon.png" ||
		multi["updated_at"] != "2026-12-22T10:00:00Z" {
		t.Fatalf("meta.json multi=%v", multi)
	}
	cats := multi["categories"].([]any)
	if len(cats) != 3 || cats[0] != "alpha" || cats[1] != "beta-cat" || cats[2] != "gamma" {
		t.Fatalf("meta.json multi categories=%v", cats)
	}
	theme := apps["com.example.theme"].(map[string]any)
	if theme["type"] != "theme" || theme["publisher"] != "Theme Studio" || theme["updated_at"] != "2026-12-23T10:00:00Z" {
		t.Fatalf("meta.json theme=%v", theme)
	}
	if _, ok := theme["icon_url"]; ok {
		t.Fatalf("meta.json theme should omit empty icon_url: %v", theme)
	}
	if tcats, ok := theme["categories"].([]any); !ok || len(tcats) != 2 || tcats[0] != "game" || tcats[1] != "puzzle" {
		t.Fatalf("meta.json theme categories=%v", theme["categories"])
	}

	// Deterministic bytes and conditional requests.
	resp2, data2 := e.do(http.MethodGet, "/api/v1/marketplace/meta.json", "", nil, "")
	if resp2.Header.Get("ETag") != etag || string(data2) != string(data) {
		t.Fatalf("meta.json not deterministic: %q vs %q", resp2.Header.Get("ETag"), etag)
	}
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/api/v1/marketplace/meta.json", nil)
	req.Header.Set("If-None-Match", etag)
	condResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	condBody, _ := io.ReadAll(condResp.Body)
	condResp.Body.Close()
	if condResp.StatusCode != http.StatusNotModified || len(condBody) != 0 {
		t.Fatalf("meta.json conditional status=%d len=%d", condResp.StatusCode, len(condBody))
	}
	headResp, headBody := e.do(http.MethodHead, "/api/v1/marketplace/meta.json", "", nil, "")
	if headResp.StatusCode != http.StatusOK || len(headBody) != 0 || headResp.Header.Get("ETag") != etag {
		t.Fatalf("meta.json HEAD status=%d len=%d etag=%q", headResp.StatusCode, len(headBody), headResp.Header.Get("ETag"))
	}
}
