// SPDX-License-Identifier: AGPL-3.0-only

package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"html"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/catalog"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/market"
	webui "github.com/PlayOS-Foundation/playos-marketplace/web"
)

// ---------- Server-side rendered app page (Sprint 146) ----------

const (
	portalHeadStart = "<!-- portal-head-start -->"
	portalHeadEnd   = "<!-- portal-head-end -->"
)

type ogCacheEntry struct {
	bytes []byte
	etag  string
}

func (s *Server) publicBase(r *http.Request) string {
	if base := strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/"); base != "" {
		return base
	}
	scheme := "http"
	if r != nil && (r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
		scheme = "https"
	}
	if r != nil && r.Host != "" {
		return scheme + "://" + r.Host
	}
	return "http://localhost:8080"
}

func collapseText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 3 {
		return string(runes[:max])
	}
	return strings.TrimSpace(string(runes[:max-1])) + "…"
}

func appDisplayName(latest *market.Package) string {
	if latest != nil && strings.TrimSpace(latest.Name) != "" {
		return strings.TrimSpace(latest.Name)
	}
	if latest != nil {
		return latest.AppID
	}
	return ""
}

func appDisplayDescription(latest *market.Package, meta *market.AppMetadata) string {
	if latest != nil {
		if d := collapseText(latest.Description); d != "" {
			return truncateRunes(d, 160)
		}
	}
	if meta != nil {
		if d := collapseText(meta.LongDescription); d != "" {
			return truncateRunes(d, 160)
		}
	}
	return "Install from the official PlayOS Store catalog."
}

type ldOrganization struct {
	Type string `json:"@type"`
	Name string `json:"name"`
}

type appJSONLD struct {
	Context             string          `json:"@context"`
	Type                string          `json:"@type"`
	Name                string          `json:"name"`
	Description         string          `json:"description,omitempty"`
	ApplicationCategory string          `json:"applicationCategory"`
	SoftwareVersion     string          `json:"softwareVersion,omitempty"`
	FileSize            string          `json:"fileSize,omitempty"`
	OperatingSystem     string          `json:"operatingSystem"`
	DownloadURL         string          `json:"downloadUrl,omitempty"`
	Image               string          `json:"image"`
	Publisher           *ldOrganization `json:"publisher,omitempty"`
}

func (s *Server) buildAppHead(r *http.Request, appID string, latest *market.Package, meta *market.AppMetadata, view appMetadataResponse) string {
	base := s.publicBase(r)
	canonical := base + "/app/" + appID
	ogURL := base + "/app/" + appID + "/og.png"
	name := appDisplayName(latest)
	title := name + " — PlayOS Store"
	desc := appDisplayDescription(latest, meta)
	esc := html.EscapeString

	applicationCategory := "Application"
	if latest != nil && latest.Type == "game" {
		applicationCategory = "Game"
	}
	ld := appJSONLD{
		Context:             "https://schema.org",
		Type:                "SoftwareApplication",
		Name:                name,
		Description:         desc,
		ApplicationCategory: applicationCategory,
		OperatingSystem:     "PlayOS",
		Image:               ogURL,
	}
	if latest != nil {
		ld.SoftwareVersion = latest.Version
		if latest.SizeBytes > 0 {
			ld.FileSize = strconv.FormatInt(latest.SizeBytes, 10)
		}
		ld.DownloadURL = s.packageURL(latest)
	}
	if view.Publisher != "" {
		ld.Publisher = &ldOrganization{Type: "Organization", Name: view.Publisher}
	}
	ldJSON, err := json.Marshal(ld)
	if err != nil {
		ldJSON = []byte("{}")
	}

	var b strings.Builder
	b.WriteString("  <title>")
	b.WriteString(esc(title))
	b.WriteString("</title>\n")
	b.WriteString(`  <meta name="description" content="` + esc(desc) + "\">\n")
	b.WriteString(`  <link rel="canonical" href="` + esc(canonical) + "\">\n")
	b.WriteString("  <meta property=\"og:type\" content=\"website\">\n")
	b.WriteString(`  <meta property="og:title" content="` + esc(title) + "\">\n")
	b.WriteString(`  <meta property="og:description" content="` + esc(desc) + "\">\n")
	b.WriteString(`  <meta property="og:url" content="` + esc(canonical) + "\">\n")
	b.WriteString(`  <meta property="og:image" content="` + esc(ogURL) + "\">\n")
	b.WriteString("  <meta name=\"twitter:card\" content=\"summary_large_image\">\n")
	b.WriteString(`  <meta name="twitter:title" content="` + esc(title) + "\">\n")
	b.WriteString(`  <meta name="twitter:description" content="` + esc(desc) + "\">\n")
	b.WriteString(`  <meta name="twitter:image" content="` + esc(ogURL) + "\">\n")
	b.WriteString("  <script type=\"application/ld+json\">")
	b.Write(ldJSON)
	b.WriteString("</script>\n")
	return b.String()
}

