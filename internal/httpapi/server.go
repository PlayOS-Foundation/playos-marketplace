// SPDX-License-Identifier: AGPL-3.0-only

// Package httpapi implements the hosted PlayOS marketplace HTTP API.
package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/auth"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/catalog"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/config"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/delta"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/gpk"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/keys"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/market"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/storage"
	webui "github.com/PlayOS-Foundation/playos-marketplace/web"
)

const serviceName = "marketplace"

// Authenticator is the token verification seam (satisfied by auth.Verifier).
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (auth.Identity, error)
}

// Server serves the marketplace API.
type Server struct {
	cfg   config.Config
	repo  market.Repository
	store *storage.FS
	auth  Authenticator
	now   func() time.Time

	mu              sync.Mutex
	catalogs        map[string]*catalogCache
	deltasBytes     []byte
	deltasCreatedAt string

	ogMu    sync.Mutex
	ogCache map[string]ogCacheEntry

	preLaunch *preLaunchGate
}

type catalogCache struct {
	bytes     []byte
	createdAt string
}

// NewServer wires the API handlers.
func NewServer(cfg config.Config, repo market.Repository, store *storage.FS, authenticator Authenticator) (*Server, error) {
	if repo == nil || store == nil || authenticator == nil {
		return nil, errors.New("repository, storage and authenticator are required")
	}
	srv := &Server{cfg: cfg, repo: repo, store: store, auth: authenticator,
		catalogs: make(map[string]*catalogCache), ogCache: make(map[string]ogCacheEntry), now: time.Now}
	if cfg.PreLaunch {
		srv.preLaunch = newPreLaunchGate(cfg.AuthSessionURL)
	}
	return srv, nil
}

// SetNow overrides the clock (tests).
func (s *Server) SetNow(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// Init generates the initial signed catalog from the database.
func (s *Server) Init(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.rebuildCatalogLocked(ctx); err != nil {
		return err
	}
	return s.rebuildDeltasLocked(ctx)
}

type apiError struct {
	status  int
	code    string
	message string
}

func (e *apiError) Error() string { return e.message }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"ok":    false,
		"error": map[string]string{"code": code, "message": message},
	})
}

func (s *Server) requireMethod(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	for _, m := range methods {
		if r.Method == m {
			return true
		}
	}
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	return false
}

