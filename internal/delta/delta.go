// SPDX-License-Identifier: AGPL-3.0-only

// Package delta implements the PlayOS GPD1 delta container verifier and the
// signed store deltas-v1 index (Sprint 132).
package delta

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/canonical"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/ed25519stream"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/keys"
)

const (
	magic            = "GPD1"
	headerMax        = 16 * 1024 * 1024
	sigLen           = 64
	maxFiles         = 4096
	maxOps           = 1_000_000
	maxInsertBytes   = 4 * 1024 * 1024 * 1024
	chunkSize        = 1024 * 1024
	versionStringMax = 64
)

// Error is a verification failure with a stable error code.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func errf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Header is the validated GPD1 header subset needed by the marketplace.
type Header struct {
	Format        string
	SigAlg        string
	AppID         string
	APIVersion    int
	Architecture  string
	BaseVersion   string
	BaseSHA256    string
	BaseMerkle    string
	TargetVersion string
	TargetSHA256  string
	TargetMerkle  string
	PayloadSize   int64
	Graphics      string
	FileCount     int
	OpCount       int
	InsertTotal   int64
}

// Result is a verified delta package.
type Result struct {
	Path           string
	Size           int64
	SHA256         string
	Header         Header
	KeyFingerprint string
}

// Options configures verification.
type Options struct {
	AllowedPublicKeys    []ed25519.PublicKey
	MaxAPIVersion        int
	AllowedArchitectures []string
	MaxUploadBytes       int64
}

type fileEntry struct {
	Path   string
	Size   int64
	SHA256 string
}

type op struct {
	Op     string
	Source string
	Offset int64
	Length int64
	Size   int64
	SHA256 string
}

type targetEntry struct {
	fileEntry
	Recipe []op
}

func safeRelPath(rel string) bool {
	if rel == "" || len(rel) > 1024 || rel[0] == '/' || rel[len(rel)-1] == '/' {
		return false
	}
	start := 0
	for i := 0; i <= len(rel); i++ {
		if i == len(rel) || rel[i] == '/' {
			seg := rel[start:i]
			if seg == "" || seg == "." || seg == ".." {
				return false
			}
			for j := 0; j < len(seg); j++ {
				c := seg[j]
				if c == '\\' || c < 0x20 || c == 0x7f {
					return false
				}
			}
			start = i + 1
		}
	}
	return true
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func parseJSONMap(data []byte, code string) (map[string]any, *Error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, errf(code, "invalid JSON: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errf(code, "trailing data after JSON value")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errf(code, "JSON value must be an object")
	}
	return m, nil
}

func keysEqual(m map[string]any, wanted ...string) bool {
	if len(m) != len(wanted) {
		return false
	}
	for _, k := range wanted {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}

func getString(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func getInt64(m map[string]any, key string) (int64, bool) {
	v, ok := m[key]
	if !ok {
		return 0, false
	}
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := parseInt(n.String())
	if err != nil {
		return 0, false
	}
	return i, true
}

func parseInt(s string) (int64, error) {
	if s == "" || strings.ContainsAny(s, ".eE") {
		return 0, fmt.Errorf("not an integer")
	}
	var out int64
	neg := false
	i := 0
	if s[0] == '-' {
		neg = true
		i = 1
	}
	if i >= len(s) {
		return 0, fmt.Errorf("empty integer")
	}
	for ; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("not an integer")
		}
		out = out*10 + int64(c-'0')
	}
	if neg {
		out = -out
	}
	return out, nil
}

func parseBaseFiles(v any) ([]fileEntry, *Error) {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil, errf("invalid_header", "base.files must be a non-empty array")
	}
	if len(arr) > maxFiles {
		return nil, errf("invalid_header", "base.files exceeds limit")
	}
	out := make([]fileEntry, 0, len(arr))
	seen := map[string]bool{}
	prev := ""
	for i, raw := range arr {
		m, ok := raw.(map[string]any)
		if !ok || !keysEqual(m, "path", "size", "sha256") {
			return nil, errf("invalid_header", "base.files[%d] invalid", i)
		}
		path, ok := getString(m, "path")
		if !ok || !safeRelPath(path) {
			return nil, errf("unsafe_path", "base.files[%d] unsafe path", i)
		}
		if seen[path] {
			return nil, errf("invalid_header", "base.files[%d] duplicate path", i)
		}
		seen[path] = true
		if prev != "" && path <= prev {
			return nil, errf("invalid_header", "base.files not sorted")
		}
		prev = path
		size, ok := getInt64(m, "size")
		if !ok || size < 0 {
			return nil, errf("invalid_header", "base.files[%d] invalid size", i)
		}
		sha, ok := getString(m, "sha256")
		if !ok || !isLowerHex64(sha) {
			return nil, errf("invalid_header", "base.files[%d] invalid sha256", i)
		}
		out = append(out, fileEntry{Path: path, Size: size, SHA256: sha})
	}
	return out, nil
}

