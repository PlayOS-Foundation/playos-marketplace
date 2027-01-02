// SPDX-License-Identifier: AGPL-3.0-only

// Package market defines the marketplace package metadata model and its
// PostgreSQL / in-memory repositories.
package market

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lib/pq"
)

const (
	StatusDraft       = "draft"
	StatusPublished   = "published"
	StatusUnpublished = "unpublished"
)

// Release channels (Sprint 126).
const (
	ChannelDev  = "dev"
	ChannelBeta = "beta"
	ChannelProd = "prod"
)

// Channels lists the fixed release channels in promotion order.
var Channels = []string{ChannelDev, ChannelBeta, ChannelProd}

// ValidChannel reports whether channel is a known release channel.
func ValidChannel(channel string) bool {
	for _, c := range Channels {
		if channel == c {
			return true
		}
	}
	return false
}

// Audit event kinds (Sprint 126).
const (
	AuditChannelPublish    = "channel_publish"
	AuditChannelUnpublish  = "channel_unpublish"
	AuditMetadataUpdate    = "metadata_update"
	AuditAppMetadataUpdate = "app_metadata_update"
	AuditFeaturedUpdate    = "featured_update"
	AuditMediaUpload       = "media_upload"
	AuditMediaDelete       = "media_delete"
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
	ReleaseNotes  string
	Categories    []string
	Channels      []string
}

// HasChannel reports whether the package is active in the given channel.
func (p *Package) HasChannel(channel string) bool {
	if p == nil {
		return false
	}
	for _, c := range p.Channels {
		if c == channel {
			return true
		}
	}
	return false
}

// AuditEvent is one marketplace channel/metadata audit row (Sprint 126).
type AuditEvent struct {
	ID        int64
	Kind      string
	AppID     string
	Version   string
	Channel   string
	ActorSub  string
	ActorName string
	Detail    string
	CreatedAt time.Time
}

// AuditQuery filters the marketplace audit log (Sprint 147: additive kind/actor/offset).
type AuditQuery struct {
	AppID    string
	Version  string
	Kind     string
	ActorSub string
	Limit    int
	Offset   int
}

// AppMetadata is the unsigned app-level storefront metadata (Sprint 145).
type AppMetadata struct {
	AppID           string
	LongDescription string
	Homepage        string
	License         string
	Screenshots     []string
	Publisher       string
	Categories      []string
	UpdatedAt       time.Time
}

// FeaturedEntry is one admin-curated featured list entry (Sprint 149).
type FeaturedEntry struct {
	AppID     string
	Position  int
	Blurb     string
	UpdatedAt time.Time
}

// DownloadKey identifies a package row for aggregate download counters (Sprint 149).
type DownloadKey struct {
	AppID   string
	Version string
}

