//go:build unix

// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package privatefile

import (
	"os"
	"path/filepath"
	"testing"
)

func makeReadableByOthers(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertPrivate(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("permissions %o, want 0600", got)
	}
}

func accessSettings(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().String()
}

func TestFailedCreationLeavesNoLegacyKey(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "mode-probe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(probe, 0o600); err == nil && accessSettings(t, probe) == "-rw-------" {
		t.Skip("requires a temporary filesystem that cannot enforce mode 0600")
	}
	path := filepath.Join(dir, "new.key")
	for range 2 {
		if err := WriteFile(path, []byte("fixture")); err == nil {
			t.Fatal("created a key on a filesystem that could not enforce mode 0600")
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("failed creation left a destination for a retry: %v", err)
		}
	}
}

func TestRejectLogSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if f, err := OpenAppend(link); err == nil {
		f.Close()
		t.Fatal("OpenAppend accepted a symbolic link")
	}
	assertContents(t, target, "original")
}