func parseTargetFiles(v any, base map[string]fileEntry) ([]targetEntry, int, int64, *Error) {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil, 0, 0, errf("invalid_header", "target.files must be a non-empty array")
	}
	if len(arr) > maxFiles {
		return nil, 0, 0, errf("invalid_header", "target.files exceeds limit")
	}
	out := make([]targetEntry, 0, len(arr))
	seen := map[string]bool{}
	prev := ""
	totalOps := 0
	var totalInserts int64
	hasManifest := false
	for i, raw := range arr {
		m, ok := raw.(map[string]any)
		if !ok || !keysEqual(m, "path", "size", "sha256", "recipe") {
			return nil, 0, 0, errf("invalid_header", "target.files[%d] invalid", i)
		}
		path, ok := getString(m, "path")
		if !ok || !safeRelPath(path) {
			return nil, 0, 0, errf("unsafe_path", "target.files[%d] unsafe path", i)
		}
		if seen[path] {
			return nil, 0, 0, errf("invalid_header", "target.files[%d] duplicate path", i)
		}
		seen[path] = true
		if prev != "" && path <= prev {
			return nil, 0, 0, errf("invalid_header", "target.files not sorted")
		}
		prev = path
		if path == "manifest.json" {
			hasManifest = true
		}
		size, ok := getInt64(m, "size")
		if !ok || size < 0 {
			return nil, 0, 0, errf("invalid_header", "target.files[%d] invalid size", i)
		}
		sha, ok := getString(m, "sha256")
		if !ok || !isLowerHex64(sha) {
			return nil, 0, 0, errf("invalid_header", "target.files[%d] invalid sha256", i)
		}
		recipeRaw, ok := m["recipe"].([]any)
		if !ok || len(recipeRaw) == 0 {
			return nil, 0, 0, errf("invalid_header", "target.files[%d] recipe invalid", i)
		}
		opList := make([]op, 0, len(recipeRaw))
		var covered int64
		for j, r := range recipeRaw {
			totalOps++
			if totalOps > maxOps {
				return nil, 0, 0, errf("invalid_header", "delta op count exceeds limit")
			}
			om, ok := r.(map[string]any)
			if !ok {
				return nil, 0, 0, errf("invalid_header", "target.files[%d].recipe[%d] invalid", i, j)
			}
			kind, ok := getString(om, "op")
			if !ok {
				return nil, 0, 0, errf("invalid_header", "target.files[%d].recipe[%d] missing op", i, j)
			}
			switch kind {
			case "copy":
				if !keysEqual(om, "op", "source", "offset", "length") {
					return nil, 0, 0, errf("invalid_header", "copy op has missing/extra keys")
				}
				src, ok := getString(om, "source")
				if !ok || !safeRelPath(src) {
					return nil, 0, 0, errf("unsafe_path", "copy op unsafe source")
				}
				off, ok1 := getInt64(om, "offset")
				length, ok2 := getInt64(om, "length")
				if !ok1 || !ok2 || off < 0 || length < 0 {
					return nil, 0, 0, errf("invalid_header", "copy op invalid range")
				}
				bf, exists := base[src]
				if !exists || off > bf.Size || length > bf.Size-off {
					return nil, 0, 0, errf("base_mismatch", "copy source/range invalid")
				}
				covered += length
				opList = append(opList, op{Op: kind, Source: src, Offset: off, Length: length})
			case "insert":
				if !keysEqual(om, "op", "size", "sha256") {
					return nil, 0, 0, errf("invalid_header", "insert op has missing/extra keys")
				}
				sz, ok1 := getInt64(om, "size")
				ih, ok2 := getString(om, "sha256")
				if !ok1 || sz < 0 || !ok2 || !isLowerHex64(ih) {
					return nil, 0, 0, errf("invalid_header", "insert op invalid")
				}
				totalInserts += sz
				if totalInserts > maxInsertBytes {
					return nil, 0, 0, errf("size_mismatch", "delta insert payload exceeds limit")
				}
				covered += sz
				opList = append(opList, op{Op: kind, Size: sz, SHA256: ih})
			default:
				return nil, 0, 0, errf("invalid_header", "unknown delta op %q", kind)
			}
		}
		if covered != size {
			return nil, 0, 0, errf("size_mismatch", "recipe size mismatch for %s", path)
		}
		out = append(out, targetEntry{fileEntry: fileEntry{Path: path, Size: size, SHA256: sha}, Recipe: opList})
	}
	if !hasManifest {
		return nil, 0, 0, errf("manifest_mismatch", "delta has no manifest.json target entry")
	}
	return out, totalOps, totalInserts, nil
}