// Delta is one marketplace delta row (Sprint 132).
type Delta struct {
	ID          int64
	AppID       string
	FromVersion string
	FromSHA256  string
	ToVersion   string
	ToSHA256    string
	Format      string
	SizeBytes   int64
	SHA256      string
	StoragePath string
	CreatedAt   time.Time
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
	// ListPublishedChannel lists packages active in a release channel.
	ListPublishedChannel(ctx context.Context, channel string) ([]Package, error)
	// SetChannel activates or deactivates a channel for a package, updates the
	// package status accordingly, and appends an audit row when state changes.
	SetChannel(ctx context.Context, appID, version, channel string, active bool, actorSub, actorName string, now time.Time) (*Package, error)
	ListChannels(ctx context.Context, appID, version string) ([]string, error)
	UpdateMetadata(ctx context.Context, appID, version, notes string, categories []string, actorSub, actorName string, now time.Time) (*Package, error)
	ListAudit(ctx context.Context, q AuditQuery) ([]AuditEvent, error)
	// InsertAudit appends a single audit row (Sprint 177 media events).
	InsertAudit(ctx context.Context, ev AuditEvent) error
	// App-level storefront metadata (Sprint 145).
	GetAppMetadata(ctx context.Context, appID string) (*AppMetadata, error)
	UpsertAppMetadata(ctx context.Context, m *AppMetadata, actorSub, actorName string, now time.Time) (*AppMetadata, error)
	ListAppMetadata(ctx context.Context) ([]AppMetadata, error)
	// Featured list and aggregate download stats (Sprint 149).
	ListFeatured(ctx context.Context) ([]FeaturedEntry, error)
	ReplaceFeatured(ctx context.Context, items []FeaturedEntry, actorSub, actorName string, now time.Time) ([]FeaturedEntry, error)
	IncrementDownload(ctx context.Context, appID, version string) error
	DownloadCount(ctx context.Context, appID, version string) (int64, error)
	DownloadCounts(ctx context.Context) (map[DownloadKey]int64, error)
	GetDelta(ctx context.Context, appID, fromVersion, toVersion string) (*Delta, error)
	InsertDelta(ctx context.Context, d *Delta) (bool, error)
	ListDeltas(ctx context.Context) ([]Delta, error)
	DeleteDelta(ctx context.Context, appID, fromVersion, toVersion string) error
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
	publisher_name, status, storage_path, icon_path, created_at, updated_at, published_at,
	release_notes, categories,
	COALESCE((SELECT array_agg(pc.channel ORDER BY pc.channel) FROM package_channels pc WHERE pc.package_id = packages.id), '{}'::text[])`

type scanner interface {
	Scan(dest ...any) error
}

func scanPackage(sc scanner) (*Package, error) {
	var p Package
	var manifest []byte
	var categories pq.StringArray
	var channels pq.StringArray
	err := sc.Scan(&p.ID, &p.AppID, &p.Version, &p.Type, &p.SHA256, &p.SizeBytes,
		&p.APIVersion, &p.Architecture, &p.MinAPI, &p.Name, &p.Description,
		&p.IconURL, &manifest, &p.PublisherID, &p.PublisherName, &p.Status,
		&p.StoragePath, &p.IconPath, &p.CreatedAt, &p.UpdatedAt, &p.PublishedAt,
		&p.ReleaseNotes, &categories, &channels)
	if err != nil {
		return nil, err
	}
	p.Manifest = append(json.RawMessage(nil), manifest...)
	p.Categories = append([]string{}, categories...)
	p.Channels = append([]string{}, channels...)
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
	cats := append([]string{}, p.Categories...)
	row := r.db.QueryRowContext(ctx, `INSERT INTO packages
		(app_id, version, type, sha256, size_bytes, api_version, architecture,
		 min_api, name, description, icon_url, manifest, publisher_id,
		 publisher_name, status, storage_path, icon_path, created_at, updated_at, published_at,
		 release_notes, categories)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,$14,$15,$16,$17,now(),now(),
		        CASE WHEN $15 = 'published' THEN now() ELSE NULL END, $18, $19)
		ON CONFLICT (app_id, version) DO NOTHING
		RETURNING id`,
		p.AppID, p.Version, orDefault(p.Type, "game"), p.SHA256, p.SizeBytes,
		p.APIVersion, p.Architecture, p.MinAPI, p.Name, p.Description,
		p.IconURL, manifest, p.PublisherID, p.PublisherName, orDefault(p.Status, StatusDraft),
		p.StoragePath, p.IconPath, p.ReleaseNotes, pq.Array(cats))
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
	// Legacy helper (S117 tests): publish/unpublish map to the prod channel.
	switch status {
	case StatusPublished:
		return r.SetChannel(ctx, appID, version, ChannelProd, true, "", "", now)
	case StatusUnpublished:
		return r.SetChannel(ctx, appID, version, ChannelProd, false, "", "", now)
	}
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
	return r.ListPublishedChannel(ctx, ChannelProd)
}

func (r *PostgresRepository) ListPublishedChannel(ctx context.Context, channel string) ([]Package, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+selectColumns+` FROM packages
		WHERE status='published' AND EXISTS (
			SELECT 1 FROM package_channels pc
			WHERE pc.package_id = packages.id AND pc.channel = $1)
		ORDER BY app_id ASC, version ASC`, channel)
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

func (r *PostgresRepository) ListChannels(ctx context.Context, appID, version string) ([]string, error) {
	var pkgID int64
	err := r.db.QueryRowContext(ctx, `SELECT id FROM packages WHERE app_id=$1 AND version=$2`, appID, version).Scan(&pkgID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT channel FROM package_channels WHERE package_id=$1 ORDER BY channel`, pkgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var ch string
		if err := rows.Scan(&ch); err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, rows.Err()
}

