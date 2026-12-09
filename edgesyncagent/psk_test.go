// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package edgesyncagent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/edgestore"
)

func TestRenewPSKMismatchOmitsPassphrases(t *testing.T) {
	const saved, server, next = "local-before-rotation", "server-after-rotation", "staged-for-next-cycle"
	dir := t.TempDir()
	primary := pskSecretPath(dir)
	if err := os.WriteFile(primary, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	a := NewAgent(edgestore.New(dir), &output)
	a.RequestPSKFunc = func(_, _, _, _, _, _ string) error {
		if err := os.WriteFile(primary, []byte(server), 0o600); err != nil {
			return err
		}
		return os.WriteFile(pskSecretExtraPath(dir), []byte(server+"\n"+next), 0o600)
	}

	p := &profile{serviceID: "service1", participantID: "part1"}
	if _, _, err := a.renewPSKAt80(p, "", "", "", "", dir); err != nil {
		t.Fatal(err)
	}
	detail := output.String()
	if !strings.Contains(detail, "server has already rotated") ||
		!strings.Contains(detail, "service=service1 participant=part1") {
		t.Error("renewal warning lacks rotation or profile details")
	}
	for _, passphrase := range []string{saved, server, next} {
		if strings.Contains(detail, passphrase) {
			t.Error("renewal warning contains a PSK")
		}
	}
}

func TestRollingPSKPermissions(t *testing.T) {
	store := edgestore.New(t.TempDir())
	a := NewAgent(store, io.Discard)
	p := a.getOrCreateProfile("svc", "part", "serial", "")
	p.domainTemplateID = "domain"
	dir := a.pskOutDir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	primary, extra, staged := pskSecretPath(dir), pskSecretExtraPath(dir), pskSecretTempPath(dir)
	// Model files already present from a previous version. The next slot is missing.
	for path, value := range map[string]string{primary: "old", extra: "old\nnext"} {
		if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checkMode := func(path string, mode os.FileMode) {
		t.Helper()
		if runtime.GOOS == "windows" {
			return // The shared privatefile tests check Windows ACLs.
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s mode = %o, want %o", filepath.Base(path), info.Mode().Perm(), mode)
		}
	}
	check := func(path, contents string, mode os.FileMode) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || string(data) != contents {
			t.Fatalf("unexpected %s contents (read error %v)", filepath.Base(path), err)
		}
		checkMode(path, mode)
	}
	if err := a.initializePSKFiles(p, dir, a.Now()); err != nil {
		t.Fatal(err)
	}
	check(staged, "next", 0o600)
	if err := os.Chmod(staged, 0o644); err != nil {
		t.Fatal(err)
	}
	const renewed = "renewed-next"
	a.RequestPSKFunc = func(_, _, _, _, _, _ string) error {
		return os.WriteFile(extra, []byte("old\n"+renewed), 0o600)
	}
	if _, _, err := a.renewPSKAt80(p, "", "", "", "", dir); err != nil {
		t.Fatal(err)
	}
	check(staged, renewed, 0o644)
	a.pskRotate(p)
	check(primary, renewed, 0o644)
	check(extra, "old", 0o644)
	a.pskCleanup(p)
	check(extra, "", 0o644)
	if err := a.persistState(p); err != nil {
		t.Fatal(err)
	}

	// Restart doesn't change the permissions on any existing PSK, including the idle staged key.
	restarted := NewAgent(store, io.Discard)
	restarted.LogFile = store.LogPath()
	if err := os.WriteFile(restarted.LogFile, []byte("previous run\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(restarted.LogFile, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := restarted.Run(ctx); err != nil {
		t.Fatal(err)
	}
	check(primary, renewed, 0o644)
	check(extra, "", 0o644)
	check(staged, renewed, 0o644)
	checkMode(restarted.LogFile, 0o600)

	// An offline rotation still recreates a missing primary from the staged key.
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	a.pskRotate(p)
	check(primary, renewed, 0o600)
}

func TestPSKCreationFailure(t *testing.T) {
	for _, keyPath := range []func(string) string{pskSecretPath, pskSecretExtraPath, pskSecretTempPath} {
		t.Run(keyPath(""), func(t *testing.T) {
			ffs := newFakeFS()
			a := buildTestAgent(t, ffs)
			a.RequestPSKFunc = func(_, _, _, _, _, dir string) error {
				if err := a.WritePSKFile(pskSecretPath(dir), []byte("old")); err != nil {
					return err
				}
				return a.WritePSKFile(pskSecretExtraPath(dir), []byte("old\nnext"))
			}
			first := a.getOrCreateProfile("svc", "first", "node1", "")
			first.domainTemplateID = "domain"
			dir := a.pskOutDir(first)
			write := a.WritePSKFile
			a.WritePSKFile = func(path string, key []byte) error {
				if path == keyPath(dir) {
					return os.ErrPermission
				}
				return write(path, key)
			}
			if err := a.fetchAndActivate(first, "", "https://device.test"); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("got %v, want permission failure", err)
			}
			if _, err := ffs.ReadFile(keyPath(dir)); !os.IsNotExist(err) {
				t.Fatal("key unexpectedly exists after failed creation")
			}
			a.WritePSKFile = write
			second := a.getOrCreateProfile("svc", "second", "node2", "")
			second.domainTemplateID = first.domain()
			if err := a.fetchAndActivate(second, "", "https://device.test"); err != nil {
				t.Fatal(err)
			}
			if !a.isDomainOwner(second) {
				t.Fatal("retrying participant did not claim the unfinished domain")
			}
			for path, want := range map[string]string{pskSecretPath(dir): "old", pskSecretExtraPath(dir): "next", pskSecretTempPath(dir): "next"} {
				if got, err := ffs.ReadFile(path); err != nil || string(got) != want {
					t.Errorf("retry did not complete %s", filepath.Base(path))
				}
			}
		})
	}
}
