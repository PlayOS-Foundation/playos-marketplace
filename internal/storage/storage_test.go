// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFSStorage(t *testing.T) {
	root := t.TempDir()
	fs, err := NewFS(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFS(""); err == nil {
		t.Fatal("empty root accepted")
	}
	// CopyFrom and PutFile.
	tmp, n, err := fs.CopyFrom(strings.NewReader("hello world"), 100)
	if err != nil || n != 11 {
		t.Fatalf("CopyFrom: n=%d err=%v", n, err)
	}
	rel := "packages/com.example.app/1.0.0/com.example.app-1.0.0.gpk"
	if err := fs.PutFile(rel, tmp); err != nil {
		t.Fatal(err)
	}
	f, info, err := fs.Open(rel)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 11)
	if _, err := f.Read(buf); err != nil || string(buf) != "hello world" || info.Size() != 11 {
		t.Fatalf("open: %v %q", err, buf)
	}
	f.Close()
	// Too large.
	if _, _, err := fs.CopyFrom(strings.NewReader("0123456789"), 5); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("limit: %v", err)
	}
	// WriteFile / Remove.
	if err := fs.WriteFile("packages/a/1/icon.png", []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if f, _, err := fs.Open("packages/a/1/icon.png"); err != nil {
		t.Fatal(err)
	} else {
		f.Close()
	}
	if err := fs.Remove("packages/a/1/icon.png"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Remove("packages/a/1/icon.png"); err != nil {
		t.Fatal(err)
	}
	// Traversal/absolute/symlink rejection.
	for _, bad := range []string{"../escape", "/etc/passwd", "a/../b", "a/./b", "a//b", "", `a\b`} {
		if _, _, err := fs.Open(bad); err == nil {
			t.Fatalf("unsafe open %q accepted", bad)
		}
		if err := fs.WriteFile(bad, []byte("x"), 0o644); err == nil {
			t.Fatalf("unsafe write %q accepted", bad)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "packages", "sym"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "packages", "sym", "link")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fs.Open("packages/sym/link"); err == nil {
		t.Fatal("symlink open accepted")
	}
	if !bytes.Equal([]byte("ok"), []byte("ok")) {
		t.Fatal("unreachable")
	}
}