func parseHeader(headerBytes []byte, opts Options) (*Header, []targetEntry, int, int64, *Error) {
	raw, perr := parseJSONMap(headerBytes, "invalid_header")
	if perr != nil {
		return nil, nil, 0, 0, perr
	}
	canon, err := canonical.JSON(raw)
	if err != nil || !bytes.Equal(canon, headerBytes) {
		return nil, nil, 0, 0, errf("invalid_header", "delta header is not canonical JSON")
	}
	if !keysEqual(raw, "format", "sig_alg", "app_id", "api_version", "architecture",
		"base", "target", "chunking") {
		return nil, nil, 0, 0, errf("invalid_header", "delta header has missing/extra keys")
	}
	h := &Header{}
	var ok bool
	h.Format, _ = getString(raw, "format")
	if h.Format != "gpd-1" {
		return nil, nil, 0, 0, errf("unsupported_format", "unsupported delta format %q", h.Format)
	}
	h.SigAlg, _ = getString(raw, "sig_alg")
	if h.SigAlg != "ed25519" {
		return nil, nil, 0, 0, errf("invalid_header", "unsupported sig_alg %q", h.SigAlg)
	}
	h.AppID, ok = getString(raw, "app_id")
	if !ok || !safeAppID(h.AppID) {
		return nil, nil, 0, 0, errf("invalid_header", "invalid app_id")
	}
	api, ok := getInt64(raw, "api_version")
	if !ok || api < 1 || api > 1_000_000 {
		return nil, nil, 0, 0, errf("invalid_header", "invalid api_version")
	}
	h.APIVersion = int(api)
	h.Architecture, ok = getString(raw, "architecture")
	if !ok || h.Architecture == "" {
		return nil, nil, 0, 0, errf("invalid_header", "invalid architecture")
	}
	baseRaw, ok := raw["base"].(map[string]any)
	if !ok || !keysEqual(baseRaw, "version", "package_sha256", "merkle_root", "files") {
		return nil, nil, 0, 0, errf("invalid_header", "delta base invalid")
	}
	baseFiles, berr := parseBaseFiles(baseRaw["files"])
	if berr != nil {
		return nil, nil, 0, 0, berr
	}
	baseMap := make(map[string]fileEntry, len(baseFiles))
	for _, bf := range baseFiles {
		baseMap[bf.Path] = bf
	}
	targetRaw, ok := raw["target"].(map[string]any)
	if !ok {
		return nil, nil, 0, 0, errf("invalid_header", "delta target invalid")
	}
	allowedTarget := map[string]bool{"version": true, "package_sha256": true,
		"payload_size": true, "merkle_root": true, "installed_manifest": true,
		"files": true, "graphics": true}
	for k := range targetRaw {
		if !allowedTarget[k] {
			return nil, nil, 0, 0, errf("invalid_header", "delta target has extra key %s", k)
		}
	}
	for _, k := range []string{"version", "package_sha256", "payload_size", "merkle_root", "installed_manifest", "files"} {
		if _, exists := targetRaw[k]; !exists {
			return nil, nil, 0, 0, errf("invalid_header", "delta target missing %s", k)
		}
	}
	targetFiles, opCount, inserts, terr := parseTargetFiles(targetRaw["files"], baseMap)
	if terr != nil {
		return nil, nil, 0, 0, terr
	}

	parseSide := func(m map[string]any, label string) (string, string, string, *Error) {
		v, ok := getString(m, "version")
		if !ok || v == "" || len(v) > versionStringMax || !safeVersion(v) {
			return "", "", "", errf("invalid_header", "invalid %s.version", label)
		}
		sha, ok := getString(m, "package_sha256")
		if !ok || !isLowerHex64(sha) {
			return "", "", "", errf("invalid_header", "invalid %s.package_sha256", label)
		}
		mr, ok := getString(m, "merkle_root")
		if !ok || !isLowerHex64(mr) {
			return "", "", "", errf("invalid_header", "invalid %s.merkle_root", label)
		}
		return v, sha, mr, nil
	}
	h.BaseVersion, h.BaseSHA256, h.BaseMerkle, perr = parseSide(baseRaw, "base")
	if perr != nil {
		return nil, nil, 0, 0, perr
	}
	h.TargetVersion, h.TargetSHA256, h.TargetMerkle, perr = parseSide(targetRaw, "target")
	if perr != nil {
		return nil, nil, 0, 0, perr
	}
	payload, ok := getInt64(targetRaw, "payload_size")
	if !ok || payload < 1 {
		return nil, nil, 0, 0, errf("invalid_header", "invalid target.payload_size")
	}
	var payloadSum int64
	for _, tf := range targetFiles {
		payloadSum += tf.Size
		if payloadSum < 0 || payloadSum > maxInsertBytes*2 {
			return nil, nil, 0, 0, errf("size_mismatch", "target payload overflow")
		}
	}
	if payloadSum != payload {
		return nil, nil, 0, 0, errf("size_mismatch", "target.payload_size mismatch")
	}
	h.PayloadSize = payload
	manifest, ok := targetRaw["installed_manifest"].(map[string]any)
	if !ok {
		return nil, nil, 0, 0, errf("invalid_manifest", "installed_manifest must be an object")
	}
	mid, _ := getString(manifest, "id")
	if mid != h.AppID {
		return nil, nil, 0, 0, errf("manifest_mismatch", "installed_manifest id != app_id")
	}
	if g, ok := getString(targetRaw, "graphics"); ok {
		h.Graphics = g
	} else if _, present := targetRaw["graphics"]; present {
		return nil, nil, 0, 0, errf("invalid_header", "invalid target.graphics")
	}
	chunk, ok := raw["chunking"].(map[string]any)
	if !ok || !keysEqual(chunk, "algorithm", "min", "avg", "max") {
		return nil, nil, 0, 0, errf("invalid_header", "delta chunking invalid")
	}
	alg, _ := getString(chunk, "algorithm")
	if alg != "cdc-gear64" {
		return nil, nil, 0, 0, errf("invalid_header", "unsupported chunking algorithm")
	}
	for _, k := range []string{"min", "avg", "max"} {
		v, ok := getInt64(chunk, k)
		if !ok || v < 1024 {
			return nil, nil, 0, 0, errf("invalid_header", "invalid chunking %s", k)
		}
	}
	h.FileCount = len(targetFiles)
	h.OpCount = opCount
	h.InsertTotal = inserts
	return h, targetFiles, opCount, inserts, nil
}

