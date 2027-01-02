// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/auth"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/market"
)

// Sprint 177: store-hosted screenshot media. Publishers upload PNG/JPEG
// screenshots to /api/v1/marketplace/apps/{app_id}/media/{name}; the bytes are
// stored at <data>/media/<app_id>/<name> and served publicly from
// <PublicBaseURL>/media/<app_id>/<name>. The existing app metadata
// screenshots[] accepts those same-origin URLs; the portal renders them with no
// CSP change (img-src already allows https://store.playos.dev).

const (
	mediaDefaultMaxBytes int64 = 5 * 1024 * 1024
	mediaMaxBytesCap     int64 = 10 * 1024 * 1024
	mediaMaxFilesPerApp        = 16
	mediaMinDimension          = 16
	mediaMaxDimension          = 4096
	mediaCacheControl          = "public, max-age=300"
)

var mediaNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// mediaInfo is one stored media item returned by upload/list.
type mediaInfo struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	SHA256      string `json:"sha256"`
}

func (s *Server) maxMediaBytes() int64 {
	if s.cfg.MaxMediaBytes > 0 {
		if s.cfg.MaxMediaBytes > mediaMaxBytesCap {
			return mediaMaxBytesCap
		}
		return s.cfg.MaxMediaBytes
	}
	return mediaDefaultMaxBytes
}

func validMediaName(name string) bool {
	if !mediaNameRe.MatchString(name) {
		return false
	}
	_, ok := mediaExtContentType(name)
	return ok
}

// mediaExtContentType maps the file extension to the content type it must
// carry; the sniffed image type has to match it.
func mediaExtContentType(name string) (string, bool) {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".png"):
		return "image/png", true
	case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
		return "image/jpeg", true
	default:
		return "", false
	}
}

func mediaContentTypeFromName(name string) string {
	if ct, ok := mediaExtContentType(name); ok {
		return ct
	}
	return "application/octet-stream"
}

// sniffMedia validates PNG/JPEG bytes and dimensions; it returns the sniffed
// content type and image config.
func sniffMedia(data []byte) (string, image.Config, bool) {
	if len(data) == 0 {
		return "", image.Config{}, false
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", image.Config{}, false
	}
	var ct string
	switch format {
	case "png":
		ct = "image/png"
	case "jpeg":
		ct = "image/jpeg"
	default:
		return "", image.Config{}, false
	}
	if cfg.Width < mediaMinDimension || cfg.Height < mediaMinDimension ||
		cfg.Width > mediaMaxDimension || cfg.Height > mediaMaxDimension {
		return "", image.Config{}, false
	}
	return ct, cfg, true
}

func mediaRelPath(appID, name string) string {
	return "media/" + appID + "/" + name
}

func (s *Server) mediaURL(appID, name string) string {
	return s.cfg.PublicBaseURL + "/media/" + appID + "/" + name
}

// appMediaOwner checks that the app has at least one package and that the
// identity owns a package or is an admin (same rule as app metadata updates).
// Callers must hold s.mu.
func (s *Server) appMediaOwner(r *http.Request, appID string, id auth.Identity) (bool, bool, error) {
	all, err := s.repo.List(r.Context(), "", true, "")
	if err != nil {
		return false, false, err
	}
	exists, owned := false, false
	for i := range all {
		if all[i].AppID != appID {
			continue
		}
		exists = true
		if all[i].PublisherID == id.Subject {
			owned = true
		}
	}
	if !exists {
		return false, false, nil
	}
	if !id.Admin && !owned {
		return true, false, nil
	}
	return true, true, nil
}

func (s *Server) readMediaInfo(appID, name string) (mediaInfo, bool) {
	f, _, err := s.store.Open(mediaRelPath(appID, name))
	if err != nil {
		return mediaInfo{}, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, mediaMaxBytesCap+1))
	if err != nil || int64(len(data)) > mediaMaxBytesCap {
		return mediaInfo{}, false
	}
	ct, cfg, ok := sniffMedia(data)
	if !ok {
		return mediaInfo{}, false
	}
	sum := sha256.Sum256(data)
	return mediaInfo{
		Name:        name,
		URL:         s.mediaURL(appID, name),
		ContentType: ct,
		Size:        int64(len(data)),
		Width:       cfg.Width,
		Height:      cfg.Height,
		SHA256:      hex.EncodeToString(sum[:]),
	}, true
}

