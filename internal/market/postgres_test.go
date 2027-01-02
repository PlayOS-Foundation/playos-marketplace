// SPDX-License-Identifier: AGPL-3.0-only

package market

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/market/migrations"
)

// TestPostgresRepository runs only when TEST_DATABASE_URL points at a scratch
// PostgreSQL database (CI stays dependency-free; local/dev compose uses Postgres).
func TestPostgresRepository(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL integration test")
	}
	ctx := context.Background()
	db, err := OpenDB(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := RunMigrations(ctx, db, migrations.Files); err != nil {
		t.Fatalf("first migrations run: %v", err)
	}
	if err := RunMigrations(ctx, db, migrations.Files); err != nil {
		t.Fatalf("second migrations run (idempotent): %v", err)
	}
	if _, err := db.ExecContext(ctx, `TRUNCATE packages, package_channels, package_deltas, app_metadata, store_featured, package_downloads, marketplace_audit RESTART IDENTITY`); err != nil {
		t.Fatal(err)
	}
	repo := NewPostgresRepository(db)
	defer repo.Close()
	if err := repo.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	p := &Package{
		AppID: "com.example.pg", Version: "1.0.0", Type: "game",
		SHA256:    "1111111111111111111111111111111111111111111111111111111111111111",
		SizeBytes: 42, APIVersion: 1, Architecture: "x86_64", MinAPI: 1,
		Name: "PG", Description: "postgres test", IconURL: "https://store.example/icon.png",
		Manifest:    json.RawMessage(`{"id":"com.example.pg","name":"PG"}`),
		PublisherID: "pub-a", PublisherName: "pub-a-name", Status: StatusDraft,
		StoragePath: "packages/com.example.pg/1.0.0/com.example.pg-1.0.0.gpk",
	}
	created, err := repo.Insert(ctx, p)
	if err != nil || !created || p.ID == 0 {
		t.Fatalf("insert: created=%v err=%v id=%d", created, err, p.ID)
	}
	created, err = repo.Insert(ctx, &Package{AppID: p.AppID, Version: p.Version})
	if err != nil || created {
		t.Fatalf("duplicate insert: created=%v err=%v", created, err)
	}
	got, err := repo.Get(ctx, p.AppID, p.Version)
	if err != nil || got.SHA256 != p.SHA256 || got.Name != "PG" || len(got.Manifest) == 0 {
		t.Fatalf("get: %+v err=%v", got, err)
	}
	now := time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC)
	published, err := repo.UpdateStatus(ctx, p.AppID, p.Version, StatusPublished, now)
	if err != nil || published.Status != StatusPublished || published.PublishedAt == nil {
		t.Fatalf("publish: %+v err=%v", published, err)
	}
	// Second package for ordering/list; publish both.
	p2 := *p
	p2.AppID = "com.example.alpha"
	p2.Version = "1.0.0"
	p2.SHA256 = "2222222222222222222222222222222222222222222222222222222222222222"
	p2.StoragePath = "packages/com.example.alpha/1.0.0/com.example.alpha-1.0.0.gpk"
	if created, err := repo.Insert(ctx, &p2); err != nil || !created {
		t.Fatalf("insert p2: %v %v", created, err)
	}
	if _, err := repo.UpdateStatus(ctx, p2.AppID, p2.Version, StatusPublished, now); err != nil {
		t.Fatal(err)
	}
	pub, err := repo.ListPublished(ctx)
	if err != nil || len(pub) != 2 || pub[0].AppID != "com.example.alpha" || pub[1].AppID != "com.example.pg" {
		t.Fatalf("list published: %+v err=%v", pub, err)
	}
	own, err := repo.List(ctx, "pub-a", false, StatusPublished)
	if err != nil || len(own) != 2 {
		t.Fatalf("list own: %d %v", len(own), err)
	}
	other, err := repo.List(ctx, "pub-b", false, "")
	if err != nil || len(other) != 0 {
		t.Fatalf("list other: %d %v", len(other), err)
	}
	all, err := repo.List(ctx, "pub-b", true, StatusDraft)
	if err != nil || len(all) != 0 {
		t.Fatalf("admin draft list: %d %v", len(all), err)
	}
	if _, err := repo.UpdateStatus(ctx, "missing", "1", StatusPublished, now); err != ErrNotFound {
		t.Fatalf("update missing: %v", err)
	}

	// Sprint 145: app-level metadata + app_metadata_update audit kind.
	if _, err := repo.GetAppMetadata(ctx, "com.example.none"); err != ErrNotFound {
		t.Fatalf("get missing app metadata: %v", err)
	}
	appMeta := &AppMetadata{
		AppID: "com.example.pg", LongDescription: "long text\nline two",
		Homepage: "https://playos.dev/", License: "MIT",
		Screenshots: []string{"https://media.example/a.png", "https://media.example/b.png"},
		Publisher:   "PG Studio", Categories: []string{"demo", "game"},
	}
	stored, err := repo.UpsertAppMetadata(ctx, appMeta, "pub-a", "pub-a-name", now)
	if err != nil || stored.AppID != appMeta.AppID || stored.LongDescription != appMeta.LongDescription ||
		len(stored.Screenshots) != 2 || !stored.UpdatedAt.Equal(now) ||
		stored.Publisher != "PG Studio" || len(stored.Categories) != 2 || stored.Categories[0] != "demo" {
		t.Fatalf("upsert app metadata: %+v err=%v", stored, err)
	}
	gotMeta, err := repo.GetAppMetadata(ctx, appMeta.AppID)
	if err != nil || gotMeta.Homepage != appMeta.Homepage || gotMeta.License != "MIT" || len(gotMeta.Screenshots) != 2 ||
		gotMeta.Publisher != "PG Studio" || len(gotMeta.Categories) != 2 || gotMeta.Categories[1] != "game" {
		t.Fatalf("get app metadata: %+v err=%v", gotMeta, err)
	}
	metaList, err := repo.ListAppMetadata(ctx)
	if err != nil || len(metaList) != 1 || metaList[0].AppID != appMeta.AppID {
		t.Fatalf("list app metadata: %+v err=%v", metaList, err)
	}
	countAppAudit := func() int {
		events, err := repo.ListAudit(ctx, AuditQuery{AppID: appMeta.AppID, Limit: 50})
		if err != nil {
			t.Fatalf("list audit: %v", err)
		}
		n := 0
		for _, ev := range events {
			if ev.Kind != AuditAppMetadataUpdate {
				continue
			}
			if ev.Version != "" || ev.Channel != "" || ev.ActorSub != "pub-a" {
				t.Fatalf("app metadata audit event=%+v", ev)
			}
			n++
		}
		return n
	}
	if n := countAppAudit(); n != 1 {
		t.Fatalf("app metadata audit count=%d want 1", n)
	}
	// Identical content updates updated_at but appends no audit row.
	again, err := repo.UpsertAppMetadata(ctx, appMeta, "pub-a", "pub-a-name", now.Add(time.Hour))
	if err != nil || !again.UpdatedAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("re-upsert app metadata: %+v err=%v", again, err)
	}
	if n := countAppAudit(); n != 1 {
		t.Fatalf("idempotent app metadata audit count=%d want 1", n)
	}
	// Changed content appends one more audit row.
	appMeta.License = "Apache-2.0"
	if _, err := repo.UpsertAppMetadata(ctx, appMeta, "pub-a", "pub-a-name", now.Add(2*time.Hour)); err != nil {
		t.Fatalf("change app metadata: %v", err)
	}
	if n := countAppAudit(); n != 2 {
		t.Fatalf("changed app metadata audit count=%d want 2", n)
	}
	// Sprint 158: display publisher and app-level categories round-trip and diff-audit.
	appMeta.Publisher = "PG Studio Renamed"
	appMeta.Categories = []string{"sdk-sample"}
	renamed, err := repo.UpsertAppMetadata(ctx, appMeta, "pub-a", "pub-a-name", now.Add(3*time.Hour))
	if err != nil || renamed.Publisher != "PG Studio Renamed" || len(renamed.Categories) != 1 || renamed.Categories[0] != "sdk-sample" {
		t.Fatalf("update app metadata display fields: %+v err=%v", renamed, err)
	}
	if n := countAppAudit(); n != 3 {
		t.Fatalf("display-field app metadata audit count=%d want 3", n)
	}
	reloaded, err := repo.GetAppMetadata(ctx, appMeta.AppID)
	if err != nil || reloaded.Publisher != "PG Studio Renamed" || len(reloaded.Categories) != 1 || reloaded.Categories[0] != "sdk-sample" {
		t.Fatalf("reload app metadata display fields: %+v err=%v", reloaded, err)
	}
	// Audit filters/pagination (Sprint 147): kind, actor_sub, limit/offset.
	auditFiltered, err := repo.ListAudit(ctx, AuditQuery{AppID: appMeta.AppID, Kind: AuditAppMetadataUpdate, Limit: 1})
	if err != nil || len(auditFiltered) != 1 || auditFiltered[0].Kind != AuditAppMetadataUpdate {
		t.Fatalf("audit kind filter: %+v err=%v", auditFiltered, err)
	}
	auditPage, err := repo.ListAudit(ctx, AuditQuery{AppID: appMeta.AppID, Kind: AuditAppMetadataUpdate, Limit: 1, Offset: 1})
	if err != nil || len(auditPage) != 1 || auditPage[0].ID == auditFiltered[0].ID {
		t.Fatalf("audit offset page: %+v err=%v", auditPage, err)
	}
	auditByActor, err := repo.ListAudit(ctx, AuditQuery{AppID: appMeta.AppID, ActorSub: "pub-a", Limit: 10})
	if err != nil || len(auditByActor) < 2 {
		t.Fatalf("audit actor filter: %+v err=%v", auditByActor, err)
	}
	auditNoActor, err := repo.ListAudit(ctx, AuditQuery{AppID: appMeta.AppID, ActorSub: "nobody", Limit: 10})
	if err != nil || len(auditNoActor) != 0 {
		t.Fatalf("audit actor filter (other): %+v err=%v", auditNoActor, err)
	}
	// Sprint 149: featured list (audited on change) and download counters.
	nowF := now.Add(3 * time.Hour)
	featured, err := repo.ReplaceFeatured(ctx, []FeaturedEntry{{AppID: p.AppID, Blurb: "PG pick"}}, "admin-1", "admin", nowF)
	if err != nil || len(featured) != 1 || featured[0].Position != 0 || featured[0].Blurb != "PG pick" {
		t.Fatalf("replace featured: %+v err=%v", featured, err)
	}
	if _, err := repo.ReplaceFeatured(ctx, []FeaturedEntry{{AppID: p.AppID, Blurb: "PG pick"}}, "admin-1", "admin", nowF.Add(time.Hour)); err != nil {
		t.Fatalf("no-op replace featured: %v", err)
	}
	listed, err := repo.ListFeatured(ctx)
	if err != nil || len(listed) != 1 || listed[0].AppID != p.AppID {
		t.Fatalf("list featured: %+v err=%v", listed, err)
	}
	featuredAudit, err := repo.ListAudit(ctx, AuditQuery{Kind: AuditFeaturedUpdate, Limit: 10})
	if err != nil || len(featuredAudit) != 1 || featuredAudit[0].ActorSub != "admin-1" || featuredAudit[0].Detail != p.AppID {
		t.Fatalf("featured audit: %+v err=%v", featuredAudit, err)
	}
	if err := repo.IncrementDownload(ctx, p.AppID, p.Version); err != nil {
		t.Fatalf("increment download: %v", err)
	}
	if err := repo.IncrementDownload(ctx, p.AppID, p.Version); err != nil {
		t.Fatalf("second increment: %v", err)
	}
	if n, err := repo.DownloadCount(ctx, p.AppID, p.Version); err != nil || n != 2 {
		t.Fatalf("download count=%d err=%v", n, err)
	}
	if n, err := repo.DownloadCount(ctx, "missing", "1.0.0"); err != nil || n != 0 {
		t.Fatalf("missing download count=%d err=%v", n, err)
	}
	counts, err := repo.DownloadCounts(ctx)
	if err != nil || counts[DownloadKey{AppID: p.AppID, Version: p.Version}] != 2 {
		t.Fatalf("download counts=%v err=%v", counts, err)
	}
}
