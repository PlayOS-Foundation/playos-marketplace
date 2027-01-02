// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/config"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/market"
)

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 7), uint8(y * 5), 120, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{200, uint8(x * 3), uint8(y * 3), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func mediaBase() string { return "/api/v1/marketplace/apps/" + fixtureApp + "/media" }

func TestAppMediaUploadServeListDelete(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	other := e.token("pub-b", "publisher")
	admin := e.token("admin-1", "admin")
	e.uploadFixture(pub)

	png := testPNG(t, 64, 48)
	// unauthenticated / non-owner / unknown app are rejected
	if resp, _ := e.do(http.MethodPut, mediaBase()+"/shot-1.png", "", bytes.NewReader(png), "image/png"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon upload status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, mediaBase()+"/shot-1.png", other, bytes.NewReader(png), "image/png"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner upload status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodPut, "/api/v1/marketplace/apps/com.example.missing/media/shot-1.png", admin, bytes.NewReader(png), "image/png"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing app upload status=%d", resp.StatusCode)
	}

	// owner upload (PNG)
	resp, data := e.do(http.MethodPut, mediaBase()+"/shot-1.png", pub, bytes.NewReader(png), "image/png")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload status=%d body=%s", resp.StatusCode, data)
	}
	doc := decodeBody(t, data)
	if doc["ok"] != true || doc["app_id"] != fixtureApp || doc["name"] != "shot-1.png" ||
		doc["content_type"] != "image/png" || doc["width"] != float64(64) || doc["height"] != float64(48) {
		t.Fatalf("upload body=%s", data)
	}
	url, _ := doc["url"].(string)
	if url != "https://store.example/media/"+fixtureApp+"/shot-1.png" {
		t.Fatalf("upload url=%q", url)
	}
	sha, _ := doc["sha256"].(string)
	if len(sha) != 64 {
		t.Fatalf("upload sha256=%q", sha)
	}

	// admin upload (JPEG)
	jpg := testJPEG(t, 32, 32)
	resp, data = e.do(http.MethodPut, mediaBase()+"/level.jpg", admin, bytes.NewReader(jpg), "image/jpeg")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin jpeg upload status=%d body=%s", resp.StatusCode, data)
	}
	if decodeBody(t, data)["content_type"] != "image/jpeg" {
		t.Fatalf("jpeg upload body=%s", data)
	}

	// public serving: bytes, headers, ETag, HEAD, 304
	resp, data = e.do(http.MethodGet, "/media/"+fixtureApp+"/shot-1.png", "", nil, "")
	if resp.StatusCode != http.StatusOK || !bytes.Equal(data, png) {
		t.Fatalf("serve status=%d len=%d want=%d", resp.StatusCode, len(data), len(png))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("serve content-type=%q", ct)
	}
	etag := resp.Header.Get("ETag")
	if etag != `"`+sha+`"` {
		t.Fatalf("serve etag=%q want sha %s", etag, sha)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != mediaCacheControl {
		t.Fatalf("serve cache-control=%q", cc)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("serve missing nosniff")
	}
	resp, data = e.do(http.MethodHead, "/media/"+fixtureApp+"/shot-1.png", "", nil, "")
	if resp.StatusCode != http.StatusOK || len(data) != 0 {
		t.Fatalf("head status=%d len=%d", resp.StatusCode, len(data))
	}
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/media/"+fixtureApp+"/shot-1.png", nil)
	req.Header.Set("If-None-Match", etag)
	nr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	nr.Body.Close()
	if nr.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional GET status=%d", nr.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/media/"+fixtureApp+"/missing.png", "", nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing media status=%d", resp.StatusCode)
	}

	// list
	resp, data = e.do(http.MethodGet, mediaBase(), "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list status=%d body=%s", resp.StatusCode, data)
	}
	items := decodeBody(t, data)["media"].([]any)
	if len(items) != 2 {
		t.Fatalf("list items=%v", items)
	}
	first := items[0].(map[string]any)
	if first["name"] != "level.jpg" || first["width"] != float64(32) {
		t.Fatalf("list first=%v", first)
	}

	// overwrite changes the bytes/etag
	png2 := testPNG(t, 80, 60)
	resp, data = e.do(http.MethodPut, mediaBase()+"/shot-1.png", pub, bytes.NewReader(png2), "image/png")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overwrite status=%d body=%s", resp.StatusCode, data)
	}
	resp, data = e.do(http.MethodGet, "/media/"+fixtureApp+"/shot-1.png", "", nil, "")
	if resp.StatusCode != http.StatusOK || !bytes.Equal(data, png2) || resp.Header.Get("ETag") == etag {
		t.Fatalf("overwrite serve status=%d etag=%q old=%q", resp.StatusCode, resp.Header.Get("ETag"), etag)
	}

	// delete: owner or admin only; audit rows recorded
	if resp, _ := e.do(http.MethodDelete, mediaBase()+"/shot-1.png", other, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner delete status=%d", resp.StatusCode)
	}
	resp, data = e.do(http.MethodDelete, mediaBase()+"/shot-1.png", pub, nil, "")
	if resp.StatusCode != http.StatusOK || decodeBody(t, data)["removed"] != true {
		t.Fatalf("delete status=%d body=%s", resp.StatusCode, data)
	}
	if resp, _ := e.do(http.MethodDelete, mediaBase()+"/shot-1.png", pub, nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("second delete status=%d", resp.StatusCode)
	}
	if resp, _ := e.do(http.MethodGet, "/media/"+fixtureApp+"/shot-1.png", "", nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("deleted media serve status=%d", resp.StatusCode)
	}

	// audit log carries media_upload + media_delete and the kind filter accepts them
	for _, kind := range []string{market.AuditMediaUpload, market.AuditMediaDelete} {
		resp, data = e.do(http.MethodGet, "/api/v1/marketplace/admin/audit?app_id="+fixtureApp+"&kind="+kind, admin, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("audit kind=%s status=%d body=%s", kind, resp.StatusCode, data)
		}
		events := decodeBody(t, data)["events"].([]any)
		if len(events) == 0 {
			t.Fatalf("audit kind=%s no events", kind)
		}
		ev := events[0].(map[string]any)
		if ev["kind"] != kind || ev["app_id"] != fixtureApp || ev["detail"] == "" {
			t.Fatalf("audit kind=%s event=%v", kind, ev)
		}
	}
}