func insertAuditTx(ctx context.Context, tx *sql.Tx, kind, appID, version, channel, actorSub, actorName, detail string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO marketplace_audit
		(kind, app_id, version, channel, actor_sub, actor_name, detail, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		kind, appID, version, channel, actorSub, actorName, detail, now)
	return err
}

func (r *PostgresRepository) SetChannel(ctx context.Context, appID, version, channel string, active bool, actorSub, actorName string, now time.Time) (*Package, error) {
	if !ValidChannel(channel) {
		return nil, fmt.Errorf("invalid channel %q", channel)
	}
	now = now.UTC()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var pkgID int64
	var status string
	err = tx.QueryRowContext(ctx, `SELECT id, status FROM packages WHERE app_id=$1 AND version=$2 FOR UPDATE`, appID, version).Scan(&pkgID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	changed := false
	auditKind := AuditChannelPublish
	if active {
		res, err := tx.ExecContext(ctx, `INSERT INTO package_channels(package_id, channel, promoted_by, promoted_at)
			VALUES ($1,$2,$3,$4) ON CONFLICT (package_id, channel) DO NOTHING`, pkgID, channel, actorSub, now)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			changed = true
		}
		if status != StatusPublished {
			changed = true
		}
		if changed {
			if _, err := tx.ExecContext(ctx, `UPDATE packages
				SET status='published', updated_at=$2, published_at=COALESCE(published_at,$2)
				WHERE id=$1`, pkgID, now); err != nil {
				return nil, err
			}
		}
	} else {
		auditKind = AuditChannelUnpublish
		res, err := tx.ExecContext(ctx, `DELETE FROM package_channels WHERE package_id=$1 AND channel=$2`, pkgID, channel)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			changed = true
		}
		if changed {
			var remaining int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM package_channels WHERE package_id=$1`, pkgID).Scan(&remaining); err != nil {
				return nil, err
			}
			nextStatus := StatusUnpublished
			if remaining > 0 {
				nextStatus = StatusPublished
			}
			if _, err := tx.ExecContext(ctx, `UPDATE packages SET status=$2, updated_at=$3 WHERE id=$1`, pkgID, nextStatus, now); err != nil {
				return nil, err
			}
		}
	}
	if changed {
		if err := insertAuditTx(ctx, tx, auditKind, appID, version, channel, actorSub, actorName, "", now); err != nil {
			return nil, err
		}
	}
	row := tx.QueryRowContext(ctx, `SELECT `+selectColumns+` FROM packages WHERE id=$1`, pkgID)
	p, err := scanPackage(row)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return p, nil
}

func (r *PostgresRepository) UpdateMetadata(ctx context.Context, appID, version, notes string, categories []string, actorSub, actorName string, now time.Time) (*Package, error) {
	now = now.UTC()
	cats := append([]string{}, categories...)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var pkgID int64
	var curNotes string
	var curCats pq.StringArray
	err = tx.QueryRowContext(ctx, `SELECT id, release_notes, categories FROM packages WHERE app_id=$1 AND version=$2 FOR UPDATE`, appID, version).Scan(&pkgID, &curNotes, &curCats)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE packages SET release_notes=$2, categories=$3, updated_at=$4 WHERE id=$1`,
		pkgID, notes, pq.Array(cats), now); err != nil {
		return nil, err
	}
	if curNotes != notes || stringsJoin(curCats) != stringsJoin(cats) {
		if err := insertAuditTx(ctx, tx, AuditMetadataUpdate, appID, version, "", actorSub, actorName, "", now); err != nil {
			return nil, err
		}
	}
	row := tx.QueryRowContext(ctx, `SELECT `+selectColumns+` FROM packages WHERE id=$1`, pkgID)
	p, err := scanPackage(row)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return p, nil
}

func stringsJoin(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ","
		}
		out += p
	}
	return out
}