func safeAppID(s string) bool {
	if len(s) == 0 || len(s) >= 128 || strings.Contains(s, "..") {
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
	return true
}

func safeVersion(s string) bool {
	if len(s) == 0 || len(s) > versionStringMax {
		return false
	}
	c := s[0]
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c = s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '_' || c == '+' || c == '-') {
			return false
		}
	}
	return true
}

// VerifyFile parses and verifies a .gpd delta package.
func VerifyFile(path string, opts Options) (*Result, *Error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errf("invalid_structure", "cannot open delta: %v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, errf("invalid_structure", "cannot stat delta: %v", err)
	}
	size := st.Size()
	if opts.MaxUploadBytes > 0 && size > opts.MaxUploadBytes {
		return nil, errf("delta_too_large", "delta exceeds upload limit")
	}
	if size < 8 {
		return nil, errf("unsupported_format", "unsupported delta format (bad magic)")
	}
	var prefix [8]byte
	if _, err := io.ReadFull(f, prefix[:]); err != nil {
		return nil, errf("invalid_structure", "truncated delta")
	}
	if string(prefix[:4]) != magic {
		return nil, errf("unsupported_format", "unsupported delta format (bad magic)")
	}
	headerLen := binary.LittleEndian.Uint32(prefix[4:8])
	if headerLen == 0 || headerLen > headerMax || int64(8)+int64(headerLen) > size {
		return nil, errf("invalid_structure", "invalid delta header length")
	}
	headerBytes := make([]byte, headerLen)
	if _, err := io.ReadFull(f, headerBytes); err != nil {
		return nil, errf("invalid_structure", "truncated delta header")
	}
	header, targetFiles, _, inserts, perr := parseHeader(headerBytes, opts)
	if perr != nil {
		return nil, perr
	}
	blobsStart := int64(8) + int64(headerLen)
	trailerStart := size - (4 + sigLen)
	if trailerStart < blobsStart {
		return nil, errf("invalid_structure", "delta truncated")
	}
	if trailerStart-blobsStart != inserts {
		return nil, errf("size_mismatch", "delta payload size does not match recipes")
	}
	if _, err := f.Seek(trailerStart, io.SeekStart); err != nil {
		return nil, errf("invalid_structure", "cannot seek delta trailer")
	}
	var trailer [4 + sigLen]byte
	if _, err := io.ReadFull(f, trailer[:]); err != nil {
		return nil, errf("invalid_structure", "truncated delta signature")
	}
	if binary.LittleEndian.Uint32(trailer[:4]) != sigLen {
		return nil, errf("invalid_structure", "invalid delta signature length")
	}
	signature := trailer[4:]
	if len(opts.AllowedPublicKeys) == 0 {
		return nil, errf("invalid_signature", "no trusted package public keys configured")
	}
	fingerprint := ""
	for _, pub := range opts.AllowedPublicKeys {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, errf("invalid_structure", "cannot seek delta")
		}
		if ed25519stream.VerifyStream(pub, signature, io.LimitReader(f, trailerStart)) {
			fingerprint = keys.Fingerprint(pub)
			break
		}
	}
	if fingerprint == "" {
		return nil, errf("invalid_signature", "delta signature verification failed")
	}
	// Compatibility.
	if opts.MaxAPIVersion > 0 && header.APIVersion > opts.MaxAPIVersion {
		return nil, errf("api_too_new", "delta requires api_version %d > supported %d", header.APIVersion, opts.MaxAPIVersion)
	}
	if len(opts.AllowedArchitectures) > 0 {
		okArch := false
		for _, a := range opts.AllowedArchitectures {
			if header.Architecture == a {
				okArch = true
				break
			}
		}
		if !okArch {
			return nil, errf("arch_mismatch", "delta architecture %q is not supported", header.Architecture)
		}
	}
	// Verify insert blobs in recipe order.
	if _, err := f.Seek(blobsStart, io.SeekStart); err != nil {
		return nil, errf("invalid_structure", "cannot seek delta payload")
	}
	buf := make([]byte, chunkSize)
	consumed := int64(0)
	for _, tf := range targetFiles {
		for _, o := range tf.Recipe {
			if o.Op != "insert" {
				continue
			}
			h := sha256.New()
			left := o.Size
			for left > 0 {
				want := int64(len(buf))
				if left < want {
					want = left
				}
				n, err := io.ReadFull(f, buf[:want])
				if err != nil {
					return nil, errf("invalid_structure", "truncated delta insert blob")
				}
				h.Write(buf[:n])
				left -= int64(n)
				consumed += int64(n)
			}
			if hex.EncodeToString(h.Sum(nil)) != o.SHA256 {
				return nil, errf("hash_mismatch", "delta insert blob hash mismatch")
			}
		}
	}
	if consumed != inserts {
		return nil, errf("size_mismatch", "delta insert stream mismatch")
	}
	// Whole delta digest for storage metadata.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, errf("invalid_structure", "cannot seek delta")
	}
	whole := sha256.New()
	if _, err := io.Copy(whole, f); err != nil {
		return nil, errf("invalid_structure", "cannot hash delta")
	}
	return &Result{
		Path:           path,
		Size:           size,
		SHA256:         hex.EncodeToString(whole.Sum(nil)),
		Header:         *header,
		KeyFingerprint: fingerprint,
	}, nil
}

