// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/catalog"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/market"
)

func uploadWithMetadata(t *testing.T, e *testEnv, token string, fields map[string]string) (*http.Response, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "game.gpk")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(fixtureBytes(t)); err != nil {
		t.Fatal(err)
	}
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return e.do(http.MethodPost, "/api/v1/marketplace/packages", token, &buf, mw.FormDataContentType())
}

func fetchCatalog(t *testing.T, e *testEnv, query string) *catalog.Catalog {
	t.Helper()
	resp, data := e.do(http.MethodGet, "/api/v1/marketplace/catalog.json"+query, "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog%s status=%d body=%s", query, resp.StatusCode, data)
	}
	cat, err := catalog.Verify(data, e.storePub)
	if err != nil {
		t.Fatalf("catalog%s verify: %v\n%s", query, err, data)
	}
	return cat
}

func TestReleaseChannelsAndCatalogs(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	other := e.token("pub-b", "publisher")
	admin := e.token("admin-1", "admin")
	e.uploadFixture(pub)

	// Draft: no catalog, not downloadable, channels empty.
	if cat := fetchCatalog(t, e, ""); len(cat.Items) != 0 {
		t.Fatalf("draft in prod catalog: %+v", cat.Items)
	}
	if cat := fetchCatalog(t, e, "?channel=beta"); len(cat.Items) != 0 {
		t.Fatalf("draft in beta catalog: %+v", cat.Items)
	}
	if resp, _ := e.do(http.MethodGet, "/packages/com.example.fixture/1.0.0/com.example.fixture-1.0.0.gpk", "", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("draft download status=%d", resp.StatusCode)
	}

	// Publish to beta only.
	resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/beta/publish", pub, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("beta publish status=%d body=%s", resp.StatusCode, data)
	}
	m := decodeBody(t, data)
	if m["status"] != "published" || m["channel"] != "beta" {
		t.Fatalf("beta publish body=%s", data)
	}
	if cat := fetchCatalog(t, e, ""); len(cat.Items) != 0 {
		t.Fatalf("beta-only package leaked into prod catalog: %+v", cat.Items)
	}
	beta := fetchCatalog(t, e, "?channel=beta")
	if len(beta.Items) != 1 || beta.Items[0].AppID != fixtureApp {
		t.Fatalf("beta catalog = %+v", beta.Items)
	}
	if dev := fetchCatalog(t, e, "?channel=dev"); len(dev.Items) != 0 {
		t.Fatalf("dev catalog = %+v", dev.Items)
	}
	// Public app detail and public package detail hide non-prod versions.
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/apps/"+fixtureApp, "", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("public app detail leaked beta version: %d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion, "", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("public package detail leaked beta draft: %d", resp.StatusCode)
	}
	// Owner detail lists channels; another publisher is forbidden.
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion, pub, nil, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), `"beta"`) {
		t.Fatalf("owner detail status=%d body=%s", resp.StatusCode, data)
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion, other, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("other publisher detail status=%d", resp.StatusCode)
	}
	// Active-channel package bytes are downloadable by URL.
	if resp, _ := e.do(http.MethodGet, "/packages/com.example.fixture/1.0.0/com.example.fixture-1.0.0.gpk", "", nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("beta package download status=%d", resp.StatusCode)
	}
	// Channels GET owner/admin only.
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels", pub, nil, "")
	if resp.StatusCode != http.StatusOK || decodeBody(t, data)["channels"].([]any)[0] != "beta" {
		t.Fatalf("channels GET status=%d body=%s", resp.StatusCode, data)
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels", other, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("other publisher channels status=%d", resp.StatusCode)
	}

	// Promote to prod: prod catalog now has it, beta still does.
	resp, data = e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/prod/publish", pub, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("prod publish status=%d body=%s", resp.StatusCode, data)
	}
	if prod := fetchCatalog(t, e, ""); len(prod.Items) != 1 || prod.Items[0].AppID != fixtureApp {
		t.Fatalf("prod catalog = %+v", prod.Items)
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/apps/"+fixtureApp, "", nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("prod app detail status=%d", resp.StatusCode)
	}

	// Demote beta: still published (prod remains), beta catalog empty.
	resp, data = e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/beta/unpublish", pub, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("beta unpublish status=%d body=%s", resp.StatusCode, data)
	}
	if m := decodeBody(t, data); m["status"] != "published" {
		t.Fatalf("status after beta demote = %v", m["status"])
	}
	if beta := fetchCatalog(t, e, "?channel=beta"); len(beta.Items) != 0 {
		t.Fatalf("beta catalog after demote = %+v", beta.Items)
	}
	// Legacy unpublish removes prod -> unpublished when no channels remain.
	resp, data = e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/unpublish", pub, nil, "")
	if resp.StatusCode != http.StatusOK || decodeBody(t, data)["status"] != "unpublished" {
		t.Fatalf("legacy unpublish status=%d body=%s", resp.StatusCode, data)
	}
	if prod := fetchCatalog(t, e, ""); len(prod.Items) != 0 {
		t.Fatalf("prod catalog after unpublish = %+v", prod.Items)
	}
	if resp, _ := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/prod/publish", other, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("other publisher channel publish status=%d", resp.StatusCode)
	}
	// Invalid channel, admin can publish, audit listing admin only.
	if resp, _ := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/nightly/publish", pub, nil, ""); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid channel status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/catalog.json?channel=nightly", "", nil, ""); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid catalog channel status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/dev/publish", admin, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("admin channel publish status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/admin/audit", pub, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("publisher audit list status=%d", resp.StatusCode)
	}
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/admin/audit?app_id="+fixtureApp, admin, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin audit status=%d", resp.StatusCode)
	}
	var auditDoc struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(data, &auditDoc); err != nil || len(auditDoc.Events) < 5 {
		t.Fatalf("audit events = %d err=%v body=%s", len(auditDoc.Events), err, data)
	}
	kinds := map[string]int{}
	for _, ev := range auditDoc.Events {
		kinds[ev["kind"].(string)]++
	}
	if kinds["channel_publish"] < 3 || kinds["channel_unpublish"] < 2 {
		t.Fatalf("audit kinds = %v", kinds)
	}
}