func (r *PostgresRepository) ListAudit(ctx context.Context, q AuditQuery) ([]AuditEvent, error) {
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}
	query := `SELECT id, kind, app_id, version, channel, actor_sub, actor_name, detail, created_at
		FROM marketplace_audit WHERE 1=1`
	args := []any{}
	if q.AppID != "" {
		args = append(args, q.AppID)
		query += fmt.Sprintf(" AND app_id=$%d", len(args))
	}
	if q.Version != "" {
		args = append(args, q.Version)
		query += fmt.Sprintf(" AND version=$%d", len(args))
	}
	if q.Kind != "" {
		args = append(args, q.Kind)
		query += fmt.Sprintf(" AND kind=$%d", len(args))
	}
	if q.ActorSub != "" {
		args = append(args, q.ActorSub)
		query += fmt.Sprintf(" AND actor_sub=$%d", len(args))
	}
	args = append(args, limit)
	limitArg := len(args)
	args = append(args, offset)
	query += fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT $%d OFFSET $%d", limitArg, len(args))
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuditEvent, 0)
	for rows.Next() {
		var ev AuditEvent
		if err := rows.Scan(&ev.ID, &ev.Kind, &ev.AppID, &ev.Version, &ev.Channel, &ev.ActorSub, &ev.ActorName, &ev.Detail, &ev.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// InsertAudit appends one audit row.
func (r *PostgresRepository) InsertAudit(ctx context.Context, ev AuditEvent) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO marketplace_audit
		(kind, app_id, version, channel, actor_sub, actor_name, detail, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		ev.Kind, ev.AppID, ev.Version, ev.Channel, ev.ActorSub, ev.ActorName, ev.Detail, ev.CreatedAt)
	return err
}

const appMetadataColumns = `app_id, long_description, homepage, license, screenshots, publisher, categories, updated_at`

func scanAppMetadata(sc scanner) (*AppMetadata, error) {
	var m AppMetadata
	var shots []byte
	var cats pq.StringArray
	if err := sc.Scan(&m.AppID, &m.LongDescription, &m.Homepage, &m.License, &shots, &m.Publisher, &cats, &m.UpdatedAt); err != nil {
		return nil, err
	}
	m.Screenshots = []string{}
	if len(shots) > 0 {
		if err := json.Unmarshal(shots, &m.Screenshots); err != nil {
			return nil, err
		}
	}
	m.Categories = append([]string{}, cats...)
	if m.Categories == nil {
		m.Categories = []string{}
	}
	return &m, nil
}

func (r *PostgresRepository) GetAppMetadata(ctx context.Context, appID string) (*AppMetadata, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+appMetadataColumns+` FROM app_metadata WHERE app_id=$1`, appID)
	m, err := scanAppMetadata(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (r *PostgresRepository) ListAppMetadata(ctx context.Context) ([]AppMetadata, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+appMetadataColumns+` FROM app_metadata ORDER BY app_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AppMetadata, 0)
	for rows.Next() {
		m, err := scanAppMetadata(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) UpsertAppMetadata(ctx context.Context, m *AppMetadata, actorSub, actorName string, now time.Time) (*AppMetadata, error) {
	now = now.UTC()
	shots := append([]string{}, m.Screenshots...)
	if shots == nil {
		shots = []string{}
	}
	cats := append([]string{}, m.Categories...)
	if cats == nil {
		cats = []string{}
	}
	raw, err := json.Marshal(shots)
	if err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var curLong, curHome, curLic, curPublisher string
	var curShotsRaw []byte
	var curCats pq.StringArray
	changed := true
	err = tx.QueryRowContext(ctx, `SELECT long_description, homepage, license, screenshots, publisher, categories FROM app_metadata WHERE app_id=$1 FOR UPDATE`, m.AppID).Scan(&curLong, &curHome, &curLic, &curShotsRaw, &curPublisher, &curCats)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		var curShots []string
		_ = json.Unmarshal(curShotsRaw, &curShots)
		changed = curLong != m.LongDescription || curHome != m.Homepage ||
			curLic != m.License || curPublisher != m.Publisher ||
			stringsJoin(curShots) != stringsJoin(shots) ||
			stringsJoin([]string(curCats)) != stringsJoin(cats)
	}
	row := tx.QueryRowContext(ctx, `INSERT INTO app_metadata
		(app_id, long_description, homepage, license, screenshots, publisher, categories, updated_at)
		VALUES ($1,$2,$3,$4,$5::jsonb,$6,$7,$8)
		ON CONFLICT (app_id) DO UPDATE SET
			long_description = EXCLUDED.long_description,
			homepage = EXCLUDED.homepage,
			license = EXCLUDED.license,
			screenshots = EXCLUDED.screenshots,
			publisher = EXCLUDED.publisher,
			categories = EXCLUDED.categories,
			updated_at = EXCLUDED.updated_at
		RETURNING `+appMetadataColumns,
		m.AppID, m.LongDescription, m.Homepage, m.License, string(raw), m.Publisher, pq.StringArray(cats), now)
	out, err := scanAppMetadata(row)
	if err != nil {
		return nil, err
	}
	if changed {
		if err := insertAuditTx(ctx, tx, AuditAppMetadataUpdate, m.AppID, "", "", actorSub, actorName, "", now); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

const featuredColumns = `app_id, position, blurb, updated_at`

func scanFeatured(sc scanner) (*FeaturedEntry, error) {
	var e FeaturedEntry
	if err := sc.Scan(&e.AppID, &e.Position, &e.Blurb, &e.UpdatedAt); err != nil {
		return nil, err
	}
	return &e, nil
}

func (r *PostgresRepository) ListFeatured(ctx context.Context) ([]FeaturedEntry, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+featuredColumns+` FROM store_featured ORDER BY position ASC, app_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]FeaturedEntry, 0)
	for rows.Next() {
		e, err := scanFeatured(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

func featuredEqual(a, b []FeaturedEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].AppID != b[i].AppID || a[i].Blurb != b[i].Blurb {
			return false
		}
	}
	return true
}

func featuredIDs(items []FeaturedEntry) string {
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.AppID)
	}
	return strings.Join(ids, ",")
}