// ── signed deltas-v1 index ────────────────────────────────────────────────

// IndexItem is one entry in the signed deltas.json index.
type IndexItem struct {
	AppID       string `json:"app_id"`
	FromVersion string `json:"from_version"`
	FromSHA256  string `json:"from_sha256"`
	ToVersion   string `json:"to_version"`
	ToSHA256    string `json:"to_sha256"`
	Format      string `json:"format"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	URL         string `json:"url"`
}

// Index is the signed deltas-v1 document.
type Index struct {
	DeltasVersion int         `json:"deltas_version"`
	StoreID       string      `json:"store_id"`
	GeneratedAt   string      `json:"generated_at"`
	Items         []IndexItem `json:"items"`
	Signature     string      `json:"signature,omitempty"`
}

// BuildSigned builds the canonical signed deltas.json bytes.
func BuildSigned(storeID, generatedAt string, items []IndexItem, priv ed25519.PrivateKey) ([]byte, error) {
	if storeID == "" || generatedAt == "" {
		return nil, fmt.Errorf("store_id and generated_at are required")
	}
	sorted := append([]IndexItem(nil), items...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].AppID != sorted[j].AppID {
			return sorted[i].AppID < sorted[j].AppID
		}
		if sorted[i].FromVersion != sorted[j].FromVersion {
			return sorted[i].FromVersion < sorted[j].FromVersion
		}
		return sorted[i].ToVersion < sorted[j].ToVersion
	})
	itemTrees := make([]any, 0, len(sorted))
	for _, it := range sorted {
		itemTrees = append(itemTrees, map[string]any{
			"app_id":       it.AppID,
			"from_version": it.FromVersion,
			"from_sha256":  it.FromSHA256,
			"to_version":   it.ToVersion,
			"to_sha256":    it.ToSHA256,
			"format":       it.Format,
			"size":         it.Size,
			"sha256":       it.SHA256,
			"url":          it.URL,
		})
	}
	body := map[string]any{
		"deltas_version": 1,
		"store_id":       storeID,
		"generated_at":   generatedAt,
		"items":          itemTrees,
	}
	bodyBytes, err := canonical.JSON(body)
	if err != nil {
		return nil, err
	}
	sig := ed25519.Sign(priv, bodyBytes)
	full := make(map[string]any, len(body)+1)
	for k, v := range body {
		full[k] = v
	}
	full["signature"] = base64.StdEncoding.EncodeToString(sig)
	return canonical.JSON(full)
}

// VerifyIndex validates a signed deltas-v1 index and its store signature.
func VerifyIndex(raw []byte, pub ed25519.PublicKey) (*Index, *Error) {
	obj, perr := parseJSONMap(raw, "invalid_deltas_index")
	if perr != nil {
		return nil, perr
	}
	if !keysEqual(obj, "deltas_version", "store_id", "generated_at", "items", "signature") {
		return nil, errf("invalid_deltas_index", "deltas index has missing/extra keys")
	}
	sigB64, ok := getString(obj, "signature")
	if !ok || sigB64 == "" {
		return nil, errf("invalid_deltas_signature", "deltas index is unsigned")
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errf("invalid_deltas_signature", "invalid deltas index signature encoding")
	}
	body := make(map[string]any, len(obj)-1)
	for k, v := range obj {
		if k != "signature" {
			body[k] = v
		}
	}
	bodyBytes, err := canonical.JSON(body)
	if err != nil {
		return nil, errf("invalid_deltas_index", "cannot canonicalize deltas index")
	}
	if !ed25519.Verify(pub, bodyBytes, sig) {
		return nil, errf("invalid_deltas_signature", "deltas index signature verification failed")
	}
	// Re-marshal the canonical JSON into the typed Index for callers/tests.
	var idx Index
	if err := json.Unmarshal(bodyBytes, &idx); err != nil {
		return nil, errf("invalid_deltas_index", "cannot decode deltas index: %v", err)
	}
	idx.Signature = sigB64
	return &idx, nil
}
