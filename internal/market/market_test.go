package market

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"sort"
	"testing"
	"time"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/market/migrations"
)

func TestMemoryRepository(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()
	if err := repo.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	p := &Package{AppID: "com.example.a", Version: "1.0.0", Type: "game",
		SHA256: "aa", SizeBytes: 10, APIVersion: 1, Architecture: "x86_64", MinAPI: 1,
		Manifest: json.RawMessage(`{"id":"com.example.a"}`), PublisherID: "pub-a",
		Status: StatusDraft, StoragePath: "packages/com.example.a/1.0.0/com.example.a-1.0.0.gpk"}
	created, err := repo.Insert(ctx, p)
	if err != nil || !created || p.ID == 0 {
		t.Fatalf("insert: created=%v err=%v id=%d", created, err, p.ID)
	}
	created, err = repo.Insert(ctx, &Package{AppID: p.AppID, Version: p.Version})
	if err != nil || created {
		t.Fatalf("duplicate insert: created=%v err=%v", created, err)
	}
	got, err := repo.Get(ctx, p.AppID, p.Version)
	if err != nil || got.SHA256 != "aa" {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := repo.Get(ctx, "missing", "1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing get: %v", err)
	}
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	updated, err := repo.UpdateStatus(ctx, p.AppID, p.Version, StatusPublished, now)
	if err != nil || updated.Status != StatusPublished || updated.PublishedAt == nil {
		t.Fatalf("publish: %+v %v", updated, err)
	}
	if _, err := repo.UpdateStatus(ctx, "missing", "1", StatusPublished, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing: %v", err)
	}
	pub, err := repo.ListPublished(ctx)
	if err != nil || len(pub) != 1 || pub[0].Status != StatusPublished {
		t.Fatalf("list published: %+v %v", pub, err)
	}
	list, err := repo.List(ctx, "pub-a", false, StatusPublished)
	if err != nil || len(list) != 1 {
		t.Fatalf("list own: %+v %v", list, err)
	}
	if list, _ := repo.List(ctx, "pub-b", false, ""); len(list) != 0 {
		t.Fatalf("other publisher sees %d packages", len(list))
	}
	if list, _ := repo.List(ctx, "pub-b", true, ""); len(list) != 1 {
		t.Fatalf("admin sees %d packages", len(list))
	}
}

func TestMigrationsEmbedded(t *testing.T) {
	names, err := fs.ReadDir(migrations.Files, ".")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range names {
		if !e.IsDir() {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	if len(files) == 0 || files[0] != "0001_marketplace.sql" {
		t.Fatalf("unexpected migrations: %v", files)
	}
	body, err := fs.ReadFile(migrations.Files, "0001_marketplace.sql")
	if err != nil || !contains(string(body), "CREATE TABLE IF NOT EXISTS packages") {
		t.Fatalf("migration content: %v", err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