func injectAppHead(body []byte, head string) []byte {
	start := bytes.Index(body, []byte(portalHeadStart))
	if start < 0 {
		return body
	}
	end := bytes.Index(body[start:], []byte(portalHeadEnd))
	if end < 0 {
		return body
	}
	end += start
	out := make([]byte, 0, len(body)+len(head))
	out = append(out, body[:start+len(portalHeadStart)]...)
	out = append(out, '\n')
	out = append(out, []byte(head)...)
	out = append(out, body[end:]...)
	return out
}

// appPublished returns the prod-published packages of one app.
func (s *Server) appPublished(ctx context.Context, appID string) ([]market.Package, error) {
	pkgs, err := s.repo.ListPublished(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]market.Package, 0)
	for i := range pkgs {
		if pkgs[i].AppID == appID {
			out = append(out, pkgs[i])
		}
	}
	return out, nil
}

func (s *Server) servePortalAppPage(w http.ResponseWriter, r *http.Request, appID string, matching []market.Package) {
	latest := latestVersion(matching)
	metaRow, err := s.repo.GetAppMetadata(r.Context(), appID)
	if err != nil && !errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if errors.Is(err, market.ErrNotFound) {
		metaRow = nil
	}
	view := s.appMetadataView(matching, metaRow)
	head := s.buildAppHead(r, appID, latest, metaRow, view)
	body, err := fs.ReadFile(webui.FS(), "app.html")
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	body = injectAppHead(body, head)
	body = s.injectPortalCSP(body)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// ---------- robots.txt / sitemap.xml ----------

func (s *Server) handleRobots(w http.ResponseWriter, r *http.Request) {
	base := s.publicBase(r)
	body := "User-agent: *\nAllow: /app/\nDisallow: /api/\nDisallow: /app.html\n\nSitemap: " + base + "/sitemap.xml\n"
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func (s *Server) handleSitemap(w http.ResponseWriter, r *http.Request) {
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
	base := s.publicBase(r)
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<urlset xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\">\n")
	for _, appID := range ids {
		latest := latestVersion(byApp[appID])
		b.WriteString("  <url><loc>")
		b.WriteString(xmlEscape(base + "/app/" + appID))
		b.WriteString("</loc>")
		if ts, ok := appUpdatedAt(latest, metaByApp[appID]); ok && !ts.IsZero() {
			b.WriteString("<lastmod>")
			b.WriteString(xmlEscape(catalog.Timestamp(ts)))
			b.WriteString("</lastmod>")
		}
		b.WriteString("</url>\n")
	}
	b.WriteString("</urlset>\n")
	body := []byte(b.String())
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if inm := r.Header.Get("If-None-Match"); inm != "" && inm == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// ---------- Per-app OG image ----------

var (
	ogBg      = color.RGBA{0x06, 0x14, 0x2e, 0xff}
	ogPanel   = color.RGBA{0x0a, 0x1d, 0x3d, 0xff}
	ogDeep    = color.RGBA{0x04, 0x0e, 0x20, 0xff}
	ogAccent  = color.RGBA{0x5c, 0xc8, 0xff, 0xff}
	ogAccent2 = color.RGBA{0x38, 0xb6, 0xff, 0xff}
	ogText    = color.RGBA{0xed, 0xf3, 0xfb, 0xff}
	ogMuted   = color.RGBA{0xae, 0xbd, 0xd1, 0xff}
	ogFaint   = color.RGBA{0x82, 0x96, 0xb1, 0xff}
)

func (s *Server) loadAppIcon(p *market.Package) image.Image {
	if p == nil || p.IconPath == "" || s.store == nil {
		return nil
	}
	f, st, err := s.store.Open(p.IconPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	const maxIconBytes = 2 * 1024 * 1024
	if st.Size() <= 0 || st.Size() > maxIconBytes {
		return nil
	}
	cfg, _, err := image.DecodeConfig(io.LimitReader(f, maxIconBytes))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 2048 || cfg.Height > 2048 {
		return nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil
	}
	img, _, err := image.Decode(io.LimitReader(f, maxIconBytes))
	if err != nil {
		return nil
	}
	return img
}

func fillRect(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	if w <= 0 || h <= 0 {
		return
	}
	r := image.Rect(x, y, x+w, y+h).Intersect(img.Bounds())
	for py := r.Min.Y; py < r.Max.Y; py++ {
		for px := r.Min.X; px < r.Max.X; px++ {
			img.SetRGBA(px, py, c)
		}
	}
}

func drawIconFit(img *image.RGBA, src image.Image, x, y, w, h int) {
	if src == nil {
		return
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return
	}
	scale := 1.0
	if float64(w)/float64(sw) < float64(h)/float64(sh) {
		scale = float64(w) / float64(sw)
	} else {
		scale = float64(h) / float64(sh)
	}
	dw := int(float64(sw) * scale)
	dh := int(float64(sh) * scale)
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	ox := x + (w-dw)/2
	oy := y + (h-dh)/2
	for py := 0; py < dh; py++ {
		sy := b.Min.Y + py*sh/dh
		for px := 0; px < dw; px++ {
			sx := b.Min.X + px*sw/dw
			c := color.RGBAModel.Convert(src.At(sx, sy)).(color.RGBA)
			img.SetRGBA(ox+px, oy+py, c)
		}
	}
}

var ogGlyphs = map[rune][7]string{
	'A': {"01110", "10001", "10001", "11111", "10001", "10001", "10001"},
	'B': {"11110", "10001", "10001", "11110", "10001", "10001", "11110"},
	'C': {"01110", "10001", "10000", "10000", "10000", "10001", "01110"},
	'D': {"11110", "10001", "10001", "10001", "10001", "10001", "11110"},
	'E': {"11111", "10000", "10000", "11110", "10000", "10000", "11111"},
	'F': {"11111", "10000", "10000", "11110", "10000", "10000", "10000"},
	'G': {"01110", "10001", "10000", "10111", "10001", "10001", "01111"},
	'H': {"10001", "10001", "10001", "11111", "10001", "10001", "10001"},
	'I': {"01110", "00100", "00100", "00100", "00100", "00100", "01110"},
	'J': {"00111", "00010", "00010", "00010", "00010", "10010", "01100"},
	'K': {"10001", "10010", "10100", "11000", "10100", "10010", "10001"},
	'L': {"10000", "10000", "10000", "10000", "10000", "10000", "11111"},
	'M': {"10001", "11011", "10101", "10101", "10001", "10001", "10001"},
	'N': {"10001", "11001", "10101", "10011", "10001", "10001", "10001"},
	'O': {"01110", "10001", "10001", "10001", "10001", "10001", "01110"},
	'P': {"11110", "10001", "10001", "11110", "10000", "10000", "10000"},
	'Q': {"01110", "10001", "10001", "10001", "10101", "10010", "01101"},
	'R': {"11110", "10001", "10001", "11110", "10100", "10010", "10001"},
	'S': {"01111", "10000", "10000", "01110", "00001", "00001", "11110"},
	'T': {"11111", "00100", "00100", "00100", "00100", "00100", "00100"},
	'U': {"10001", "10001", "10001", "10001", "10001", "10001", "01110"},
	'V': {"10001", "10001", "10001", "10001", "10001", "01010", "00100"},
	'W': {"10001", "10001", "10001", "10101", "10101", "11011", "10001"},
	'X': {"10001", "10001", "01010", "00100", "01010", "10001", "10001"},
	'Y': {"10001", "10001", "01010", "00100", "00100", "00100", "00100"},
	'Z': {"11111", "00001", "00010", "00100", "01000", "10000", "11111"},
	'0': {"01110", "10001", "10011", "10101", "11001", "10001", "01110"},
	'1': {"00100", "01100", "00100", "00100", "00100", "00100", "01110"},
	'2': {"01110", "10001", "00001", "00010", "00100", "01000", "11111"},
	'3': {"11110", "00001", "00001", "01110", "00001", "00001", "11110"},
	'4': {"00010", "00110", "01010", "10010", "11111", "00010", "00010"},
	'5': {"11111", "10000", "11110", "00001", "00001", "10001", "01110"},
	'6': {"00110", "01000", "10000", "11110", "10001", "10001", "01110"},
	'7': {"11111", "00001", "00010", "00100", "01000", "01000", "01000"},
	'8': {"01110", "10001", "10001", "01110", "10001", "10001", "01110"},
	'9': {"01110", "10001", "10001", "01111", "00001", "00010", "01100"},
	' ': {"00000", "00000", "00000", "00000", "00000", "00000", "00000"},
	'.': {"00000", "00000", "00000", "00000", "00000", "01100", "01100"},
	'-': {"00000", "00000", "00000", "11111", "00000", "00000", "00000"},
	'_': {"00000", "00000", "00000", "00000", "00000", "00000", "11111"},
	':': {"00000", "01100", "01100", "00000", "01100", "01100", "00000"},
	'/': {"00001", "00010", "00010", "00100", "01000", "01000", "10000"},
}

func ogGlyphFor(r rune) [7]string {
	if r >= 'a' && r <= 'z' {
		r = r - 'a' + 'A'
	}
	if g, ok := ogGlyphs[r]; ok {
		return g
	}
	return ogGlyphs[' ']
}

func ogTextWidth(text string, scale int) int {
	if text == "" {
		return 0
	}
	return (len([]rune(text))*6 - 1) * scale
}

func ogDrawText(img *image.RGBA, text string, x, y, scale int, c color.RGBA) int {
	cx := x
	for _, r := range text {
		g := ogGlyphFor(r)
		for row := 0; row < 7; row++ {
			for col := 0; col < 5; col++ {
				if g[row][col] == '1' {
					fillRect(img, cx+col*scale, y+row*scale, scale, scale, c)
				}
			}
		}
		cx += 6 * scale
	}
	return cx - x
}

func ogWrapText(text string, scale, maxWidth int) []string {
	text = collapseText(strings.ToUpper(text))
	if text == "" {
		return nil
	}
	maxChars := maxWidth / (6 * scale)
	if maxChars < 1 {
		maxChars = 1
	}
	words := strings.Fields(text)
	lines := make([]string, 0, 2)
	cur := ""
	for _, w := range words {
		candidate := w
		if cur != "" {
			candidate = cur + " " + w
		}
		if len([]rune(candidate)) <= maxChars {
			cur = candidate
			continue
		}
		if cur != "" {
			lines = append(lines, cur)
			cur = ""
		}
		rw := []rune(w)
		for len(rw) > maxChars {
			lines = append(lines, string(rw[:maxChars]))
			rw = rw[maxChars:]
		}
		cur = string(rw)
		if len(lines) >= 2 {
			break
		}
	}
	if cur != "" && len(lines) < 2 {
		lines = append(lines, cur)
	}
	if len(lines) == 0 {
		return nil
	}
	return lines
}

func ogFitLine(text string, scale, maxWidth int) string {
	text = collapseText(strings.ToUpper(text))
	if text == "" {
		return ""
	}
	if ogTextWidth(text, scale) <= maxWidth {
		return text
	}
	maxChars := maxWidth / (6 * scale)
	if maxChars < 4 {
		return ""
	}
	r := []rune(text)
	return strings.TrimSpace(string(r[:maxChars-3])) + "..."
}

func renderOGImage(name, publisher, version, typ string, icon image.Image) []byte {
	const width, height = 1200, 630
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	fillRect(img, 0, 0, width, height, ogBg)
	fillRect(img, 0, 0, width, 6, ogAccent)
	fillRect(img, 0, height-70, width, 70, ogDeep)

	// Icon tile (220x220) at (80,120) with a 2px accent border.
	fillRect(img, 80, 120, 220, 220, ogAccent2)
	fillRect(img, 82, 122, 216, 216, ogPanel)
	if icon != nil {
		drawIconFit(img, icon, 90, 130, 200, 200)
	} else {
		letter := "?"
		if r := []rune(strings.ToUpper(strings.TrimSpace(name))); len(r) > 0 {
			letter = string(r[:1])
		}
		scale := 20
		gw, gh := 5*scale, 7*scale
		ogDrawText(img, letter, 90+(200-gw)/2, 130+(200-gh)/2, scale, ogAccent)
	}

	const textX = 350
	const maxTextW = width - textX - 60

	// App name: up to 2 wrapped lines, scale 8.
	nameLines := ogWrapText(name, 8, maxTextW)
	y := 128
	for i, line := range nameLines {
		if i == 1 {
			ogDrawText(img, ogFitLine(line, 8, maxTextW), textX, y, 8, ogText)
			break
		}
		ogDrawText(img, line, textX, y, 8, ogText)
		y += 9 * 8
	}

	// Publisher line.
	pubY := 360
	if publisher != "" {
		ogDrawText(img, ogFitLine(publisher, 4, maxTextW), textX, pubY, 4, ogMuted)
	}

	// Version/type line.
	typeLabel := "APP"
	if typ == "game" {
		typeLabel = "GAME"
	} else if typ == "theme" {
		typeLabel = "THEME"
	}
	metaLine := typeLabel
	if version != "" {
		metaLine = "VERSION " + version + " - " + typeLabel
	}
	ogDrawText(img, ogFitLine(metaLine, 4, maxTextW), textX, 420, 4, ogAccent)

	// Bottom bar.
	ogDrawText(img, "PLAYOS STORE", 80, 580, 4, ogAccent)
	right := "INSTALL ON YOUR HANDHELD"
	rw := ogTextWidth(right, 3)
	if rw < width-80-40 {
		ogDrawText(img, right, width-80-rw, 585, 3, ogFaint)
	}

	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}

func (s *Server) handlePortalOG(w http.ResponseWriter, r *http.Request, appID string) {
	if !portalAppIDValid(appID) || !s.catalogHasApp(r.Context(), appID) {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	pkgs, err := s.appPublished(r.Context(), appID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	latest := latestVersion(pkgs)
	if latest == nil {
		writeError(w, http.StatusNotFound, "not_found", "app not found")
		return
	}
	metaRow, err := s.repo.GetAppMetadata(r.Context(), appID)
	if err != nil && !errors.Is(err, market.ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "internal", "storage unavailable")
		return
	}
	if errors.Is(err, market.ErrNotFound) {
		metaRow = nil
	}
	publisher := appPublisher(pkgs, latest)
	name := appDisplayName(latest)
	key := strings.Join([]string{appID, latest.Version, name, publisher, latest.Type, latest.IconPath}, "\x00")

	s.ogMu.Lock()
	entry, ok := s.ogCache[key]
	if !ok {
		icon := s.loadAppIcon(latest)
		data := renderOGImage(name, publisher, latest.Version, latest.Type, icon)
		if data == nil {
			s.ogMu.Unlock()
			writeError(w, http.StatusInternalServerError, "internal", "image generation failed")
			return
		}
		sum := sha256.Sum256(data)
		entry = ogCacheEntry{bytes: data, etag: `"` + hex.EncodeToString(sum[:]) + `"`}
		if len(s.ogCache) >= 128 {
			s.ogCache = make(map[string]ogCacheEntry)
		}
		s.ogCache[key] = entry
	}
	s.ogMu.Unlock()

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("ETag", entry.etag)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if inm := r.Header.Get("If-None-Match"); inm != "" && inm == entry.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(entry.bytes)
	}
	_ = metaRow
}
