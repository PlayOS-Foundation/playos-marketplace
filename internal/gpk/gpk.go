// SPDX-License-Identifier: AGPL-3.0-only

// Package gpk implements the PlayOS GPK1 package parser and verifier used by
// the hosted marketplace (mirrors playos_cli/package.py verify_package).
package gpk

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/canonical"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/ed25519stream"
	"github.com/PlayOS-Foundation/playos-marketplace/internal/keys"
)

const (
	magic     = "GPK1"
	headerMax = 16 * 1024 * 1024
	chunkSize = 1024 * 1024
	sigLen    = 64
	maxIcon   = 8 * 1024 * 1024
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

// FileEntry is one file blob described in the package header.
type FileEntry struct {
	Path   string
	Size   int64
	SHA256 string
}

// Header is the parsed GPK1 header.
type Header struct {
	Format       string
	AppID        string
	Type         string
	Version      string
	APIVersion   int
	Architecture string
	SigAlg       string
	MerkleRoot   string
	DataVersion  int
	Name         string
	Graphics     string
	Files        []FileEntry
}

// Manifest is the validated installed game manifest subset.
type Manifest struct {
	ID           string
	Name         string
	Version      string
	Executable   string
	Icon         string
	APIVersion   int
	Architecture string
	Description  string
	Graphics     string
	Raw          map[string]any
}

// Options configures verification.
type Options struct {
	AllowedPublicKeys    []ed25519.PublicKey
	MaxAPIVersion        int
	AllowedArchitectures []string
	MaxUploadBytes       int64
}

// Result is a verified package.
type Result struct {
	Path           string
	Size           int64
	SHA256         string
	Header         Header
	Manifest       Manifest
	ManifestBytes  []byte
	IconBytes      []byte
	KeyFingerprint string
	Filename       string
}

var safeIDRe = func(s string) bool {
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

var versionRe = func(s string) bool {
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

func validRelPath(rel string) bool {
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

func getString(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func getInt(m map[string]any, key string) (int, bool) {
	v, ok := m[key]
	if !ok {
		return 0, false
	}
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil || int64(int(i)) != i {
		return 0, false
	}
	return int(i), true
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
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil {
		return 0, false
	}
	return i, true
}

func getBool(m map[string]any, key string) (bool, bool) {
	v, ok := m[key]
	if !ok {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}

// VerifyFile parses and verifies a .gpk file.
func VerifyFile(path string, opts Options) (*Result, *Error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errf("invalid_structure", "cannot open package: %v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, errf("invalid_structure", "cannot stat package: %v", err)
	}
	size := st.Size()
	if opts.MaxUploadBytes > 0 && size > opts.MaxUploadBytes {
		return nil, errf("payload_too_large", "package exceeds upload limit")
	}
	if size < 8 {
		return nil, errf("unsupported_format", "unsupported package format (bad magic)")
	}
	var prefix [8]byte
	if _, err := io.ReadFull(f, prefix[:]); err != nil {
		return nil, errf("invalid_structure", "truncated package")
	}
	if string(prefix[:4]) != magic {
		return nil, errf("unsupported_format", "unsupported package format (bad magic)")
	}
	headerLen := binary.LittleEndian.Uint32(prefix[4:8])
	if headerLen == 0 || headerLen > headerMax {
		return nil, errf("invalid_structure", "invalid package header length")
	}
	if int64(8)+int64(headerLen) > size {
		return nil, errf("invalid_structure", "truncated package header")
	}
	headerBytes := make([]byte, headerLen)
	if _, err := io.ReadFull(f, headerBytes); err != nil {
		return nil, errf("invalid_structure", "truncated package header")
	}
	headerRaw, perr := parseJSONMap(headerBytes, "invalid_header")
	if perr != nil {
		return nil, perr
	}
	header, manifest, perr := parseHeader(headerRaw)
	if perr != nil {
		return nil, perr
	}

	blobsStart := int64(8) + int64(headerLen)
	trailerStart := size - (4 + sigLen)
	if trailerStart < blobsStart {
		return nil, errf("size_mismatch", "package is truncated (payload/signature)")
	}
	var total int64
	for _, e := range header.Files {
		total += e.Size
		if total < 0 {
			return nil, errf("size_mismatch", "package size overflow")
		}
	}
	if trailerStart-blobsStart != total {
		return nil, errf("size_mismatch", "size mismatch: header files total %d, payload %d", total, trailerStart-blobsStart)
	}
	if _, err := f.Seek(trailerStart, io.SeekStart); err != nil {
		return nil, errf("invalid_structure", "cannot seek package trailer")
	}
	var trailer [4 + sigLen]byte
	if _, err := io.ReadFull(f, trailer[:]); err != nil {
		return nil, errf("invalid_structure", "truncated package signature")
	}
	if binary.LittleEndian.Uint32(trailer[:4]) != sigLen {
		return nil, errf("invalid_structure", "invalid signature length")
	}
	signature := trailer[4:]
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, errf("invalid_structure", "cannot seek package")
	}
	if len(opts.AllowedPublicKeys) == 0 {
		return nil, errf("invalid_signature", "no trusted package public keys configured")
	}
	keyFingerprint := ""
	for _, pub := range opts.AllowedPublicKeys {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, errf("invalid_structure", "cannot seek package")
		}
		reader := io.LimitReader(f, trailerStart)
		if ed25519stream.VerifyStream(pub, signature, reader) {
			keyFingerprint = keys.Fingerprint(pub)
			break
		}
	}
	if keyFingerprint == "" {
		return nil, errf("invalid_signature", "package signature verification failed")
	}

	// Compatibility checks.
	if opts.MaxAPIVersion > 0 && header.APIVersion > opts.MaxAPIVersion {
		return nil, errf("api_too_new", "package requires api_version %d > supported %d", header.APIVersion, opts.MaxAPIVersion)
	}
	if opts.MaxAPIVersion > 0 && manifest.APIVersion > opts.MaxAPIVersion {
		return nil, errf("api_too_new", "manifest requires api_version %d > supported %d", manifest.APIVersion, opts.MaxAPIVersion)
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
			return nil, errf("arch_mismatch", "package architecture %q is not supported", header.Architecture)
		}
	}

	// Stream file blobs: per-file SHA-256, Merkle leaves, manifest blob.
	hashes := make(map[string]string, len(header.Files))
	fileIndex := make(map[string]int, len(header.Files))
	for i, e := range header.Files {
		fileIndex[e.Path] = i
	}
	var manifestBlob []byte
	leaves := make([][]byte, 0, len(header.Files))
	if _, err := f.Seek(blobsStart, io.SeekStart); err != nil {
		return nil, errf("invalid_structure", "cannot seek package payload")
	}
	buf := make([]byte, chunkSize)
	for _, e := range header.Files {
		fh := sha256.New()
		lh := sha256.New()
		lh.Write([]byte(e.Path))
		lh.Write([]byte{0})
		var keep *bytes.Buffer
		if e.Path == "manifest.json" {
			if e.Size > headerMax {
				return nil, errf("invalid_manifest", "manifest.json too large")
			}
			keep = &bytes.Buffer{}
		}
		left := e.Size
		for left > 0 {
			want := int64(len(buf))
			if left < want {
				want = left
			}
			n, err := io.ReadFull(f, buf[:want])
			if err != nil {
				return nil, errf("size_mismatch", "size mismatch for %s", e.Path)
			}
			fh.Write(buf[:n])
			lh.Write(buf[:n])
			if keep != nil {
				keep.Write(buf[:n])
			}
			left -= int64(n)
		}
		got := hex.EncodeToString(fh.Sum(nil))
		if got != e.SHA256 {
			return nil, errf("hash_mismatch", "SHA-256 mismatch for %s", e.Path)
		}
		hashes[e.Path] = got
		leaves = append(leaves, lh.Sum(nil))
		if keep != nil {
			manifestBlob = keep.Bytes()
		}
	}
	if len(leaves) == 0 {
		return nil, errf("invalid_header", "package files must be non-empty")
	}
	root, perr := merkleRoot(leaves)
	if perr != nil {
		return nil, perr
	}
	if root != header.MerkleRoot {
		return nil, errf("bad_merkle", "Merkle root mismatch")
	}
	expectedManifest, cerr := canonical.JSON(manifest.Raw)
	if cerr != nil {
		return nil, errf("invalid_manifest", "cannot canonicalize manifest: %v", cerr)
	}
	if !bytes.Equal(manifestBlob, expectedManifest) {
		return nil, errf("manifest_mismatch", "manifest.json in package differs from installed_manifest")
	}

	// Icon extraction (optional).
	var iconBytes []byte
	if manifest.Icon != "" {
		idx, ok := fileIndex[manifest.Icon]
		if !ok {
			return nil, errf("invalid_manifest", "manifest icon not in package: %s", manifest.Icon)
		}
		entry := header.Files[idx]
		if entry.Size > maxIcon {
			return nil, errf("invalid_manifest", "manifest icon too large")
		}
		offset := blobsStart
		for _, e := range header.Files {
			if e.Path == manifest.Icon {
				break
			}
			offset += e.Size
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, errf("invalid_structure", "cannot seek icon")
		}
		iconBytes = make([]byte, entry.Size)
		if _, err := io.ReadFull(f, iconBytes); err != nil {
			return nil, errf("size_mismatch", "cannot read icon")
		}
	}

	// Whole-file SHA-256.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, errf("invalid_structure", "cannot seek package")
	}
	whole := sha256.New()
	if _, err := io.Copy(whole, f); err != nil {
		return nil, errf("invalid_structure", "cannot hash package")
	}
	fileSHA := hex.EncodeToString(whole.Sum(nil))

	return &Result{
		Path:           path,
		Size:           size,
		SHA256:         fileSHA,
		Header:         header,
		Manifest:       manifest,
		ManifestBytes:  manifestBlob,
		IconBytes:      iconBytes,
		KeyFingerprint: keyFingerprint,
		Filename:       header.AppID + "-" + header.Version + ".gpk",
	}, nil
}

func parseHeader(raw map[string]any) (Header, Manifest, *Error) {
	var h Header
	var m Manifest
	required := []string{"format", "app_id", "type", "version", "api_version",
		"architecture", "installed_manifest", "files", "merkle_root", "sig_alg"}
	for _, k := range required {
		if _, ok := raw[k]; !ok {
			return h, m, errf("invalid_header", "package header missing field: %s", k)
		}
	}
	var ok bool
	if h.Format, ok = getString(raw, "format"); !ok || h.Format != "gpk-1" {
		if s, _ := getString(raw, "format"); s != "gpk-1" {
			return h, m, errf("unsupported_format", "unsupported package format: %q", s)
		}
		return h, m, errf("invalid_header", "invalid format field")
	}
	if h.AppID, ok = getString(raw, "app_id"); !ok || !safeIDRe(h.AppID) {
		return h, m, errf("invalid_header", "invalid app_id in package header")
	}
	if h.Type, ok = getString(raw, "type"); !ok || h.Type != "game" {
		if s, _ := getString(raw, "type"); s != "game" && s != "" {
			return h, m, errf("unsupported_type", "unsupported package type: %q", s)
		}
		return h, m, errf("invalid_header", "invalid type in package header")
	}
	if h.Version, ok = getString(raw, "version"); !ok || !versionRe(h.Version) {
		return h, m, errf("invalid_header", "invalid version in package header")
	}
	if h.APIVersion, ok = getInt(raw, "api_version"); !ok || h.APIVersion < 1 {
		return h, m, errf("invalid_header", "invalid api_version in package header")
	}
	if h.Architecture, ok = getString(raw, "architecture"); !ok || h.Architecture == "" {
		return h, m, errf("invalid_header", "invalid architecture in package header")
	}
	if h.SigAlg, ok = getString(raw, "sig_alg"); !ok || h.SigAlg != "ed25519" {
		return h, m, errf("invalid_header", "unsupported sig_alg")
	}
	if h.MerkleRoot, ok = getString(raw, "merkle_root"); !ok || !isLowerHex64(h.MerkleRoot) {
		return h, m, errf("invalid_header", "invalid merkle_root in package header")
	}
	if _, present := raw["data_version"]; present {
		if h.DataVersion, ok = getInt(raw, "data_version"); !ok || h.DataVersion < 1 {
			return h, m, errf("invalid_header", "invalid data_version in package header")
		}
	}
	if _, present := raw["name"]; present {
		if h.Name, ok = getString(raw, "name"); !ok {
			return h, m, errf("invalid_header", "invalid name in package header")
		}
	}
	if _, present := raw["graphics"]; present {
		if h.Graphics, ok = getString(raw, "graphics"); !ok {
			return h, m, errf("invalid_header", "invalid graphics in package header")
		}
	}

	filesRaw, ok := raw["files"].([]any)
	if !ok || len(filesRaw) == 0 {
		return h, m, errf("invalid_header", "package files must be a non-empty array")
	}
	seen := make(map[string]bool, len(filesRaw))
	paths := make([]string, 0, len(filesRaw))
	files := make([]FileEntry, 0, len(filesRaw))
	for i, item := range filesRaw {
		obj, ok := item.(map[string]any)
		if !ok {
			return h, m, errf("invalid_header", "package files[%d] must be an object", i)
		}
		if len(obj) != 3 {
			return h, m, errf("invalid_header", "package files[%d] has missing/extra keys", i)
		}
		path, okP := getString(obj, "path")
		sz, okS := getInt64(obj, "size")
		sha, okH := getString(obj, "sha256")
		if !okP || !okS || !okH {
			return h, m, errf("invalid_header", "package files[%d] has invalid fields", i)
		}
		if !validRelPath(path) {
			return h, m, errf("unsafe_path", "unsafe path in package: %q", path)
		}
		if seen[path] {
			return h, m, errf("duplicate_path", "duplicate path in package: %s", path)
		}
		seen[path] = true
		if sz < 0 {
			return h, m, errf("invalid_header", "invalid size for %s", path)
		}
		if !isLowerHex64(sha) {
			return h, m, errf("invalid_header", "invalid sha256 for %s", path)
		}
		paths = append(paths, path)
		files = append(files, FileEntry{Path: path, Size: sz, SHA256: sha})
	}
	sorted := append([]string(nil), paths...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	for i := range paths {
		if paths[i] != sorted[i] {
			return h, m, errf("invalid_header", "package files are not sorted by path")
		}
	}
	if !seen["manifest.json"] {
		return h, m, errf("manifest_missing", "package has no manifest.json entry")
	}
	h.Files = files

	installedRaw, ok := raw["installed_manifest"]
	if !ok {
		return h, m, errf("invalid_manifest", "installed_manifest must be an object")
	}
	installed, ok := installedRaw.(map[string]any)
	if !ok {
		return h, m, errf("invalid_manifest", "installed_manifest must be an object")
	}
	man, perr := validateManifest(installed, h.AppID, seen)
	if perr != nil {
		return h, m, perr
	}
	return h, man, nil
}

func validateManifest(m map[string]any, appID string, files map[string]bool) (Manifest, *Error) {
	var out Manifest
	out.Raw = m
	id, ok := getString(m, "id")
	if !ok || id != appID {
		return out, errf("manifest_mismatch", "installed_manifest id must equal app_id")
	}
	out.ID = id
	for _, key := range []string{"id", "name", "version", "executable", "architecture"} {
		v, ok := getString(m, key)
		if !ok || v == "" {
			return out, errf("invalid_manifest", "manifest requires non-empty %s", key)
		}
	}
	out.Name, _ = getString(m, "name")
	out.Version, _ = getString(m, "version")
	out.Executable, _ = getString(m, "executable")
	out.Architecture, _ = getString(m, "architecture")
	if !safeIDRe(out.ID) {
		return out, errf("invalid_manifest", "manifest id is not safe")
	}
	if !validRelPath(out.Executable) {
		return out, errf("unsafe_path", "manifest executable is not a safe relative path")
	}
	if !files[out.Executable] {
		return out, errf("invalid_manifest", "manifest executable not in package: %s", out.Executable)
	}
	if iconRaw, present := m["icon"]; present {
		icon, ok := iconRaw.(string)
		if !ok || !validRelPath(icon) {
			return out, errf("unsafe_path", "manifest icon is not a safe relative path")
		}
		if !files[icon] {
			return out, errf("invalid_manifest", "manifest icon not in package: %s", icon)
		}
		out.Icon = icon
	}
	api, ok := getInt(m, "api_version")
	if !ok || api < 1 {
		return out, errf("invalid_manifest", "manifest api_version must be an integer >= 1")
	}
	out.APIVersion = api
	if out.Architecture == "" {
		return out, errf("invalid_manifest", "manifest architecture is required")
	}
	for _, key := range []string{"graphics", "description"} {
		if v, present := m[key]; present {
			s, ok := v.(string)
			if !ok {
				return out, errf("invalid_manifest", "manifest %s must be a string", key)
			}
			if key == "graphics" {
				out.Graphics = s
			} else {
				out.Description = s
			}
		}
	}
	for _, key := range []string{"controllers", "network"} {
		if v, present := m[key]; present {
			if _, ok := v.(bool); !ok {
				return out, errf("invalid_manifest", "manifest %s must be a boolean", key)
			}
		}
	}
	return out, nil
}

func merkleRoot(leaves [][]byte) (string, *Error) {
	if len(leaves) == 0 {
		return "", errf("bad_merkle", "merkle tree requires at least one leaf")
	}
	level := make([][]byte, len(leaves))
	for i := range leaves {
		level[i] = append([]byte(nil), leaves[i]...)
	}
	for len(level) > 1 {
		next := make([][]byte, 0, (len(level)+1)/2)
		for i := 0; i+1 < len(level); i += 2 {
			h := sha256.New()
			h.Write(level[i])
			h.Write(level[i+1])
			next = append(next, h.Sum(nil))
		}
		if len(level)%2 == 1 {
			next = append(next, level[len(level)-1])
		}
		level = next
	}
	return hex.EncodeToString(level[0]), nil
}