// ServeHTTP routes the marketplace endpoints.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.preLaunch != nil && s.preLaunch.block(w, r) {
		return
	}
	path := r.URL.Path
	switch {
	case path == "/healthz":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handleHealth(w, r)
	case path == "/api/v1/marketplace/store":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handleStore(w, r)
	case path == "/api/v1/marketplace/catalog.json":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handleCatalog(w, r)
	case path == "/api/v1/marketplace/meta.json":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handleMetaJSON(w, r)
	case path == "/api/v1/marketplace/featured.json":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handleFeaturedJSON(w, r)
	case path == "/api/v1/marketplace/deltas.json":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handleDeltasIndex(w, r)
	case strings.HasPrefix(path, "/api/v1/marketplace/apps/"):
		rest := strings.TrimPrefix(path, "/api/v1/marketplace/apps/")
		parts := strings.Split(rest, "/")
		switch {
		case len(parts) == 1 && parts[0] != "":
			if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
				return
			}
			s.handleApp(w, r, parts[0])
		case len(parts) == 2 && parts[0] != "" && parts[1] == "meta":
			if !s.requireMethod(w, r, http.MethodPut) {
				return
			}
			s.handleAppMetadataUpdate(w, r, parts[0])
		case len(parts) == 2 && parts[0] != "" && parts[1] == "media":
			if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
				return
			}
			s.handleAppMediaList(w, r, parts[0])
		case len(parts) == 3 && parts[0] != "" && parts[1] == "media" && parts[2] != "":
			switch r.Method {
			case http.MethodPut:
				s.handleAppMediaUpload(w, r, parts[0], parts[2])
			case http.MethodDelete:
				s.handleAppMediaDelete(w, r, parts[0], parts[2])
			default:
				writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			}
		default:
			writeError(w, http.StatusNotFound, "not_found", "not found")
		}
	case path == "/api/v1/marketplace/admin/audit":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handleAuditList(w, r)
	case path == "/api/v1/marketplace/admin/featured":
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			s.handleAdminFeaturedGet(w, r)
		case http.MethodPut:
			s.handleAdminFeaturedPut(w, r)
		default:
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		}
	case path == "/api/v1/marketplace/packages":
		switch r.Method {
		case http.MethodPost:
			s.handleUpload(w, r)
		case http.MethodGet:
			s.handlePackagesList(w, r)
		default:
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		}
	case strings.HasPrefix(path, "/api/v1/marketplace/packages/"):
		rest := strings.TrimPrefix(path, "/api/v1/marketplace/packages/")
		parts := strings.Split(rest, "/")
		switch len(parts) {
		case 2:
			if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
				return
			}
			s.handlePackageDetail(w, r, parts[0], parts[1])
		case 3:
			switch parts[2] {
			case "publish":
				if !s.requireMethod(w, r, http.MethodPost) {
					return
				}
				s.handlePublish(w, r, parts[0], parts[1], true)
			case "unpublish":
				if !s.requireMethod(w, r, http.MethodPost) {
					return
				}
				s.handlePublish(w, r, parts[0], parts[1], false)
			case "deltas":
				if !s.requireMethod(w, r, http.MethodPost) {
					return
				}
				s.handleDeltaUpload(w, r, parts[0], parts[1])
			case "metadata":
				if !s.requireMethod(w, r, http.MethodPut) {
					return
				}
				s.handleMetadataUpdate(w, r, parts[0], parts[1])
			case "channels":
				if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
					return
				}
				s.handleChannelsGet(w, r, parts[0], parts[1])
			case "stats":
				if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
					return
				}
				s.handlePackageStats(w, r, parts[0], parts[1])
			default:
				writeError(w, http.StatusNotFound, "not_found", "not found")
			}
		case 5:
			if parts[2] != "channels" || (parts[4] != "publish" && parts[4] != "unpublish") {
				writeError(w, http.StatusNotFound, "not_found", "not found")
				return
			}
			if !s.requireMethod(w, r, http.MethodPost) {
				return
			}
			s.handleChannelPublish(w, r, parts[0], parts[1], parts[3], parts[4] == "publish")
		default:
			writeError(w, http.StatusNotFound, "not_found", "not found")
		}
	case strings.HasPrefix(path, "/media/"):
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		rest := strings.Split(strings.TrimPrefix(path, "/media/"), "/")
		if len(rest) != 2 || rest[0] == "" || rest[1] == "" {
			writeError(w, http.StatusNotFound, "not_found", "media not found")
			return
		}
		s.handleMediaDownload(w, r, rest[0], rest[1])
	case strings.HasPrefix(path, "/packages/"):
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		rest := strings.Split(strings.TrimPrefix(path, "/packages/"), "/")
		if len(rest) != 3 {
			writeError(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		s.handleDownload(w, r, rest[0], rest[1], rest[2])
	case strings.HasPrefix(path, "/deltas/"):
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		rest := strings.Split(strings.TrimPrefix(path, "/deltas/"), "/")
		if len(rest) != 4 {
			writeError(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		s.handleDeltaDownload(w, r, rest[0], rest[1], rest[2], rest[3])
	case path == "/" || path == "/index.html":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.servePortalPage(w, r, "index.html", http.StatusOK)
	case path == "/sw.js":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handleServiceWorker(w, r)
	case path == "/robots.txt":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handleRobots(w, r)
	case path == "/sitemap.xml":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handleSitemap(w, r)
	case path == "/app.html":
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handlePortalAppQuery(w, r)
	case strings.HasPrefix(path, "/app/"):
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		rest := strings.TrimSuffix(strings.TrimPrefix(path, "/app/"), "/")
		parts := strings.Split(rest, "/")
		switch {
		case rest != "" && len(parts) == 1:
			s.handlePortalApp(w, r, parts[0])
		case len(parts) == 2 && parts[0] != "" && parts[1] == "og.png":
			s.handlePortalOG(w, r, parts[0])
		default:
			s.servePortalPage(w, r, "notfound.html", http.StatusNotFound)
		}
	case strings.HasPrefix(path, "/assets/"):
		if !s.requireMethod(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		s.handlePortalAsset(w, r)
	default:
		writeError(w, http.StatusNotFound, "not_found", "not found")
	}
}

// portalAppIDValid matches the portal's client-side app id rule.
func portalAppIDValid(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !alnum {
			return false
		}
		if !alnum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

const portalCSPConnectBase = "connect-src 'self' https://auth.playos.dev;"

// injectPortalCSP appends the configured extra connect-src sources (local/LAN stacks)
// to the portal's Content-Security-Policy meta tag. The static HTML carries the
// production policy only, so no development origins are ever served by default.
func (s *Server) injectPortalCSP(body []byte) []byte {
	if len(s.cfg.PortalExtraConnectSrc) == 0 || !bytes.Contains(body, []byte(portalCSPConnectBase)) {
		return body
	}
	replacement := "connect-src 'self' https://auth.playos.dev " + strings.Join(s.cfg.PortalExtraConnectSrc, " ") + ";"
	return bytes.Replace(body, []byte(portalCSPConnectBase), []byte(replacement), 1)
}

func (s *Server) servePortalPage(w http.ResponseWriter, r *http.Request, name string, status int) {
	body, err := fs.ReadFile(webui.FS(), name)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	body = s.injectPortalCSP(body)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (s *Server) catalogHasApp(ctx context.Context, appID string) bool {
	s.mu.Lock()
	entry := s.catalogs[market.ChannelProd]
	if entry == nil || len(entry.bytes) == 0 {
		if err := s.rebuildCatalogLocked(ctx); err == nil {
			entry = s.catalogs[market.ChannelProd]
		}
	}
	var body []byte
	if entry != nil {
		body = append([]byte(nil), entry.bytes...)
	}
	s.mu.Unlock()
	if len(body) == 0 {
		return false
	}
	var doc struct {
		Items []struct {
			AppID string `json:"app_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return false
	}
	for _, it := range doc.Items {
		if it.AppID == appID {
			return true
		}
	}
	return false
}

func (s *Server) handlePortalAppQuery(w http.ResponseWriter, r *http.Request) {
	appID := r.URL.Query().Get("id")
	if !portalAppIDValid(appID) || !s.catalogHasApp(r.Context(), appID) {
		s.servePortalPage(w, r, "notfound.html", http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.Redirect(w, r, "/app/"+appID, http.StatusFound)
}

func (s *Server) handlePortalApp(w http.ResponseWriter, r *http.Request, appID string) {
	if !portalAppIDValid(appID) || !s.catalogHasApp(r.Context(), appID) {
		s.servePortalPage(w, r, "notfound.html", http.StatusNotFound)
		return
	}
	matching, err := s.appPublished(r.Context(), appID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if len(matching) == 0 {
		s.servePortalPage(w, r, "notfound.html", http.StatusNotFound)
		return
	}
	s.servePortalAppPage(w, r, appID, matching)
}

func portalAssetContentType(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".css"):
		return "text/css; charset=utf-8"
	case strings.HasSuffix(lower, ".js"):
		return "text/javascript; charset=utf-8"
	case strings.HasSuffix(lower, ".ttf"):
		return "font/ttf"
	case strings.HasSuffix(lower, ".woff2"):
		return "font/woff2"
	case strings.HasSuffix(lower, ".svg"):
		return "image/svg+xml"
	case strings.HasSuffix(lower, ".png"):
		return "image/png"
	case strings.HasSuffix(lower, ".txt"):
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func (s *Server) handlePortalAsset(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/assets/")
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") || strings.Contains(rel, "\\") || strings.Contains(rel, "//") {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	data, err := fs.ReadFile(webui.FS(), "assets/"+rel)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	w.Header().Set("Content-Type", portalAssetContentType(rel))
	if rel == "config.js" {
		w.Header().Set("Cache-Control", "no-cache")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.repo.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": serviceName})
}

func (s *Server) catalogURL() string {
	return s.cfg.PublicBaseURL + "/api/v1/marketplace/catalog.json"
}

func (s *Server) handleStore(w http.ResponseWriter, _ *http.Request) {
	out := map[string]any{
		"ok":                     true,
		"store_id":               s.cfg.StoreID,
		"name":                   s.cfg.StoreName,
		"public_key":             keys.PublicKeyBase64(s.cfg.StorePublicKey),
		"public_key_fingerprint": s.cfg.StoreKeyFingerprint,
		"catalog_url":            s.catalogURL(),
		"api_base":               s.cfg.PublicBaseURL + "/api/v1/marketplace",
		"status":                 "ok",
	}
	// Sprint 149: additive presentation fields, present only when configured.
	if s.cfg.StoreDescription != "" {
		out["description"] = s.cfg.StoreDescription
	}
	if s.cfg.StoreHomepage != "" {
		out["homepage"] = s.cfg.StoreHomepage
	}
	if s.cfg.StoreAccent != "" {
		out["accent"] = s.cfg.StoreAccent
	}
	if s.cfg.StoreLogoURL != "" {
		out["logo_url"] = s.cfg.StoreLogoURL
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	channel := strings.TrimSpace(r.URL.Query().Get("channel"))
	if channel == "" {
		channel = market.ChannelProd
	}
	if !market.ValidChannel(channel) {
		writeError(w, http.StatusBadRequest, "invalid_channel", "channel must be dev, beta or prod")
		return
	}
	s.mu.Lock()
	entry := s.catalogs[channel]
	if entry == nil || len(entry.bytes) == 0 {
		if err := s.rebuildCatalogLocked(r.Context()); err != nil {
			s.mu.Unlock()
			writeError(w, http.StatusInternalServerError, "internal", "catalog generation failed")
			return
		}
		entry = s.catalogs[channel]
	}
	if entry == nil {
		s.mu.Unlock()
		writeError(w, http.StatusInternalServerError, "internal", "catalog generation failed")
		return
	}
	body := append([]byte(nil), entry.bytes...)
	s.mu.Unlock()
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if inm := r.Header.Get("If-None-Match"); inm != "" && inm == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (s *Server) handleApp(w http.ResponseWriter, r *http.Request, appID string) {
	if !safeID(appID) {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	pkgs, err := s.repo.ListPublished(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	versions := make([]map[string]any, 0)
	var matching []market.Package
	for i := range pkgs {
		p := &pkgs[i]
		if p.AppID != appID {
			continue
		}
		matching = append(matching, *p)
		entry := map[string]any{
			"version":      p.Version,
			"type":         p.Type,
			"size":         p.SizeBytes,
			"sha256":       p.SHA256,
			"url":          s.packageURL(p),
			"min_api":      p.MinAPI,
			"published_at": publishedAt(p).UTC().Format(time.RFC3339),
		}
		if p.Name != "" {
			entry["name"] = p.Name
		}
		if p.Description != "" {
			entry["description"] = p.Description
		}
		if p.IconURL != "" {
			entry["icon_url"] = p.IconURL
		}
		if p.ReleaseNotes != "" {
			entry["release_notes"] = p.ReleaseNotes
		}
		if len(p.Categories) > 0 {
			entry["categories"] = p.Categories
		}
		if p.PublisherName != "" {
			entry["publisher_name"] = p.PublisherName
		}
		if len(p.Channels) > 0 {
			entry["channels"] = append([]string{}, p.Channels...)
		}
		if p.Architecture != "" {
			entry["architecture"] = p.Architecture
		}
		versions = append(versions, entry)
	}
	if len(versions) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	meta, err := s.repo.GetAppMetadata(r.Context(), appID)
	if err != nil && !errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if errors.Is(err, market.ErrNotFound) {
		meta = nil
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"app_id":   appID,
		"metadata": s.appMetadataView(matching, meta),
		"versions": versions,
	})
}

func publishedAt(p *market.Package) time.Time {
	if p.PublishedAt != nil {
		return *p.PublishedAt
	}
	return p.UpdatedAt
}

func (s *Server) packageURL(p *market.Package) string {
	return s.cfg.PublicBaseURL + "/" + p.StoragePath
}

func (s *Server) packageDTO(p *market.Package) map[string]any {
	m := map[string]any{
		"app_id":       p.AppID,
		"version":      p.Version,
		"type":         p.Type,
		"sha256":       p.SHA256,
		"size":         p.SizeBytes,
		"api_version":  p.APIVersion,
		"architecture": p.Architecture,
		"min_api":      p.MinAPI,
		"status":       p.Status,
		"publisher_id": p.PublisherID,
		"created_at":   p.CreatedAt.UTC().Format(time.RFC3339),
		"updated_at":   p.UpdatedAt.UTC().Format(time.RFC3339),
		"filename":     p.AppID + "-" + p.Version + ".gpk",
		"download_url": s.packageURL(p),
	}
	if p.Name != "" {
		m["name"] = p.Name
	}
	if p.Description != "" {
		m["description"] = p.Description
	}
	if p.IconURL != "" {
		m["icon_url"] = p.IconURL
	}
	if p.PublisherName != "" {
		m["publisher_name"] = p.PublisherName
	}
	if p.PublishedAt != nil {
		m["published_at"] = p.PublishedAt.UTC().Format(time.RFC3339)
	}
	channels := append([]string{}, p.Channels...)
	if channels == nil {
		channels = []string{}
	}
	m["channels"] = channels
	if p.ReleaseNotes != "" {
		m["release_notes"] = p.ReleaseNotes
	}
	if len(p.Categories) > 0 {
		m["categories"] = p.Categories
	}
	return m
}

func bearer(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if h == "" {
		return ""
	}
	parts := strings.SplitN(h, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func (s *Server) requireIdentity(w http.ResponseWriter, r *http.Request) (auth.Identity, bool) {
	tok := bearer(r)
	if tok == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
		return auth.Identity{}, false
	}
	id, err := s.auth.Authenticate(r.Context(), tok)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrForbidden):
			writeError(w, http.StatusForbidden, "forbidden_publisher",
				"publisher role required")
		case errors.Is(err, auth.ErrUnavailable):
			writeError(w, http.StatusServiceUnavailable, "unavailable", "token verification unavailable")
		default:
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired token")
		}
		return auth.Identity{}, false
	}
	return id, true
}

func (s *Server) handlePackagesList(w http.ResponseWriter, r *http.Request) {
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status != "" && status != market.StatusDraft && status != market.StatusPublished &&
		status != market.StatusUnpublished {
		writeError(w, http.StatusBadRequest, "bad_request", "status must be draft, published or unpublished")
		return
	}
	pkgs, err := s.repo.List(r.Context(), id.Subject, id.Admin, status)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	counts, err := s.repo.DownloadCounts(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	out := make([]map[string]any, 0, len(pkgs))
	for i := range pkgs {
		n := counts[market.DownloadKey{AppID: pkgs[i].AppID, Version: pkgs[i].Version}]
		out = append(out, s.packageDTOWithDownloads(&pkgs[i], &n))
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "packages": out})
}

func (s *Server) deltasURL() string {
	return s.cfg.PublicBaseURL + "/api/v1/marketplace/deltas.json"
}

func (s *Server) deltaMaxBases() int {
	if s.cfg.DeltaMaxBases > 0 {
		return s.cfg.DeltaMaxBases
	}
	return 3
}

func (s *Server) handleDeltasIndex(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if len(s.deltasBytes) == 0 {
		if err := s.rebuildDeltasLocked(r.Context()); err != nil {
			s.mu.Unlock()
			writeError(w, http.StatusInternalServerError, "internal", "delta index generation failed")
			return
		}
	}
	body := append([]byte(nil), s.deltasBytes...)
	s.mu.Unlock()
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if inm := r.Header.Get("If-None-Match"); inm != "" && inm == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (s *Server) rebuildDeltasLocked(ctx context.Context) error {
	allPkgs, err := s.repo.List(ctx, "", true, "")
	if err != nil {
		return err
	}
	pkgByKey := make(map[string]*market.Package, len(allPkgs))
	for i := range allPkgs {
		p := &allPkgs[i]
		pkgByKey[p.AppID+"\x00"+p.Version] = p
	}
	rows, err := s.repo.ListDeltas(ctx)
	if err != nil {
		return err
	}
	items := make([]delta.IndexItem, 0, len(rows))
	for _, d := range rows {
		tgt := pkgByKey[d.AppID+"\x00"+d.ToVersion]
		if tgt == nil || tgt.Status != market.StatusPublished || tgt.SHA256 != d.ToSHA256 {
			continue
		}
		base := pkgByKey[d.AppID+"\x00"+d.FromVersion]
		if base == nil || base.SHA256 != d.FromSHA256 {
			continue
		}
		format := d.Format
		if format == "" {
			format = "gpd-1"
		}
		items = append(items, delta.IndexItem{
			AppID:       d.AppID,
			FromVersion: d.FromVersion,
			FromSHA256:  d.FromSHA256,
			ToVersion:   d.ToVersion,
			ToSHA256:    d.ToSHA256,
			Format:      format,
			Size:        d.SizeBytes,
			SHA256:      d.SHA256,
			URL:         s.cfg.PublicBaseURL + "/" + d.StoragePath,
		})
	}
	generatedAt := catalog.Timestamp(s.now())
	body, err := delta.BuildSigned(s.cfg.StoreID, generatedAt, items, s.cfg.StoreKey)
	if err != nil {
		return err
	}
	s.deltasBytes = body
	s.deltasCreatedAt = generatedAt
	return nil
}

func (s *Server) handleDeltaUpload(w http.ResponseWriter, r *http.Request, appID, version string) {
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	ct := r.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "multipart/form-data" {
		writeError(w, http.StatusBadRequest, "bad_request", "expected multipart/form-data upload")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes+2*1024*1024)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
		return
	}
	tempPath := ""
	cleanup := func() {
		if tempPath != "" {
			_ = os.Remove(tempPath)
			tempPath = ""
		}
	}
	defer cleanup()
	found := false
	for {
		part, perr := mr.NextPart()
		if perr == io.EOF {
			break
		}
		if perr != nil {
			cleanup()
			if isTooLarge(perr) {
				writeError(w, http.StatusRequestEntityTooLarge, "delta_too_large", "delta upload exceeds size limit")
			} else {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
			}
			return
		}
		if part.FormName() == "file" {
			if found {
				_ = part.Close()
				cleanup()
				writeError(w, http.StatusBadRequest, "bad_request", "multiple file parts")
				return
			}
			found = true
			path, _, cerr := s.store.CopyFrom(part, s.cfg.MaxUploadBytes)
			_ = part.Close()
			if cerr != nil {
				cleanup()
				if isTooLarge(cerr) {
					writeError(w, http.StatusRequestEntityTooLarge, "delta_too_large", "delta upload exceeds size limit")
				} else {
					writeError(w, http.StatusInternalServerError, "internal", "upload staging failed")
				}
				return
			}
			tempPath = path
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(part, 64*1024))
			_ = part.Close()
		}
	}
	if !found || tempPath == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "missing file part")
		return
	}
	res, derr := delta.VerifyFile(tempPath, delta.Options{
		AllowedPublicKeys:    s.cfg.AllowedPublicKeys,
		MaxAPIVersion:        s.cfg.MaxAPIVersion,
		AllowedArchitectures: s.cfg.Architectures,
		MaxUploadBytes:       s.cfg.MaxUploadBytes,
	})
	if derr != nil {
		status := http.StatusUnprocessableEntity
		if derr.Code == "delta_too_large" {
			status = http.StatusRequestEntityTooLarge
		}
		writeError(w, status, derr.Code, derr.Message)
		return
	}
	if appID != res.Header.AppID || version != res.Header.TargetVersion {
		writeError(w, http.StatusUnprocessableEntity, "delta_target_mismatch", "delta target does not match package route")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := r.Context()
	tgt, err := s.repo.Get(ctx, appID, version)
	if errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "target package not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if !id.Admin && id.Subject != tgt.PublisherID {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "not the package owner")
		return
	}
	if tgt.SHA256 != res.Header.TargetSHA256 {
		writeError(w, http.StatusUnprocessableEntity, "delta_target_mismatch", "delta target sha256 does not match stored package")
		return
	}
	base, err := s.repo.Get(ctx, appID, res.Header.BaseVersion)
	if errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusUnprocessableEntity, "delta_base_missing", "base package not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if base.SHA256 != res.Header.BaseSHA256 {
		writeError(w, http.StatusUnprocessableEntity, "delta_base_missing", "delta base sha256 does not match stored package")
		return
	}
	if f, _, oerr := s.store.Open(base.StoragePath); oerr != nil {
		writeError(w, http.StatusUnprocessableEntity, "delta_base_missing", "base package blob missing")
		return
	} else {
		_ = f.Close()
	}
	if existing, gerr := s.repo.GetDelta(ctx, appID, res.Header.BaseVersion, res.Header.TargetVersion); gerr == nil {
		cleanup()
		if existing.SHA256 == res.SHA256 {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "app_id": existing.AppID,
				"from_version": existing.FromVersion,
				"to_version":   existing.ToVersion,
				"format":       existing.Format, "sha256": existing.SHA256,
				"size": existing.SizeBytes, "status": "stored", "duplicate": true,
				"download_url": s.deltaDownloadURL(existing),
			})
			return
		}
		writeError(w, http.StatusConflict, "delta_conflict", "a different delta already exists for this base/target")
		return
	} else if !errors.Is(gerr, market.ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	rel := fmt.Sprintf("deltas/%s/%s/%s/%s-%s-to-%s.gpd", appID,
		res.Header.BaseVersion, res.Header.TargetVersion,
		appID, res.Header.BaseVersion, res.Header.TargetVersion)
	if err := s.store.PutFile(rel, tempPath); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot store delta")
		return
	}
	tempPath = ""
	d := &market.Delta{
		AppID: appID, FromVersion: res.Header.BaseVersion,
		FromSHA256: res.Header.BaseSHA256,
		ToVersion:  res.Header.TargetVersion,
		ToSHA256:   res.Header.TargetSHA256,
		Format:     "gpd-1", SizeBytes: res.Size, SHA256: res.SHA256,
		StoragePath: rel,
	}
	created, ierr := s.repo.InsertDelta(ctx, d)
	if ierr != nil || !created {
		_ = s.store.Remove(rel)
		if ierr != nil {
			writeError(w, http.StatusInternalServerError, "internal", "cannot record delta")
			return
		}
		writeError(w, http.StatusConflict, "delta_conflict", "delta already exists")
		return
	}
	// Prune retained base versions for this target (keep newest configured count).
	if rows, lerr := s.repo.ListDeltas(ctx); lerr == nil {
		var same []market.Delta
		for _, row := range rows {
			if row.AppID == appID && row.ToVersion == version {
				same = append(same, row)
			}
		}
		if len(same) > s.deltaMaxBases() {
			sort.Slice(same, func(i, j int) bool { return same[i].CreatedAt.Before(same[j].CreatedAt) })
			for _, old := range same[:len(same)-s.deltaMaxBases()] {
				if old.FromVersion == d.FromVersion {
					continue
				}
				_ = s.repo.DeleteDelta(ctx, old.AppID, old.FromVersion, old.ToVersion)
				_ = s.store.Remove(old.StoragePath)
			}
		}
	}
	if err := s.rebuildDeltasLocked(ctx); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "delta index generation failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok": true, "app_id": d.AppID, "from_version": d.FromVersion,
		"to_version": d.ToVersion, "format": d.Format,
		"sha256": d.SHA256, "size": d.SizeBytes, "status": "stored",
		"duplicate": false, "download_url": s.deltaDownloadURL(d),
	})
}

func (s *Server) deltaDownloadURL(d *market.Delta) string {
	return fmt.Sprintf("%s/deltas/%s/%s/%s/%s-%s-to-%s.gpd",
		s.cfg.PublicBaseURL, d.AppID, d.FromVersion, d.ToVersion,
		d.AppID, d.FromVersion, d.ToVersion)
}

func (s *Server) handleDeltaDownload(w http.ResponseWriter, r *http.Request, appID, fromVersion, toVersion, filename string) {
	if !safeID(appID) || !safeVersion(fromVersion) || !safeVersion(toVersion) ||
		strings.Contains(filename, "/") || strings.Contains(filename, "..") {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	expected := fmt.Sprintf("%s-%s-to-%s.gpd", appID, fromVersion, toVersion)
	if filename != expected {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	d, err := s.repo.GetDelta(r.Context(), appID, fromVersion, toVersion)
	if errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	tgt, err := s.repo.Get(r.Context(), appID, toVersion)
	if errors.Is(err, market.ErrNotFound) || (err == nil && tgt.Status != market.StatusPublished) {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	f, info, err := s.store.Open(d.StoragePath)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("ETag", `"`+d.SHA256+`"`)
	http.ServeContent(w, r, filename, info.ModTime(), f)
}

func (s *Server) handlePackageDetail(w http.ResponseWriter, r *http.Request, appID, version string) {
	p, err := s.repo.Get(r.Context(), appID, version)
	if errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "package not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	var owner auth.Identity
	isOwner := false
	if p.Status != market.StatusPublished || !p.HasChannel(market.ChannelProd) {
		tok := bearer(r)
		if tok == "" {
			writeError(w, http.StatusNotFound, "not_found", "package not found")
			return
		}
		id, aerr := s.auth.Authenticate(r.Context(), tok)
		if aerr != nil {
			writeError(w, http.StatusNotFound, "not_found", "package not found")
			return
		}
		if !id.Admin && id.Subject != p.PublisherID {
			writeError(w, http.StatusForbidden, "forbidden_publisher", "not the package owner")
			return
		}
		owner, isOwner = id, true
	} else if tok := bearer(r); tok != "" {
		if id, aerr := s.auth.Authenticate(r.Context(), tok); aerr == nil && (id.Admin || id.Subject == p.PublisherID) {
			owner, isOwner = id, true
		}
	}
	var downloads *int64
	if isOwner && (owner.Admin || owner.Subject == p.PublisherID) {
		if n, derr := s.repo.DownloadCount(r.Context(), p.AppID, p.Version); derr == nil {
			downloads = &n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "package": s.packageDTOWithDownloads(p, downloads)})
}

func statusForGPK(code string) int {
	if code == "payload_too_large" {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusUnprocessableEntity
}

func isTooLarge(err error) bool {
	if errors.Is(err, storage.ErrTooLarge) {
		return true
	}
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	ct := r.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "multipart/form-data" {
		writeError(w, http.StatusBadRequest, "bad_request", "expected multipart/form-data upload")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes+2*1024*1024)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
		return
	}
	tempPath := ""
	cleanup := func() {
		if tempPath != "" {
			_ = os.Remove(tempPath)
			tempPath = ""
		}
	}
	defer cleanup()
	found := false
	releaseNotesRaw := ""
	categoriesRaw := ""
	categoriesSet := false
	for {
		part, perr := mr.NextPart()
		if perr == io.EOF {
			break
		}
		if perr != nil {
			cleanup()
			if isTooLarge(perr) {
				writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "upload exceeds size limit")
			} else {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
			}
			return
		}
		if part.FormName() == "file" {
			if found {
				_ = part.Close()
				cleanup()
				writeError(w, http.StatusBadRequest, "bad_request", "multiple file parts")
				return
			}
			found = true
			path, _, cerr := s.store.CopyFrom(part, s.cfg.MaxUploadBytes)
			_ = part.Close()
			if cerr != nil {
				cleanup()
				if isTooLarge(cerr) {
					writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "upload exceeds size limit")
				} else {
					writeError(w, http.StatusInternalServerError, "internal", "upload staging failed")
				}
				return
			}
			tempPath = path
		} else if part.FormName() == "release_notes" {
			data, rerr := io.ReadAll(io.LimitReader(part, 16*1024))
			_ = part.Close()
			if rerr != nil {
				cleanup()
				writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
				return
			}
			releaseNotesRaw = string(data)
		} else if part.FormName() == "categories" {
			data, rerr := io.ReadAll(io.LimitReader(part, 4096))
			_ = part.Close()
			if rerr != nil {
				cleanup()
				writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart body")
				return
			}
			categoriesRaw = string(data)
			categoriesSet = true
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(part, 64*1024))
			_ = part.Close()
		}
	}
	if !found || tempPath == "" {
		cleanup()
		writeError(w, http.StatusBadRequest, "bad_request", "missing file part")
		return
	}
	releaseNotes, okNotes := normalizeReleaseNotes(releaseNotesRaw)
	categories, okCats := normalizeCategories(parseCategoryCSV(categoriesRaw))
	if !okNotes || !okCats {
		cleanup()
		writeError(w, http.StatusBadRequest, "invalid_metadata", "invalid release notes or categories")
		return
	}
	if !categoriesSet && categoriesRaw == "" {
		categories = nil
	}

	res, gerr := gpk.VerifyFile(tempPath, gpk.Options{
		AllowedPublicKeys:    s.cfg.AllowedPublicKeys,
		MaxAPIVersion:        s.cfg.MaxAPIVersion,
		AllowedArchitectures: s.cfg.Architectures,
		MaxUploadBytes:       s.cfg.MaxUploadBytes,
	})
	if gerr != nil {
		cleanup()
		writeError(w, statusForGPK(gerr.Code), gerr.Code, gerr.Message)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := r.Context()
	existing, gerr2 := s.repo.Get(ctx, res.Header.AppID, res.Header.Version)
	if gerr2 == nil {
		if existing.SHA256 == res.SHA256 {
			cleanup()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":           true,
				"app_id":       existing.AppID,
				"version":      existing.Version,
				"type":         existing.Type,
				"sha256":       existing.SHA256,
				"size":         existing.SizeBytes,
				"status":       existing.Status,
				"duplicate":    true,
				"filename":     existing.AppID + "-" + existing.Version + ".gpk",
				"download_url": s.packageURL(existing),
			})
			return
		}
		cleanup()
		writeError(w, http.StatusConflict, "package_conflict", "a different package already exists for this app_id/version")
		return
	} else if !errors.Is(gerr2, market.ErrNotFound) {
		cleanup()
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}

	relGpk := fmt.Sprintf("packages/%s/%s/%s-%s.gpk", res.Header.AppID, res.Header.Version, res.Header.AppID, res.Header.Version)
	if err := s.store.PutFile(relGpk, tempPath); err != nil {
		cleanup()
		writeError(w, http.StatusInternalServerError, "internal", "cannot store package")
		return
	}
	tempPath = "" // consumed by rename
	relIcon := ""
	iconURL := ""
	if len(res.IconBytes) > 0 {
		relIcon = fmt.Sprintf("packages/%s/%s/icon.png", res.Header.AppID, res.Header.Version)
		if err := s.store.WriteFile(relIcon, res.IconBytes, 0o644); err != nil {
			_ = s.store.Remove(relGpk)
			writeError(w, http.StatusInternalServerError, "internal", "cannot store icon")
			return
		}
		iconURL = s.cfg.PublicBaseURL + "/" + relIcon
	}
	pkg := &market.Package{
		AppID:         res.Header.AppID,
		Version:       res.Header.Version,
		Type:          res.Header.Type,
		SHA256:        res.SHA256,
		SizeBytes:     res.Size,
		APIVersion:    res.Header.APIVersion,
		Architecture:  res.Header.Architecture,
		MinAPI:        res.Header.APIVersion,
		Name:          res.Manifest.Name,
		Description:   res.Manifest.Description,
		IconURL:       iconURL,
		Manifest:      json.RawMessage(append([]byte(nil), res.ManifestBytes...)),
		PublisherID:   id.Subject,
		PublisherName: id.Name,
		Status:        market.StatusDraft,
		StoragePath:   relGpk,
		IconPath:      relIcon,
		ReleaseNotes:  releaseNotes,
		Categories:    categories,
	}
	created, ierr := s.repo.Insert(ctx, pkg)
	if ierr != nil {
		_ = s.store.Remove(relGpk)
		if relIcon != "" {
			_ = s.store.Remove(relIcon)
		}
		writeError(w, http.StatusInternalServerError, "internal", "cannot record package")
		return
	}
	if !created {
		// A concurrent insert won; compare and respond accordingly.
		cur, cerr := s.repo.Get(ctx, res.Header.AppID, res.Header.Version)
		if cerr == nil && cur.SHA256 == res.SHA256 {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":           true,
				"app_id":       cur.AppID,
				"version":      cur.Version,
				"type":         cur.Type,
				"sha256":       cur.SHA256,
				"size":         cur.SizeBytes,
				"status":       cur.Status,
				"duplicate":    true,
				"filename":     cur.AppID + "-" + cur.Version + ".gpk",
				"download_url": s.packageURL(cur),
			})
			return
		}
		writeError(w, http.StatusConflict, "package_conflict", "a different package already exists for this app_id/version")
		return
	}
	resp := map[string]any{
		"ok":           true,
		"app_id":       pkg.AppID,
		"version":      pkg.Version,
		"type":         pkg.Type,
		"sha256":       pkg.SHA256,
		"size":         pkg.SizeBytes,
		"status":       pkg.Status,
		"duplicate":    false,
		"filename":     pkg.AppID + "-" + pkg.Version + ".gpk",
		"download_url": s.packageURL(pkg),
	}
	if pkg.ReleaseNotes != "" {
		resp["release_notes"] = pkg.ReleaseNotes
	}
	if len(pkg.Categories) > 0 {
		resp["categories"] = pkg.Categories
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handlePublish(w http.ResponseWriter, r *http.Request, appID, version string, publish bool) {
	// Legacy S117 endpoint: publish/unpublish the prod channel.
	s.handleChannelPublish(w, r, appID, version, market.ChannelProd, publish)
}

func (s *Server) channelCatalogURL(channel string) string {
	if channel == market.ChannelProd {
		return s.catalogURL()
	}
	return s.catalogURL() + "?channel=" + channel
}

func (s *Server) handleChannelPublish(w http.ResponseWriter, r *http.Request, appID, version, channel string, publish bool) {
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	if !market.ValidChannel(channel) {
		writeError(w, http.StatusBadRequest, "invalid_channel", "channel must be dev, beta or prod")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := r.Context()
	pkg, err := s.repo.Get(ctx, appID, version)
	if errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "package not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if !id.Admin && id.Subject != pkg.PublisherID {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "not the package owner")
		return
	}
	updated, err := s.repo.SetChannel(ctx, appID, version, channel, publish, id.Subject, id.Name, s.now().UTC())
	if err != nil {
		if errors.Is(err, market.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "package not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "cannot update package channel")
		return
	}
	if err := s.rebuildCatalogLocked(ctx); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "catalog generation failed")
		return
	}
	if err := s.rebuildDeltasLocked(ctx); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "delta index generation failed")
		return
	}
	resp := map[string]any{
		"ok":          true,
		"app_id":      updated.AppID,
		"version":     updated.Version,
		"status":      updated.Status,
		"channel":     channel,
		"channels":    updated.Channels,
		"catalog_url": s.channelCatalogURL(channel),
	}
	if publish {
		if entry := s.catalogs[channel]; entry != nil {
			resp["generated_at"] = entry.createdAt
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleChannelsGet(w http.ResponseWriter, r *http.Request, appID, version string) {
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	pkg, err := s.repo.Get(r.Context(), appID, version)
	if errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "package not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if !id.Admin && id.Subject != pkg.PublisherID {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "not the package owner")
		return
	}
	channels := append([]string{}, pkg.Channels...)
	if channels == nil {
		channels = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "app_id": pkg.AppID, "version": pkg.Version,
		"status": pkg.Status, "channels": channels,
	})
}

// ---------- Unsigned storefront metadata views (Sprint 145) ----------

type appMetadataResponse struct {
	Publisher       string   `json:"publisher"`
	Categories      []string `json:"categories"`
	LongDescription string   `json:"long_description,omitempty"`
	Homepage        string   `json:"homepage,omitempty"`
	License         string   `json:"license,omitempty"`
	Screenshots     []string `json:"screenshots,omitempty"`
	UpdatedAt       string   `json:"updated_at"`
}

type metaAppEntry struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Publisher   string   `json:"publisher"`
	Categories  []string `json:"categories"`
	UpdatedAt   string   `json:"updated_at"`
	IconURL     string   `json:"icon_url,omitempty"`
}

// compareVersions orders dot-separated version strings segment by segment,
// comparing all-numeric segments numerically, mirroring the portal's
// versionCompare helper (web/assets/portal.js).
func compareVersions(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) || ib < len(b) {
		ea := strings.IndexByte(a[ia:], '.')
		if ea == -1 {
			ea = len(a)
		} else {
			ea += ia
		}
		eb := strings.IndexByte(b[ib:], '.')
		if eb == -1 {
			eb = len(b)
		} else {
			eb += ib
		}
		sa, sb := a[ia:ea], b[ib:eb]
		if versionDigits(sa) && versionDigits(sb) {
			na, nb := versionTrimZeros(sa), versionTrimZeros(sb)
			if len(na) != len(nb) {
				if len(na) < len(nb) {
					return -1
				}
				return 1
			}
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
		} else {
			limit := len(sa)
			if len(sb) < limit {
				limit = len(sb)
			}
			if limit > 0 && sa[:limit] != sb[:limit] {
				if sa[:limit] < sb[:limit] {
					return -1
				}
				return 1
			}
			if len(sa) != len(sb) {
				if len(sa) < len(sb) {
					return -1
				}
				return 1
			}
		}
		if ea < len(a) {
			ia = ea + 1
		} else {
			ia = ea
		}
		if eb < len(b) {
			ib = eb + 1
		} else {
			ib = eb
		}
	}
	return 0
}

func versionDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func versionTrimZeros(s string) string {
	trimmed := strings.TrimLeft(s, "0")
	if trimmed == "" {
		return "0"
	}
	return trimmed
}

func latestVersion(pkgs []market.Package) *market.Package {
	var best *market.Package
	for i := range pkgs {
		if best == nil || compareVersions(pkgs[i].Version, best.Version) > 0 {
			best = &pkgs[i]
		}
	}
	return best
}

func unionCategories(pkgs []market.Package) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	for i := range pkgs {
		for _, c := range pkgs[i].Categories {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	sort.Strings(out)
	return out
}

func appPublisher(pkgs []market.Package, latest *market.Package) string {
	if latest != nil && latest.PublisherName != "" {
		return latest.PublisherName
	}
	for i := range pkgs {
		if pkgs[i].PublisherName != "" {
			return pkgs[i].PublisherName
		}
	}
	return ""
}

func appUpdatedAt(latest *market.Package, meta *market.AppMetadata) (time.Time, bool) {
	var ts time.Time
	if latest != nil {
		ts = latest.UpdatedAt
	}
	if meta != nil && (ts.IsZero() || meta.UpdatedAt.After(ts)) {
		ts = meta.UpdatedAt
	}
	return ts, !ts.IsZero()
}

func appDisplayPublisher(pkgs []market.Package, latest *market.Package, meta *market.AppMetadata) string {
	if meta != nil {
		if name := strings.TrimSpace(meta.Publisher); name != "" {
			return name
		}
	}
	return appPublisher(pkgs, latest)
}

func appCategories(pkgs []market.Package, meta *market.AppMetadata) []string {
	merged := unionCategories(pkgs)
	if meta == nil || len(meta.Categories) == 0 {
		return merged
	}
	seen := make(map[string]bool, len(merged)+len(meta.Categories))
	out := make([]string, 0, len(merged)+len(meta.Categories))
	for _, list := range [][]string{merged, meta.Categories} {
		for _, c := range list {
			if c == "" || seen[c] {
				continue
			}
			seen[c] = true
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Server) appMetadataView(pkgs []market.Package, meta *market.AppMetadata) appMetadataResponse {
	latest := latestVersion(pkgs)
	out := appMetadataResponse{
		Publisher:  appDisplayPublisher(pkgs, latest, meta),
		Categories: appCategories(pkgs, meta),
	}
	if ts, ok := appUpdatedAt(latest, meta); ok {
		out.UpdatedAt = ts.UTC().Format(time.RFC3339)
	} else {
		out.UpdatedAt = catalog.Timestamp(s.now())
	}
	if meta != nil {
		out.LongDescription = meta.LongDescription
		out.Homepage = meta.Homepage
		out.License = meta.License
		if len(meta.Screenshots) > 0 {
			out.Screenshots = append([]string{}, meta.Screenshots...)
		}
	}
	return out
}

func (s *Server) handleMetaJSON(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pkgs, err := s.repo.ListPublished(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	metas, err := s.repo.ListAppMetadata(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	metaByApp := make(map[string]*market.AppMetadata, len(metas))
	for i := range metas {
		metaByApp[metas[i].AppID] = &metas[i]
	}
	byApp := make(map[string][]market.Package)
	ids := make([]string, 0)
	for i := range pkgs {
		p := pkgs[i]
		if _, ok := byApp[p.AppID]; !ok {
			ids = append(ids, p.AppID)
		}
		byApp[p.AppID] = append(byApp[p.AppID], p)
	}
	sort.Strings(ids)
	apps := make(map[string]metaAppEntry, len(ids))
	for _, appID := range ids {
		versions := byApp[appID]
		latest := latestVersion(versions)
		entry := metaAppEntry{
			Type:       latest.Type,
			Name:       latest.Name,
			Publisher:  appDisplayPublisher(versions, latest, metaByApp[appID]),
			Categories: appCategories(versions, metaByApp[appID]),
		}
		entry.Description = latest.Description
		entry.IconURL = latest.IconURL
		if ts, ok := appUpdatedAt(latest, metaByApp[appID]); ok {
			entry.UpdatedAt = ts.UTC().Format(time.RFC3339)
		} else {
			entry.UpdatedAt = catalog.Timestamp(s.now())
		}
		apps[appID] = entry
	}
	doc := struct {
		OK          bool                    `json:"ok"`
		GeneratedAt string                  `json:"generated_at"`
		Apps        map[string]metaAppEntry `json:"apps"`
	}{OK: true, GeneratedAt: catalog.Timestamp(s.now()), Apps: apps}
	body, err := json.Marshal(doc)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "metadata generation failed")
		return
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if inm := r.Header.Get("If-None-Match"); inm != "" && inm == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (s *Server) handleAppMetadataUpdate(w http.ResponseWriter, r *http.Request, appID string) {
	if !safeID(appID) {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := r.Context()
	all, err := s.repo.List(ctx, "", true, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	exists, owned := false, false
	published := make([]market.Package, 0)
	for i := range all {
		p := all[i]
		if p.AppID != appID {
			continue
		}
		exists = true
		if p.PublisherID == id.Subject {
			owned = true
		}
		if p.Status == market.StatusPublished && p.HasChannel(market.ChannelProd) {
			published = append(published, p)
		}
	}
	if !exists {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	if !id.Admin && !owned {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "not the app owner")
		return
	}
	cur, err := s.repo.GetAppMetadata(ctx, appID)
	if err != nil && !errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	next := market.AppMetadata{AppID: appID}
	if cur != nil {
		next = *cur
		next.Screenshots = append([]string{}, cur.Screenshots...)
		next.Categories = append([]string{}, cur.Categories...)
	}
	var body struct {
		LongDescription *string   `json:"long_description"`
		Homepage        *string   `json:"homepage"`
		License         *string   `json:"license"`
		Screenshots     *[]string `json:"screenshots"`
		Publisher       *string   `json:"publisher"`
		Categories      *[]string `json:"categories"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid metadata body")
		return
	}
	if body.LongDescription != nil {
		text, ok := normalizeReleaseNotes(*body.LongDescription)
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid_metadata", "invalid long_description")
			return
		}
		next.LongDescription = text
	}
	if body.Homepage != nil {
		raw := strings.TrimSpace(*body.Homepage)
		if raw == "" {
			next.Homepage = ""
		} else {
			u, ok := validHTTPSURL(raw, 200)
			if !ok {
				writeError(w, http.StatusBadRequest, "invalid_metadata", "invalid homepage")
				return
			}
			next.Homepage = u
		}
	}
	if body.License != nil {
		text, ok := normalizeShortText(*body.License, 200)
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid_metadata", "invalid license")
			return
		}
		next.License = text
	}
	if body.Screenshots != nil {
		shots, ok := normalizeScreenshots(*body.Screenshots)
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid_metadata", "invalid screenshots")
			return
		}
		next.Screenshots = shots
	}
	if body.Publisher != nil {
		text, ok := normalizeShortText(*body.Publisher, 80)
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid_metadata", "invalid publisher")
			return
		}
		next.Publisher = text
	}
	if body.Categories != nil {
		cats, ok := normalizeCategories(*body.Categories)
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid_metadata", "invalid categories")
			return
		}
		next.Categories = cats
	}
	stored, err := s.repo.UpsertAppMetadata(ctx, &next, id.Subject, id.Name, s.now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot update metadata")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"app_id":   appID,
		"metadata": s.appMetadataView(published, stored),
	})
}

