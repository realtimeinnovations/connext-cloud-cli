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

func TestKeyPrivateOnCreationOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "psk.key")
	if err := WriteFile(path, []byte("first key")); err != nil {
		t.Fatal(err)
	}
	assertPrivate(t, path)
	makeReadableByOthers(t, path)
	before := accessSettings(t, path)
	if f, err := createPrivate(path); !os.IsExist(err) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("exclusive publication returned %v", err)
	}
	assertContents(t, path, "first key")
	if err := WriteFile(path, []byte("next")); err != nil {
		t.Fatal(err)
	}
	if after := accessSettings(t, path); after != before {
		t.Fatalf("existing key permissions changed from %s to %s", before, after)
	}
	assertContents(t, path, "next")
}

func TestLogPrivateOnCreateAndAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	appendLine := func(line string) {
		t.Helper()
		f, err := OpenAppend(path)
		if err != nil {
			t.Fatal(err)
		}
		assertPrivate(t, path)
		if _, err := f.WriteString(line); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	appendLine("first\n")
	makeReadableByOthers(t, path)
	appendLine("second\n")
	assertContents(t, path, "first\nsecond\n")
}

func assertContents(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("got contents %q, want %q", got, want)
	}
}