func (s *Server) handleAppMediaList(w http.ResponseWriter, r *http.Request, appID string) {
	if !safeID(appID) {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	s.mu.Lock()
	ctx := r.Context()
	all, err := s.repo.List(ctx, "", true, "")
	if err != nil {
		s.mu.Unlock()
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	s.mu.Unlock()
	found := false
	for i := range all {
		if all[i].AppID == appID {
			found = true
			break
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	names, err := s.store.List("media/" + appID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	items := make([]mediaInfo, 0, len(names))
	for _, name := range names {
		if !validMediaName(name) {
			continue
		}
		if info, ok := s.readMediaInfo(appID, name); ok {
			items = append(items, info)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"app_id": appID,
		"media":  items,
	})
}

func (s *Server) handleAppMediaUpload(w http.ResponseWriter, r *http.Request, appID, name string) {
	if !safeID(appID) {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	if !validMediaName(name) {
		writeError(w, http.StatusBadRequest, "invalid_media", "name must match ^[a-z0-9][a-z0-9._-]{0,63}$ with a .png/.jpg/.jpeg extension")
		return
	}
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := r.Context()
	exists, allowed, err := s.appMediaOwner(r, appID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if !exists {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	if !allowed {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "not the app owner")
		return
	}

	limit := s.maxMediaBytes()
	body, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if rerr != nil {
		var mbe *http.MaxBytesError
		if errors.As(rerr, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "media exceeds size limit")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_media", "cannot read media body")
		return
	}
	wantExtType, _ := mediaExtContentType(name)
	ct, cfg, ok := sniffMedia(body)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_media", "media must be a PNG or JPEG image 16..4096 px")
		return
	}
	if ct != wantExtType {
		writeError(w, http.StatusBadRequest, "invalid_media", "file extension does not match image type")
		return
	}

	existing, err := s.store.List("media/" + appID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	replace := false
	count := 0
	for _, n := range existing {
		if n == name {
			replace = true
		}
		count++
	}
	if !replace && count >= mediaMaxFilesPerApp {
		writeError(w, http.StatusConflict, "media_limit", "media limit reached for this app")
		return
	}
	if err := s.store.WriteFile(mediaRelPath(appID, name), body, 0o644); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot store media")
		return
	}
	sum := sha256.Sum256(body)
	info := mediaInfo{
		Name:        name,
		URL:         s.mediaURL(appID, name),
		ContentType: ct,
		Size:        int64(len(body)),
		Width:       cfg.Width,
		Height:      cfg.Height,
		SHA256:      hex.EncodeToString(sum[:]),
	}
	if aerr := s.repo.InsertAudit(ctx, market.AuditEvent{
		Kind: market.AuditMediaUpload, AppID: appID, ActorSub: id.Subject,
		ActorName: id.Name, Detail: name, CreatedAt: s.now().UTC(),
	}); aerr != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot record media audit")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"app_id":       appID,
		"name":         info.Name,
		"url":          info.URL,
		"content_type": info.ContentType,
		"size":         info.Size,
		"width":        info.Width,
		"height":       info.Height,
		"sha256":       info.SHA256,
	})
}

func (s *Server) handleAppMediaDelete(w http.ResponseWriter, r *http.Request, appID, name string) {
	if !safeID(appID) {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	if !validMediaName(name) {
		writeError(w, http.StatusNotFound, "not_found", "media not found")
		return
	}
	id, ok := s.requireIdentity(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exists, allowed, err := s.appMediaOwner(r, appID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if !exists {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	if !allowed {
		writeError(w, http.StatusForbidden, "forbidden_publisher", "not the app owner")
		return
	}
	if _, _, oerr := s.store.Open(mediaRelPath(appID, name)); oerr != nil {
		writeError(w, http.StatusNotFound, "not_found", "media not found")
		return
	}
	if err := s.store.Remove(mediaRelPath(appID, name)); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot remove media")
		return
	}
	if aerr := s.repo.InsertAudit(r.Context(), market.AuditEvent{
		Kind: market.AuditMediaDelete, AppID: appID, ActorSub: id.Subject,
		ActorName: id.Name, Detail: name, CreatedAt: s.now().UTC(),
	}); aerr != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot record media audit")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"app_id":  appID,
		"name":    name,
		"removed": true,
	})
}

func (s *Server) handleMediaDownload(w http.ResponseWriter, r *http.Request, appID, name string) {
	if !safeID(appID) || !validMediaName(name) {
		writeError(w, http.StatusNotFound, "not_found", "media not found")
		return
	}
	f, _, err := s.store.Open(mediaRelPath(appID, name))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "media not found")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, mediaMaxBytesCap+1))
	if err != nil || int64(len(data)) > mediaMaxBytesCap {
		writeError(w, http.StatusNotFound, "not_found", "media not found")
		return
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", mediaCacheControl)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", `inline; filename="`+name+`"`)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", mediaContentTypeFromName(name))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
