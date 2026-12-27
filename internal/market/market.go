// Package market defines the marketplace package metadata model and its
// PostgreSQL / in-memory repositories.
package market

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	_ "github.com/lib/pq"
)

const (
	StatusDraft       = "draft"
	StatusPublished   = "published"
	StatusUnpublished = "unpublished"
)

// ErrNotFound is returned when a package does not exist.
var ErrNotFound = errors.New("package not found")

// Package is one marketplace package row.
type Package struct {
	ID            int64
	AppID         string
	Version       string
	Type          string
	SHA256        string
	SizeBytes     int64
	APIVersion    int
	Architecture  string
	MinAPI        int
	Name          string
	Description   string
	IconURL       string
	Manifest      json.RawMessage
	PublisherID   string
	PublisherName string
	Status        string
	StoragePath   string
	IconPath      string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	PublishedAt   *time.Time
}

// Repository is the metadata store interface.
type Repository interface {
	Ping(ctx context.Context) error
	Get(ctx context.Context, appID, version string) (*Package, error)
	// Insert inserts a new row; created=false when (app_id,version) already exists.
	Insert(ctx context.Context, p *Package) (bool, error)
	UpdateStatus(ctx context.Context, appID, version, status string, now time.Time) (*Package, error)
	List(ctx context.Context, publisherID string, all bool, status string) ([]Package, error)
	ListPublished(ctx context.Context) ([]Package, error)
	Close() error
}

