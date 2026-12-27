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
	if _, err := db.ExecContext(ctx, `TRUNCATE packages RESTART IDENTITY`); err != nil {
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
}