func validHTTPSURL(raw string, maxLen int) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxLen {
		return "", false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return "", false
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return "", false
	}
	return s, true
}

func normalizeShortText(raw string, maxLen int) (string, bool) {
	s := strings.TrimSpace(raw)
	if len(s) > maxLen {
		return "", false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return s, true
}

func normalizeScreenshots(raw []string) ([]string, bool) {
	if len(raw) > 8 {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		u, ok := validHTTPSURL(item, 500)
		if !ok {
			return nil, false
		}
		out = append(out, u)
	}
	return out, true
}

func normalizeReleaseNotes(raw string) (string, bool) {
	notes := strings.TrimSpace(raw)
	if len(notes) > 4000 {
		return "", false
	}
	for _, r := range notes {
		if r == '\n' || r == '\t' {
			continue
		}
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return notes, true
}

var categorySlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,23}$`)

func normalizeCategories(raw []string) ([]string, bool) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		slug := strings.TrimSpace(item)
		if slug == "" {
			continue
		}
		if !categorySlugRe.MatchString(slug) || seen[slug] {
			return nil, false
		}
		seen[slug] = true
		out = append(out, slug)
	}
	if len(out) > 8 {
		return nil, false
	}
	sort.Strings(out)
	return out, true
}

func parseCategoryCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return strings.Split(raw, ",")
}

func (s *Server) handleMetadataUpdate(w http.ResponseWriter, r *http.Request, appID, version string) {
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := r.Context()
	pkg, err := s.repo.Get(ctx, appID, version)
	if errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "package not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if !id.Admin && id.Subject != pkg.PublisherID {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "not the package owner")
		return
	}
	var body struct {
		ReleaseNotes *string  `json:"release_notes"`
		Categories   []string `json:"categories"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid metadata body")
		return
	}
	notes := pkg.ReleaseNotes
	if body.ReleaseNotes != nil {
		notes = *body.ReleaseNotes
	}
	cats := pkg.Categories
	if body.Categories != nil {
		cats = body.Categories
	}
	notes, okNotes := normalizeReleaseNotes(notes)
	cats, okCats := normalizeCategories(cats)
	if !okNotes || !okCats {
		writeError(w, http.StatusBadRequest, "invalid_metadata", "invalid release notes or categories")
		return
	}
	updated, err := s.repo.UpdateMetadata(ctx, appID, version, notes, cats, id.Subject, id.Name, s.now().UTC())
	if err != nil {
		if errors.Is(err, market.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "package not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "cannot update metadata")
		return
	}
	var downloads *int64
	if n, derr := s.repo.DownloadCount(r.Context(), updated.AppID, updated.Version); derr == nil {
		downloads = &n
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "package": s.packageDTOWithDownloads(updated, downloads)})
}