func (r *PostgresRepository) ReplaceFeatured(ctx context.Context, items []FeaturedEntry, actorSub, actorName string, now time.Time) ([]FeaturedEntry, error) {
	now = now.UTC()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := func() ([]FeaturedEntry, error) {
		rows, err := tx.QueryContext(ctx, `SELECT `+featuredColumns+` FROM store_featured ORDER BY position ASC, app_id ASC`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]FeaturedEntry, 0)
		for rows.Next() {
			e, err := scanFeatured(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, *e)
		}
		return out, rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	next := make([]FeaturedEntry, len(items))
	for i, it := range items {
		next[i] = FeaturedEntry{AppID: it.AppID, Position: i, Blurb: it.Blurb, UpdatedAt: now}
	}
	if !featuredEqual(current, next) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM store_featured`); err != nil {
			return nil, err
		}
		for _, it := range next {
			if _, err := tx.ExecContext(ctx, `INSERT INTO store_featured (app_id, position, blurb, updated_at) VALUES ($1,$2,$3,$4)`,
				it.AppID, it.Position, it.Blurb, now); err != nil {
				return nil, err
			}
		}
		if err := insertAuditTx(ctx, tx, AuditFeaturedUpdate, "", "", "", actorSub, actorName, featuredIDs(next), now); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return next, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return current, nil
}

func (r *PostgresRepository) IncrementDownload(ctx context.Context, appID, version string) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO package_downloads (app_id, version, downloads, updated_at)
		VALUES ($1,$2,1,now())
		ON CONFLICT (app_id, version) DO UPDATE SET
			downloads = package_downloads.downloads + 1,
			updated_at = now()`, appID, version)
	return err
}

