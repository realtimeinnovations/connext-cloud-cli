// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package privatefile

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

func TestInheritedReaderACL(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("/bin/chmod", "+a", "group:everyone allow read,file_inherit,directory_inherit", dir).CombinedOutput(); err != nil {
		t.Fatalf("add fixture ACL: %v: %s", err, out)
	}
	readerACL := regexp.MustCompile(`(?m)^[ \t]*[0-9]+:[ \t]+group:everyone (?:inherited )?allow (?:[^,\r\n]+,)*read(?:,|[ \t]*$)`)
	hasReader := func(path string) bool {
		t.Helper()
		out, err := exec.Command("/bin/ls", "-led", path).CombinedOutput()
		if err != nil {
			t.Fatalf("list ACL: %v: %s", err, out)
		}
		return readerACL.Match(out)
	}
	legacy := filepath.Join(dir, "legacy")
	if err := os.WriteFile(legacy, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !hasReader(legacy) {
		t.Fatal("fixture did not inherit the ACL")
	}
	if err := WriteFile(legacy, []byte("replacement")); err != nil {
		t.Fatal(err)
	}
	if !hasReader(legacy) {
		t.Fatal("existing key lost the configured reader ACL")
	}
	fresh := filepath.Join(dir, "fresh")
	// Inspect the published inode before open/routine repair has an
	// opportunity to remove an ACL inherited at the destination path.
	f, err := createPrivate(fresh)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if hasReader(fresh) {
		t.Fatal("new file inherited the reader ACL")
	}
	f, err = OpenAppend(legacy)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if hasReader(legacy) {
		t.Fatal("existing log retained the reader ACL")
	}
}