func (s *Server) handleAuditList(w http.ResponseWriter, r *http.Request) {
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	if !id.Admin {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "admin role required")
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be 1..200")
			return
		}
		limit = n
	}
	offset := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("offset")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 1000000 {
			writeError(w, http.StatusBadRequest, "bad_request", "offset must be a non-negative integer")
			return
		}
		offset = n
	}
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	if kind != "" && kind != market.AuditChannelPublish && kind != market.AuditChannelUnpublish &&
		kind != market.AuditMetadataUpdate && kind != market.AuditAppMetadataUpdate &&
		kind != market.AuditFeaturedUpdate && kind != market.AuditMediaUpload && kind != market.AuditMediaDelete {
		writeError(w, http.StatusBadRequest, "bad_request", "kind must be channel_publish, channel_unpublish, metadata_update, app_metadata_update, featured_update, media_upload or media_delete")
		return
	}
	events, err := s.repo.ListAudit(r.Context(), market.AuditQuery{
		AppID:    r.URL.Query().Get("app_id"),
		Version:  r.URL.Query().Get("version"),
		Kind:     kind,
		ActorSub: r.URL.Query().Get("actor_sub"),
		Limit:    limit,
		Offset:   offset,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	out := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		m := map[string]any{
			"id": ev.ID, "kind": ev.Kind, "app_id": ev.AppID, "version": ev.Version,
			"channel": ev.Channel, "actor_sub": ev.ActorSub, "actor_name": ev.ActorName,
			"detail": ev.Detail, "created_at": ev.CreatedAt.UTC().Format(time.RFC3339),
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "events": out})
}