func TestAppMediaValidation(t *testing.T) {
	e := newTestEnv(t, func(c *config.Config) { c.MaxMediaBytes = 64 * 1024 })
	pub := e.token("pub-a", "publisher")
	e.uploadFixture(pub)
	png := testPNG(t, 64, 64)

	cases := []struct {
		name string
		path string
		body []byte
		code string
	}{
		{"bad name", mediaBase() + "/UPPER.png", png, "invalid_media"},
		{"bad extension", mediaBase() + "/shot.gif", png, "invalid_media"},
		{"not an image", mediaBase() + "/shot.png", []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>"), "invalid_media"},
		{"empty body", mediaBase() + "/shot.png", nil, "invalid_media"},
		{"extension mismatch", mediaBase() + "/shot.jpg", png, "invalid_media"},
		{"too small", mediaBase() + "/tiny.png", testPNG(t, 8, 8), "invalid_media"},
	}
	for _, tc := range cases {
		resp, data := e.do(http.MethodPut, tc.path, pub, bytes.NewReader(tc.body), "")
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(data), tc.code) {
			t.Fatalf("%s: status=%d body=%s", tc.name, resp.StatusCode, data)
		}
	}

	// path traversal in the name never reaches the handler (404 not_found)
	if resp, data := e.do(http.MethodPut, mediaBase()+"/..%2Fshot.png", pub, bytes.NewReader(png), "image/png"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("traversal: status=%d body=%s", resp.StatusCode, data)
	}

	big := bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, 20*1024) // ~80 KiB > 64 KiB cap
	resp, data := e.do(http.MethodPut, mediaBase()+"/big.png", pub, bytes.NewReader(big), "image/png")
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(data), "payload_too_large") {
		t.Fatalf("oversize: status=%d body=%s", resp.StatusCode, data)
	}

	// 16-file cap: the 17th new name is rejected, overwriting an existing one is fine
	for i := 1; i <= mediaMaxFilesPerApp; i++ {
		name := "/cap-" + string(rune('a'+i-1)) + ".png"
		resp, data := e.do(http.MethodPut, mediaBase()+name, pub, bytes.NewReader(png), "image/png")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("cap upload %d status=%d body=%s", i, resp.StatusCode, data)
		}
	}
	resp, data = e.do(http.MethodPut, mediaBase()+"/cap-extra.png", pub, bytes.NewReader(png), "image/png")
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(data), "media_limit") {
		t.Fatalf("cap overflow: status=%d body=%s", resp.StatusCode, data)
	}
	resp, data = e.do(http.MethodPut, mediaBase()+"/cap-a.png", pub, bytes.NewReader(png), "image/png")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cap overwrite: status=%d body=%s", resp.StatusCode, data)
	}

	// wrong method on the media item
	if resp, _ := e.do(http.MethodPost, mediaBase()+"/cap-a.png", pub, bytes.NewReader(png), "image/png"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST media status=%d", resp.StatusCode)
	}
}

func TestPreLaunchGatesMediaData(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/media/com.playos.sample-jungle-cave/01-title.png", nil)
	if got := preLaunchPathKind(req); got != preLaunchPathData {
		t.Fatalf("prelaunch media kind=%d want data", got)
	}
}

// The package icon is small and its bytes can change at the same
// /packages/<app>/<version>/icon.png URL after a re-publish: the response
// carries a content ETag with Cache-Control: no-cache and answers 304.
func TestPackageIconRevalidates(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	up := e.uploadFixture(pub)
	if resp, data := e.do(http.MethodPost, "/api/v1/marketplace/packages/"+fixtureApp+"/"+fixtureVersion+"/channels/prod/publish", pub, nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", resp.StatusCode, data)
	}
	_ = up
	resp, data := e.do(http.MethodGet, "/packages/"+fixtureApp+"/"+fixtureVersion+"/icon.png", "", nil, "")
	if resp.StatusCode != http.StatusOK || len(data) == 0 {
		t.Fatalf("icon GET status=%d len=%d", resp.StatusCode, len(data))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("icon content-type=%q", ct)
	}
	etag := resp.Header.Get("ETag")
	if len(etag) != 66 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		t.Fatalf("icon etag=%q", etag)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("icon cache-control=%q", cc)
	}
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/packages/"+fixtureApp+"/"+fixtureVersion+"/icon.png", nil)
	req.Header.Set("If-None-Match", etag)
	nr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	nr.Body.Close()
	if nr.StatusCode != http.StatusNotModified {
		t.Fatalf("icon conditional GET status=%d", nr.StatusCode)
	}
}