func TestReleaseMetadata(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	other := e.token("pub-b", "publisher")

	// Invalid metadata on upload is rejected before storing.
	if resp, data := uploadWithMetadata(t, e, pub, map[string]string{"categories": "Bad_Slug"}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid categories upload status=%d body=%s", resp.StatusCode, data)
	}
	if resp, data := uploadWithMetadata(t, e, pub, map[string]string{"release_notes": strings.Repeat("x", 4001)}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("oversized notes upload status=%d body=%s", resp.StatusCode, data)
	}
	// Valid upload with metadata.
	resp, data := uploadWithMetadata(t, e, pub, map[string]string{
		"release_notes": "  First release\nwith notes  ", "categories": "puzzle, arcade",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("metadata upload status=%d body=%s", resp.StatusCode, data)
	}
	if m := decodeBody(t, data); m["release_notes"] != "First release\nwith notes" {
		t.Fatalf("upload notes = %v", m["release_notes"])
	}
	// Duplicate upload keeps existing metadata.
	resp, _ = uploadWithMetadata(t, e, pub, map[string]string{"release_notes": "changed", "categories": "other"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("duplicate upload status=%d", resp.StatusCode)
	}
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion, pub, nil, "")
	if !strings.Contains(string(data), "First release") || strings.Contains(string(data), `"other"`) {
		t.Fatalf("duplicate upload overwrote metadata: %s", data)
	}
	// Publish and check metadata on public app detail.
	if resp, _ := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/publish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("publish failed")
	}
	resp, data = e.do(http.MethodGet, "/api/v1/marketplace/apps/"+fixtureApp, "", nil, "")
	if !strings.Contains(string(data), "First release") || !strings.Contains(string(data), `"puzzle"`) {
		t.Fatalf("public app detail missing metadata: %s", data)
	}
	// PUT metadata: validation + ownership + success.
	if resp, _ := e.do(http.MethodPut, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/metadata", other, strings.NewReader(`{"release_notes":"x"}`), "application/json"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("other publisher metadata status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/metadata", pub, strings.NewReader(`{"release_notes":"bad\u0007"}`), "application/json"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("control char metadata status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/metadata", pub, strings.NewReader(`{"categories":["a","a"]}`), "application/json"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("duplicate category status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/metadata", pub, strings.NewReader(`{"unknown":1}`), "application/json"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field metadata status=%d", resp.StatusCode)
	}
	resp, data = e.do(http.MethodPut, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/metadata", pub, strings.NewReader(`{"release_notes":"Updated","categories":["arcade","puzzle"]}`), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("metadata PUT status=%d body=%s", resp.StatusCode, data)
	}
	pkgDoc := decodeBody(t, data)["package"].(map[string]any)
	if pkgDoc["release_notes"] != "Updated" {
		t.Fatalf("metadata PUT body=%s", data)
	}
	// Metadata never enters catalog-v1.
	cat := fetchCatalog(t, e, "")
	raw, _ := json.Marshal(cat)
	if strings.Contains(string(raw), "Updated") || strings.Contains(string(raw), "release_notes") || strings.Contains(string(raw), "categories") {
		t.Fatalf("metadata leaked into catalog-v1")
	}
	// Channel validation helper parity.
	if !market.ValidChannel("prod") || market.ValidChannel("nightly") {
		t.Fatal("ValidChannel mismatch")
	}
}