/* ---------- Sprint 149: featured list, download stats, service worker ---------- */

func (s *Server) featuredItemsView(entries []market.FeaturedEntry, published map[string]bool) []map[string]any {
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		if published != nil && !published[e.AppID] {
			continue
		}
		m := map[string]any{"app_id": e.AppID}
		if e.Blurb != "" {
			m["blurb"] = e.Blurb
		}
		out = append(out, m)
	}
	return out
}

func (s *Server) featuredAdminView(entries []market.FeaturedEntry) []map[string]any {
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{
			"app_id":     e.AppID,
			"position":   e.Position,
			"blurb":      e.Blurb,
			"updated_at": e.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	return out
}

// publishedAppSet returns the set of app ids with at least one published version.
func (s *Server) publishedAppSet(ctx context.Context) (map[string]bool, error) {
	pkgs, err := s.repo.List(ctx, "", true, market.StatusPublished)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(pkgs))
	for i := range pkgs {
		set[pkgs[i].AppID] = true
	}
	return set, nil
}

func (s *Server) handleFeaturedJSON(w http.ResponseWriter, r *http.Request) {
	entries, err := s.repo.ListFeatured(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	published, err := s.publishedAppSet(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	doc := struct {
		OK          bool             `json:"ok"`
		GeneratedAt string           `json:"generated_at"`
		Items       []map[string]any `json:"items"`
	}{OK: true, GeneratedAt: catalog.Timestamp(s.now()), Items: s.featuredItemsView(entries, published)}
	body, err := json.Marshal(doc)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "featured generation failed")
		return
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if inm := r.Header.Get("If-None-Match"); inm != "" && inm == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (s *Server) handleAdminFeaturedGet(w http.ResponseWriter, r *http.Request) {
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	if !id.Admin {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "admin role required")
		return
	}
	entries, err := s.repo.ListFeatured(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": s.featuredAdminView(entries)})
}

func (s *Server) handleAdminFeaturedPut(w http.ResponseWriter, r *http.Request) {
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	if !id.Admin {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "admin role required")
		return
	}
	var body struct {
		Items []struct {
			AppID string `json:"app_id"`
			Blurb string `json:"blurb"`
		} `json:"items"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid featured body")
		return
	}
	if len(body.Items) > 20 {
		writeError(w, http.StatusBadRequest, "invalid_request", "at most 20 featured apps")
		return
	}
	published, err := s.publishedAppSet(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	seen := make(map[string]bool, len(body.Items))
	entries := make([]market.FeaturedEntry, 0, len(body.Items))
	for _, it := range body.Items {
		appID := strings.TrimSpace(it.AppID)
		if !safeID(appID) {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid app_id")
			return
		}
		if seen[appID] {
			writeError(w, http.StatusBadRequest, "invalid_request", "duplicate app_id")
			return
		}
		seen[appID] = true
		if !published[appID] {
			writeError(w, http.StatusBadRequest, "invalid_request", "app is not published: "+appID)
			return
		}
		blurb, okb := normalizeShortText(it.Blurb, 200)
		if !okb {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid blurb")
			return
		}
		entries = append(entries, market.FeaturedEntry{AppID: appID, Blurb: blurb})
	}
	saved, err := s.repo.ReplaceFeatured(r.Context(), entries, id.Subject, id.Name, s.now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot update featured list")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": s.featuredAdminView(saved)})
}

func (s *Server) handlePackageStats(w http.ResponseWriter, r *http.Request, appID, version string) {
	if !safeID(appID) || !safeVersion(version) {
		writeError(w, http.StatusNotFound, "not_found", "package not found")
		return
	}
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	p, err := s.repo.Get(r.Context(), appID, version)
	if errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "package not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if !id.Admin && id.Subject != p.PublisherID {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "not the package owner")
		return
	}
	count, err := s.repo.DownloadCount(r.Context(), appID, version)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"app_id":    appID,
		"version":   version,
		"downloads": count,
	})
}

func (s *Server) handleServiceWorker(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(webui.FS(), "sw.js")
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Service-Worker-Allowed", "/")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (s *Server) packageDTOWithDownloads(p *market.Package, downloads *int64) map[string]any {
	m := s.packageDTO(p)
	if downloads != nil {
		m["downloads"] = *downloads
	}
	return m
}

func (s *Server) rebuildCatalogLocked(ctx context.Context) error {
	generatedAt := catalog.Timestamp(s.now())
	for _, channel := range market.Channels {
		pkgs, err := s.repo.ListPublishedChannel(ctx, channel)
		if err != nil {
			return err
		}
		items := make([]catalog.Item, 0, len(pkgs))
		for i := range pkgs {
			p := &pkgs[i]
			it := catalog.Item{
				AppID:       p.AppID,
				Type:        p.Type,
				Version:     p.Version,
				Size:        p.SizeBytes,
				SHA256:      p.SHA256,
				URL:         s.packageURL(p),
				MinAPI:      p.MinAPI,
				Name:        p.Name,
				Description: p.Description,
				IconURL:     p.IconURL,
			}
			items = append(items, it)
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].AppID != items[j].AppID {
				return items[i].AppID < items[j].AppID
			}
			return items[i].Version < items[j].Version
		})
		body, _, err := catalog.BuildSigned(s.cfg.StoreID, generatedAt, items, s.cfg.StoreKey)
		if err != nil {
			return err
		}
		s.catalogs[channel] = &catalogCache{bytes: body, createdAt: generatedAt}
	}
	return nil
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request, appID, version, filename string) {
	if !safeID(appID) || !safeVersion(version) || strings.Contains(filename, "/") ||
		strings.Contains(filename, "..") {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	pkg, err := s.repo.Get(r.Context(), appID, version)
	if errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if pkg.Status != market.StatusPublished {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	expectedGpk := pkg.AppID + "-" + pkg.Version + ".gpk"
	var rel, contentType string
	switch {
	case filename == expectedGpk:
		rel = pkg.StoragePath
		contentType = "application/octet-stream"
	case filename == "icon.png" && pkg.IconPath != "":
		rel = pkg.IconPath
		contentType = "image/png"
	default:
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	f, info, err := s.store.Open(rel)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	defer f.Close()
	if filename == "icon.png" {
		// Icons are small and a re-published package can change the bytes at the
		// same /packages/<app>/<version>/icon.png URL: send a content ETag with
		// no-cache so browsers revalidate (304) instead of heuristically caching
		// an old icon.
		data, rerr := io.ReadAll(io.LimitReader(f, maxIconBytes+1))
		if rerr != nil || len(data) == 0 || len(data) > maxIconBytes {
			writeError(w, http.StatusNotFound, "not_found", "file not found")
			return
		}
		sum := sha256.Sum256(data)
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, filename, info.ModTime(), bytes.NewReader(data))
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", `"`+pkg.SHA256+`"`)
	rec := &statusWriter{ResponseWriter: w}
	http.ServeContent(rec, r, filename, info.ModTime(), f)
	// Sprint 149: aggregate download counter for successful full .gpk GETs only
	// (HEAD/Range 206/conditional 304/404 never reach status 200).
	if filename == expectedGpk && r.Method == http.MethodGet && rec.status == http.StatusOK {
		appID, version := pkg.AppID, pkg.Version
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := s.repo.IncrementDownload(ctx, appID, version); err != nil {
				log.Printf("marketplace: download counter increment failed for %s %s: %v", appID, version, err)
			}
		}()
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func safeID(s string) bool {
	if len(s) == 0 || len(s) >= 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !ok {
			return false
		}
		if i == 0 && (c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return !strings.Contains(s, "..")
}

func safeVersion(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	c := s[0]
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '_' || c == '+' || c == '-') {
			return false
		}
	}
	return true
}

// LogRequest wraps a handler with safe request logging (no auth headers).
func LogRequest(next http.Handler, logger *log.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if logger != nil {
			logger.Printf("%s %s -> %d (%s)", r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond))
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}
