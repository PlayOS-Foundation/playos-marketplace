// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestAuditListFiltersAndOffset(t *testing.T) {
	e := newTestEnv(t, nil)
	pub := e.token("pub-a", "publisher")
	admin := e.token("admin-1", "admin")
	e.uploadFixture(pub)

	// Build a deterministic audit trail: publish -> unpublish -> publish -> metadata -> app metadata.
	for _, step := range []struct {
		method, path, body string
	}{
		{http.MethodPost, "/api/v1/marketplace/packages/" + fixtureApp + "/" + fixtureVersion + "/channels/prod/publish", ""},
		{http.MethodPost, "/api/v1/marketplace/packages/" + fixtureApp + "/" + fixtureVersion + "/channels/prod/unpublish", ""},
		{http.MethodPost, "/api/v1/marketplace/packages/" + fixtureApp + "/" + fixtureVersion + "/channels/prod/publish", ""},
		{http.MethodPut, "/api/v1/marketplace/packages/" + fixtureApp + "/" + fixtureVersion + "/metadata", `{"release_notes":"notes","categories":["arcade"]}`},
		{http.MethodPut, "/api/v1/marketplace/apps/" + fixtureApp + "/meta", `{"license":"MIT"}`},
	} {
		var body *strings.Reader
		if step.body != "" {
			body = strings.NewReader(step.body)
		} else {
			body = strings.NewReader("")
		}
		resp, data := e.do(step.method, step.path, pub, body, "application/json")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s status=%d body=%s", step.method, step.path, resp.StatusCode, data)
		}
	}

	getEvents := func(query string) []map[string]any {
		t.Helper()
		resp, data := e.do(http.MethodGet, "/api/v1/marketplace/admin/audit"+query, admin, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("audit%s status=%d body=%s", query, resp.StatusCode, data)
		}
		raw, _ := decodeBody(t, data)["events"].([]any)
		out := make([]map[string]any, 0, len(raw))
		for _, item := range raw {
			out = append(out, item.(map[string]any))
		}
		return out
	}

	all := getEvents("")
	if len(all) != 5 {
		t.Fatalf("audit events=%d want 5: %v", len(all), all)
	}
	kinds := make([]string, 0, len(all))
	for _, ev := range all {
		kinds = append(kinds, ev["kind"].(string))
		if ev["actor_sub"] != "pub-a" {
			t.Fatalf("unexpected actor_sub: %v", ev)
		}
	}
	wantKinds := []string{"app_metadata_update", "metadata_update", "channel_publish", "channel_unpublish", "channel_publish"}
	for i, want := range wantKinds {
		if kinds[i] != want {
			t.Fatalf("audit order[%d]=%s want %s (all=%v)", i, kinds[i], want, kinds)
		}
	}

	if evs := getEvents("?kind=app_metadata_update"); len(evs) != 1 || evs[0]["kind"] != "app_metadata_update" {
		t.Fatalf("kind filter app_metadata_update: %v", evs)
	}
	if evs := getEvents("?kind=metadata_update"); len(evs) != 1 || evs[0]["kind"] != "metadata_update" {
		t.Fatalf("kind filter metadata_update: %v", evs)
	}
	if evs := getEvents("?kind=channel_publish"); len(evs) != 2 {
		t.Fatalf("kind filter channel_publish: %v", evs)
	}
	if evs := getEvents("?kind=channel_unpublish&actor_sub=pub-a"); len(evs) != 1 {
		t.Fatalf("kind+actor filter: %v", evs)
	}
	if evs := getEvents("?actor_sub=someone-else"); len(evs) != 0 {
		t.Fatalf("actor filter other: %v", evs)
	}
	page := getEvents("?limit=2&offset=2")
	if len(page) != 2 || page[0]["kind"] != "channel_publish" || page[1]["kind"] != "channel_unpublish" {
		t.Fatalf("limit/offset page: %v", page)
	}
	if evs := getEvents("?offset=50"); len(evs) != 0 {
		t.Fatalf("offset past end: %v", evs)
	}
	if page := getEvents("?kind=channel_publish&limit=1&offset=1"); len(page) != 1 || page[0]["id"] != all[4]["id"] {
		t.Fatalf("kind+offset page: %v", page)
	}

	// Negative cases: admin only, validated query parameters.
	for _, q := range []string{"?kind=bogus", "?offset=-1", "?offset=abc", "?limit=0", "?limit=201"} {
		resp, data := e.do(http.MethodGet, "/api/v1/marketplace/admin/audit"+q, admin, nil, "")
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("audit%s status=%d want 400 body=%s", q, resp.StatusCode, data)
		}
		if code := decodeBody(t, data)["error"].(map[string]any)["code"]; code != "bad_request" {
			t.Fatalf("audit%s code=%v", q, code)
		}
	}
	if resp, _ := e.do(http.MethodGet, "/api/v1/marketplace/admin/audit?kind=channel_publish", pub, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("publisher audit list status=%d want 403", resp.StatusCode)
	}
}
