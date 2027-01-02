// SPDX-License-Identifier: AGPL-3.0-only

// Package storage implements the filesystem object store for marketplace packages.
package storage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// FS stores package files under <root>/packages and staging uploads under
// <root>/tmp.
type FS struct {
	root string
}

// NewFS creates the data directories if needed.
func NewFS(root string) (*FS, error) {
	if root == "" {
		return nil, errors.New("data directory is required")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	for _, d := range []string{filepath.Join(abs, "packages"), filepath.Join(abs, "tmp")} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, fmt.Errorf("create %s: %w", d, err)
		}
	}
	return &FS{root: abs}, nil
}

// Root returns the absolute data directory.
func (f *FS) Root() string { return f.root }

// TempFile creates a staging upload file under <root>/tmp.
func (f *FS) TempFile() (*os.File, error) {
	return os.CreateTemp(filepath.Join(f.root, "tmp"), "upload-*")
}

func safeRel(rel string) bool {
	if rel == "" || filepath.IsAbs(rel) || strings.Contains(rel, "\\") {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
		for i := 0; i < len(part); i++ {
			if part[i] < 0x20 {
				return false
			}
		}
	}
	return true
}

func (f *FS) abs(rel string) (string, error) {
	if !safeRel(rel) {
		return "", errors.New("unsafe storage path")
	}
	return filepath.Join(f.root, filepath.FromSlash(rel)), nil
}

// PutFile atomically moves an existing temp file into <root>/<rel>.
func (f *FS) PutFile(rel, tmpPath string) error {
	dst, err := f.abs(rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if srcInfo, err := os.Stat(tmpPath); err == nil {
		_ = os.Chmod(tmpPath, 0o644)
		_ = srcInfo
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(dst)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// WriteFile atomically writes data to <root>/<rel>.
func (f *FS) WriteFile(rel string, data []byte, mode os.FileMode) error {
	dst, err := f.abs(rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmp := filepath.Join(filepath.Dir(dst), ".tmp-"+hex.EncodeToString(rnd[:]))
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if d, err := os.Open(filepath.Dir(dst)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// Open opens a regular file under the data root for serving.
func (f *FS) Open(rel string) (*os.File, os.FileInfo, error) {
	p, err := f.abs(rel)
	if err != nil {
		return nil, nil, err
	}
	st, err := os.Lstat(p)
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, nil, errors.New("not a regular file")
	}
	file, err := os.Open(p)
	if err != nil {
		return nil, nil, err
	}
	return file, st, nil
}

// Remove deletes a file under the root (missing is fine).
func (f *FS) Remove(rel string) error {
	p, err := f.abs(rel)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// CopyFrom copies r to tmp and returns the temp path, size and sha256 hex later
// computed by the verifier. Caller removes the temp path on error.
func (f *FS) CopyFrom(r io.Reader, limit int64) (string, int64, error) {
	tf, err := f.TempFile()
	if err != nil {
		return "", 0, err
	}
	name := tf.Name()
	defer tf.Close()
	var n int64
	buf := make([]byte, 256*1024)
	for {
		chunk, rerr := r.Read(buf)
		if chunk > 0 {
			if limit > 0 && n+int64(chunk) > limit {
				_ = os.Remove(name)
				return "", 0, ErrTooLarge
			}
			if _, werr := tf.Write(buf[:chunk]); werr != nil {
				_ = os.Remove(name)
				return "", 0, werr
			}
			n += int64(chunk)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = os.Remove(name)
			return "", 0, rerr
		}
	}
	if err := tf.Sync(); err != nil {
		_ = os.Remove(name)
		return "", 0, err
	}
	return name, n, nil
}

// List returns the sorted base names of the regular files directly under <root>/<rel>.
// A missing directory yields an empty list (rel may be "" for the data root).
func (f *FS) List(rel string) ([]string, error) {
	dir := f.root
	if rel != "" {
		p, err := f.abs(rel)
		if err != nil {
			return nil, err
		}
		dir = p
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// ErrTooLarge is returned when an upload exceeds the configured limit.
var ErrTooLarge = errors.New("upload exceeds size limit")