func (r *PostgresRepository) DownloadCount(ctx context.Context, appID, version string) (int64, error) {
	var n int64
	err := r.db.QueryRowContext(ctx, `SELECT downloads FROM package_downloads WHERE app_id=$1 AND version=$2`, appID, version).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (r *PostgresRepository) DownloadCounts(ctx context.Context) (map[DownloadKey]int64, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT app_id, version, downloads FROM package_downloads`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[DownloadKey]int64)
	for rows.Next() {
		var k DownloadKey
		var n int64
		if err := rows.Scan(&k.AppID, &k.Version, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

const deltaColumns = `id, app_id, from_version, from_sha256, to_version, to_sha256,
	format, size_bytes, sha256, storage_path, created_at`

func scanDelta(sc scanner) (*Delta, error) {
	var d Delta
	err := sc.Scan(&d.ID, &d.AppID, &d.FromVersion, &d.FromSHA256, &d.ToVersion,
		&d.ToSHA256, &d.Format, &d.SizeBytes, &d.SHA256, &d.StoragePath, &d.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (r *PostgresRepository) GetDelta(ctx context.Context, appID, fromVersion, toVersion string) (*Delta, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+deltaColumns+` FROM package_deltas
		WHERE app_id=$1 AND from_version=$2 AND to_version=$3`, appID, fromVersion, toVersion)
	d, err := scanDelta(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}

func (r *PostgresRepository) InsertDelta(ctx context.Context, d *Delta) (bool, error) {
	format := d.Format
	if format == "" {
		format = "gpd-1"
	}
	row := r.db.QueryRowContext(ctx, `INSERT INTO package_deltas
		(app_id, from_version, from_sha256, to_version, to_sha256, format,
		 size_bytes, sha256, storage_path, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,now())
		ON CONFLICT (app_id, from_version, to_version) DO NOTHING
		RETURNING id, created_at`,
		d.AppID, d.FromVersion, d.FromSHA256, d.ToVersion, d.ToSHA256, format,
		d.SizeBytes, d.SHA256, d.StoragePath)
	var id int64
	var created time.Time
	if err := row.Scan(&id, &created); errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	d.ID = id
	d.Format = format
	d.CreatedAt = created
	return true, nil
}

func (r *PostgresRepository) ListDeltas(ctx context.Context) ([]Delta, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+deltaColumns+` FROM package_deltas
		ORDER BY app_id ASC, to_version ASC, from_version ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Delta, 0)
	for rows.Next() {
		d, err := scanDelta(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) DeleteDelta(ctx context.Context, appID, fromVersion, toVersion string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM package_deltas
		WHERE app_id=$1 AND from_version=$2 AND to_version=$3`, appID, fromVersion, toVersion)
	return err
}

// MemoryRepository is an in-memory Repository for tests and local tooling.
type MemoryRepository struct {
	mu        sync.Mutex
	nextID    int64
	nextAudit int64
	packages  map[string]*Package
	deltas    map[string]*Delta
	audit     []AuditEvent
	metadata  map[string]*AppMetadata
	featured  []FeaturedEntry
	downloads map[DownloadKey]int64
}

// NewMemoryRepository creates an empty in-memory repository.
func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{packages: make(map[string]*Package),
		deltas:    make(map[string]*Delta),
		metadata:  make(map[string]*AppMetadata),
		downloads: make(map[DownloadKey]int64)}
}

func memKey(appID, version string) string { return appID + "\x00" + version }

func (m *MemoryRepository) Ping(context.Context) error { return nil }
func (m *MemoryRepository) Close() error               { return nil }

func clonePackage(p *Package) *Package {
	c := *p
	c.Manifest = append(json.RawMessage(nil), p.Manifest...)
	c.Categories = append([]string{}, p.Categories...)
	c.Channels = append([]string{}, p.Channels...)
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

func (m *MemoryRepository) UpdateStatus(ctx context.Context, appID, version, status string, now time.Time) (*Package, error) {
	switch status {
	case StatusPublished:
		return m.SetChannel(ctx, appID, version, ChannelProd, true, "", "", now)
	case StatusUnpublished:
		return m.SetChannel(ctx, appID, version, ChannelProd, false, "", "", now)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.packages[memKey(appID, version)]
	if !ok {
		return nil, ErrNotFound
	}
	p.Status = status
	p.UpdatedAt = now.UTC()
	return clonePackage(p), nil
}

func (m *MemoryRepository) SetChannel(_ context.Context, appID, version, channel string, active bool, actorSub, actorName string, now time.Time) (*Package, error) {
	if !ValidChannel(channel) {
		return nil, fmt.Errorf("invalid channel %q", channel)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.packages[memKey(appID, version)]
	if !ok {
		return nil, ErrNotFound
	}
	now = now.UTC()
	has := p.HasChannel(channel)
	changed := false
	auditKind := AuditChannelPublish
	if active {
		auditKind = AuditChannelPublish
		if !has {
			p.Channels = append(p.Channels, channel)
			sort.Strings(p.Channels)
			changed = true
		}
		if p.Status != StatusPublished {
			changed = true
		}
		p.Status = StatusPublished
		if p.PublishedAt == nil {
			t := now
			p.PublishedAt = &t
		}
	} else {
		auditKind = AuditChannelUnpublish
		if has {
			next := p.Channels[:0]
			for _, c := range p.Channels {
				if c != channel {
					next = append(next, c)
				}
			}
			p.Channels = next
			changed = true
		}
		if changed {
			if len(p.Channels) > 0 {
				p.Status = StatusPublished
			} else {
				p.Status = StatusUnpublished
			}
		}
	}
	if changed {
		p.UpdatedAt = now
		m.appendAuditLocked(AuditEvent{Kind: auditKind, AppID: appID, Version: version, Channel: channel, ActorSub: actorSub, ActorName: actorName, CreatedAt: now})
	}
	return clonePackage(p), nil
}

func (m *MemoryRepository) appendAuditLocked(ev AuditEvent) {
	m.nextAudit++
	ev.ID = m.nextAudit
	m.audit = append(m.audit, ev)
}

// InsertAudit appends one audit row.
func (m *MemoryRepository) InsertAudit(_ context.Context, ev AuditEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.appendAuditLocked(ev)
	return nil
}

func (m *MemoryRepository) ListPublishedChannel(_ context.Context, channel string) ([]Package, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Package, 0)
	for _, p := range m.packages {
		if p.Status == StatusPublished && p.HasChannel(channel) {
			out = append(out, *clonePackage(p))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AppID != out[j].AppID {
			return out[i].AppID < out[j].AppID
		}
		return out[i].Version < out[j].Version
	})
	return out, nil
}

func (m *MemoryRepository) ListChannels(_ context.Context, appID, version string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.packages[memKey(appID, version)]
	if !ok {
		return nil, ErrNotFound
	}
	return append([]string{}, p.Channels...), nil
}

func (m *MemoryRepository) UpdateMetadata(_ context.Context, appID, version, notes string, categories []string, actorSub, actorName string, now time.Time) (*Package, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.packages[memKey(appID, version)]
	if !ok {
		return nil, ErrNotFound
	}
	now = now.UTC()
	changed := p.ReleaseNotes != notes || stringsJoin(p.Categories) != stringsJoin(categories)
	p.ReleaseNotes = notes
	p.Categories = append([]string{}, categories...)
	if changed {
		p.UpdatedAt = now
		m.appendAuditLocked(AuditEvent{Kind: AuditMetadataUpdate, AppID: appID, Version: version, ActorSub: actorSub, ActorName: actorName, CreatedAt: now})
	}
	return clonePackage(p), nil
}

func (m *MemoryRepository) ListAudit(_ context.Context, q AuditQuery) ([]AuditEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}
	out := make([]AuditEvent, 0, limit)
	skipped := 0
	for i := len(m.audit) - 1; i >= 0 && len(out) < limit; i-- {
		ev := m.audit[i]
		if q.AppID != "" && ev.AppID != q.AppID {
			continue
		}
		if q.Version != "" && ev.Version != q.Version {
			continue
		}
		if q.Kind != "" && ev.Kind != q.Kind {
			continue
		}
		if q.ActorSub != "" && ev.ActorSub != q.ActorSub {
			continue
		}
		if skipped < offset {
			skipped++
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

func cloneAppMetadata(src *AppMetadata) *AppMetadata {
	c := *src
	c.Screenshots = append([]string{}, src.Screenshots...)
	if c.Screenshots == nil {
		c.Screenshots = []string{}
	}
	c.Categories = append([]string{}, src.Categories...)
	if c.Categories == nil {
		c.Categories = []string{}
	}
	return &c
}

func (m *MemoryRepository) GetAppMetadata(_ context.Context, appID string) (*AppMetadata, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.metadata[appID]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneAppMetadata(cur), nil
}

func (m *MemoryRepository) ListAppMetadata(_ context.Context) ([]AppMetadata, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]AppMetadata, 0, len(m.metadata))
	for _, meta := range m.metadata {
		out = append(out, *cloneAppMetadata(meta))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AppID < out[j].AppID })
	return out, nil
}

func (m *MemoryRepository) UpsertAppMetadata(_ context.Context, meta *AppMetadata, actorSub, actorName string, now time.Time) (*AppMetadata, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.metadata == nil {
		m.metadata = make(map[string]*AppMetadata)
	}
	now = now.UTC()
	shots := append([]string{}, meta.Screenshots...)
	if shots == nil {
		shots = []string{}
	}
	cats := append([]string{}, meta.Categories...)
	if cats == nil {
		cats = []string{}
	}
	changed := true
	if cur, ok := m.metadata[meta.AppID]; ok {
		changed = cur.LongDescription != meta.LongDescription || cur.Homepage != meta.Homepage ||
			cur.License != meta.License || cur.Publisher != meta.Publisher ||
			stringsJoin(cur.Screenshots) != stringsJoin(shots) ||
			stringsJoin(cur.Categories) != stringsJoin(cats)
	}
	stored := &AppMetadata{
		AppID: meta.AppID, LongDescription: meta.LongDescription, Homepage: meta.Homepage,
		License: meta.License, Screenshots: shots, Publisher: meta.Publisher,
		Categories: cats, UpdatedAt: now,
	}
	m.metadata[meta.AppID] = stored
	if changed {
		m.appendAuditLocked(AuditEvent{Kind: AuditAppMetadataUpdate, AppID: meta.AppID, ActorSub: actorSub, ActorName: actorName, CreatedAt: now})
	}
	return cloneAppMetadata(stored), nil
}

func cloneFeatured(src []FeaturedEntry) []FeaturedEntry {
	out := make([]FeaturedEntry, len(src))
	copy(out, src)
	return out
}

func (m *MemoryRepository) ListFeatured(_ context.Context) ([]FeaturedEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneFeatured(m.featured), nil
}

func (m *MemoryRepository) ReplaceFeatured(_ context.Context, items []FeaturedEntry, actorSub, actorName string, now time.Time) ([]FeaturedEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now = now.UTC()
	next := make([]FeaturedEntry, len(items))
	for i, it := range items {
		next[i] = FeaturedEntry{AppID: it.AppID, Position: i, Blurb: it.Blurb, UpdatedAt: now}
	}
	if !featuredEqual(m.featured, next) {
		m.featured = cloneFeatured(next)
		m.appendAuditLocked(AuditEvent{Kind: AuditFeaturedUpdate, ActorSub: actorSub, ActorName: actorName, Detail: featuredIDs(next), CreatedAt: now})
		return cloneFeatured(next), nil
	}
	return cloneFeatured(m.featured), nil
}

func (m *MemoryRepository) IncrementDownload(_ context.Context, appID, version string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.downloads[DownloadKey{AppID: appID, Version: version}]++
	return nil
}

func (m *MemoryRepository) DownloadCount(_ context.Context, appID, version string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.downloads[DownloadKey{AppID: appID, Version: version}], nil
}

func (m *MemoryRepository) DownloadCounts(_ context.Context) (map[DownloadKey]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[DownloadKey]int64, len(m.downloads))
	for k, v := range m.downloads {
		out[k] = v
	}
	return out, nil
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
	return m.ListPublishedChannel(ctx, ChannelProd)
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

func memDeltaKey(appID, fromVersion, toVersion string) string {
	return appID + "\x00" + fromVersion + "\x00" + toVersion
}

func cloneDelta(d *Delta) *Delta {
	c := *d
	return &c
}

func (m *MemoryRepository) GetDelta(_ context.Context, appID, fromVersion, toVersion string) (*Delta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deltas[memDeltaKey(appID, fromVersion, toVersion)]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneDelta(d), nil
}

func (m *MemoryRepository) InsertDelta(_ context.Context, d *Delta) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := memDeltaKey(d.AppID, d.FromVersion, d.ToVersion)
	if _, ok := m.deltas[k]; ok {
		return false, nil
	}
	m.nextID++
	c := cloneDelta(d)
	c.ID = m.nextID
	if c.Format == "" {
		c.Format = "gpd-1"
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	m.deltas[k] = c
	d.ID = c.ID
	d.Format = c.Format
	d.CreatedAt = c.CreatedAt
	return true, nil
}

func (m *MemoryRepository) ListDeltas(_ context.Context) ([]Delta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Delta, 0, len(m.deltas))
	for _, d := range m.deltas {
		out = append(out, *cloneDelta(d))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AppID != out[j].AppID {
			return out[i].AppID < out[j].AppID
		}
		if out[i].ToVersion != out[j].ToVersion {
			return out[i].ToVersion < out[j].ToVersion
		}
		return out[i].FromVersion < out[j].FromVersion
	})
	return out, nil
}

func (m *MemoryRepository) DeleteDelta(_ context.Context, appID, fromVersion, toVersion string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.deltas, memDeltaKey(appID, fromVersion, toVersion))
	return nil
}