// OpenDB opens and pings a PostgreSQL database.
func OpenDB(ctx context.Context, dsn string) (*sql.DB, error) {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// PostgresRepository implements Repository with PostgreSQL.
type PostgresRepository struct {
	db *sql.DB
}

// NewPostgresRepository wraps an open DB.
func NewPostgresRepository(db *sql.DB) *PostgresRepository { return &PostgresRepository{db: db} }

func (r *PostgresRepository) Close() error { return r.db.Close() }

func (r *PostgresRepository) Ping(ctx context.Context) error { return r.db.PingContext(ctx) }

const selectColumns = `id, app_id, version, type, sha256, size_bytes, api_version,
	architecture, min_api, name, description, icon_url, manifest, publisher_id,
	publisher_name, status, storage_path, icon_path, created_at, updated_at, published_at`

type scanner interface {
	Scan(dest ...any) error
}

func scanPackage(sc scanner) (*Package, error) {
	var p Package
	var manifest []byte
	err := sc.Scan(&p.ID, &p.AppID, &p.Version, &p.Type, &p.SHA256, &p.SizeBytes,
		&p.APIVersion, &p.Architecture, &p.MinAPI, &p.Name, &p.Description,
		&p.IconURL, &manifest, &p.PublisherID, &p.PublisherName, &p.Status,
		&p.StoragePath, &p.IconPath, &p.CreatedAt, &p.UpdatedAt, &p.PublishedAt)
	if err != nil {
		return nil, err
	}
	p.Manifest = append(json.RawMessage(nil), manifest...)
	return &p, nil
}

func (r *PostgresRepository) Get(ctx context.Context, appID, version string) (*Package, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+selectColumns+` FROM packages WHERE app_id=$1 AND version=$2`, appID, version)
	p, err := scanPackage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (r *PostgresRepository) Insert(ctx context.Context, p *Package) (bool, error) {
	manifest := string(p.Manifest)
	if manifest == "" {
		manifest = "{}"
	}
	row := r.db.QueryRowContext(ctx, `INSERT INTO packages
		(app_id, version, type, sha256, size_bytes, api_version, architecture,
		 min_api, name, description, icon_url, manifest, publisher_id,
		 publisher_name, status, storage_path, icon_path, created_at, updated_at, published_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,$14,$15,$16,$17,now(),now(),
		        CASE WHEN $15 = 'published' THEN now() ELSE NULL END)
		ON CONFLICT (app_id, version) DO NOTHING
		RETURNING id`,
		p.AppID, p.Version, orDefault(p.Type, "game"), p.SHA256, p.SizeBytes,
		p.APIVersion, p.Architecture, p.MinAPI, p.Name, p.Description,
		p.IconURL, manifest, p.PublisherID, p.PublisherName, orDefault(p.Status, StatusDraft),
		p.StoragePath, p.IconPath)
	var id int64
	if err := row.Scan(&id); errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	p.ID = id
	return true, nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func (r *PostgresRepository) UpdateStatus(ctx context.Context, appID, version, status string, now time.Time) (*Package, error) {
	row := r.db.QueryRowContext(ctx, `UPDATE packages
		SET status = $3,
		    updated_at = $4,
		    published_at = CASE WHEN $3 = 'published' THEN COALESCE(published_at, $4) ELSE published_at END
		WHERE app_id = $1 AND version = $2
		RETURNING `+selectColumns, appID, version, status, now)
	p, err := scanPackage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (r *PostgresRepository) List(ctx context.Context, publisherID string, all bool, status string) ([]Package, error) {
	query := `SELECT ` + selectColumns + ` FROM packages WHERE 1=1`
	var args []any
	add := func(clause string, val any) {
		args = append(args, val)
		query += fmt.Sprintf(clause, len(args))
	}
	if !all {
		add(" AND publisher_id=$%d", publisherID)
	}
	if status != "" {
		add(" AND status=$%d", status)
	}
	query += ` ORDER BY updated_at DESC, app_id ASC, version ASC`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Package, 0)
	for rows.Next() {
		p, err := scanPackage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) ListPublished(ctx context.Context) ([]Package, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+selectColumns+` FROM packages
		WHERE status='published' ORDER BY app_id ASC, version ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Package, 0)
	for rows.Next() {
		p, err := scanPackage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// MemoryRepository is an in-memory Repository for tests and local tooling.
type MemoryRepository struct {
	mu       sync.Mutex
	nextID   int64
	packages map[string]*Package
}

// NewMemoryRepository creates an empty in-memory repository.
func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{packages: make(map[string]*Package)}
}

func memKey(appID, version string) string { return appID + "\x00" + version }

func (m *MemoryRepository) Ping(context.Context) error { return nil }
func (m *MemoryRepository) Close() error               { return nil }

func clonePackage(p *Package) *Package {
	c := *p
	c.Manifest = append(json.RawMessage(nil), p.Manifest...)
	if p.PublishedAt != nil {
		t := *p.PublishedAt
		c.PublishedAt = &t
	}
	return &c
}

func (m *MemoryRepository) Get(_ context.Context, appID, version string) (*Package, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.packages[memKey(appID, version)]
	if !ok {
		return nil, ErrNotFound
	}
	return clonePackage(p), nil
}

func (m *MemoryRepository) Insert(_ context.Context, p *Package) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := memKey(p.AppID, p.Version)
	if _, ok := m.packages[k]; ok {
		return false, nil
	}
	m.nextID++
	now := time.Now().UTC()
	c := clonePackage(p)
	c.ID = m.nextID
	if c.Type == "" {
		c.Type = "game"
	}
	if c.Status == "" {
		c.Status = StatusDraft
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	if c.Status == StatusPublished && c.PublishedAt == nil {
		t := now
		c.PublishedAt = &t
	}
	m.packages[k] = c
	p.ID = c.ID
	return true, nil
}

func (m *MemoryRepository) UpdateStatus(_ context.Context, appID, version, status string, now time.Time) (*Package, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.packages[memKey(appID, version)]
	if !ok {
		return nil, ErrNotFound
	}
	p.Status = status
	p.UpdatedAt = now.UTC()
	if status == StatusPublished {
		if p.PublishedAt == nil {
			t := now.UTC()
			p.PublishedAt = &t
		}
	}
	return clonePackage(p), nil
}

func (m *MemoryRepository) List(_ context.Context, publisherID string, all bool, status string) ([]Package, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Package, 0)
	for _, p := range m.packages {
		if !all && p.PublisherID != publisherID {
			continue
		}
		if status != "" && p.Status != status {
			continue
		}
		out = append(out, *clonePackage(p))
	}
	sortPackages(out)
	return out, nil
}

func (m *MemoryRepository) ListPublished(ctx context.Context) ([]Package, error) {
	return m.List(ctx, "", true, StatusPublished)
}

func sortPackages(out []Package) {
	// updated_at desc then app_id/version asc (simple insertion sort is fine for tests)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			a, b := out[j-1], out[j]
			less := b.UpdatedAt.After(a.UpdatedAt) ||
				(b.UpdatedAt.Equal(a.UpdatedAt) && (b.AppID < a.AppID ||
					(b.AppID == a.AppID && b.Version < a.Version)))
			if !less {
				break
			}
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
}
