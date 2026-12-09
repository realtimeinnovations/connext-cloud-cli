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
	primary, extra, staged := pskSecretPath(dir), pskSecretExtraPath(dir), pskSecretTempPath(dir)
	requireOK := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(path, value string, mode os.FileMode) {
		t.Helper()
		data, err := os.ReadFile(path)
		requireOK(err)
		if string(data) != value {
			t.Fatalf("unexpected contents of %s", filepath.Base(path))
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(path)
			requireOK(err)
			if info.Mode().Perm() != mode {
				t.Errorf("%s mode = %o, want %o", filepath.Base(path), info.Mode().Perm(), mode)
			}
		}
	}

	requireOK(os.MkdirAll(dir, 0o755))
	for path, value := range map[string]string{primary: "old", extra: "old\nnext"} {
		requireOK(os.WriteFile(path, []byte(value), 0o644))
		requireOK(os.Chmod(path, 0o644)) // Model a legacy key independent of the test process's umask.
	}
	requireOK(a.initializePSKFiles(p, dir, a.Now()))
	check(staged, "next", 0o600)
	requireOK(os.Chmod(staged, 0o644))
	a.RequestPSKFunc = func(_, _, _, _, _, _ string) error { return os.WriteFile(extra, []byte("old\nrenewed"), 0o600) }
	_, _, err := a.renewPSKAt80(p, "", "", "", "", dir)
	requireOK(err)
	check(staged, "renewed", 0o644)
	a.pskRotate(p)
	check(primary, "renewed", 0o644)
	check(extra, "old", 0o644)
	a.pskCleanup(p)

	restarted := NewAgent(store, io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	requireOK(restarted.Run(ctx))
	restored, ok := restarted.profiles.Load(profileKey(p.domain(), p.participantID, p.serial))
	if !ok {
		t.Fatal("profile was not restored")
	}
	check(primary, "renewed", 0o644)
	check(extra, "", 0o644)
	check(staged, "renewed", 0o644)
	requireOK(os.Remove(primary))
	restarted.pskRotate(restored.(*profile))
	check(primary, "renewed", 0o600)
}

func TestPSKCreationFailure(t *testing.T) {
	for _, keyPath := range []func(string) string{pskSecretPath, pskSecretExtraPath, pskSecretTempPath} {
		t.Run(keyPath(""), func(t *testing.T) {
			ffs := newFakeFS()
			a := buildTestAgent(t, ffs)
			dir := a.Store.DomainDir("svc", "domain")
			denied := keyPath(dir)
			a.WriteFile = func(path string, data []byte, mode os.FileMode) error {
				if path == denied {
					return os.ErrPermission
				}
				return ffs.WriteFile(path, data, mode)
			}
			a.RequestPSKFunc = func(_, _, _, _, _, dir string) error {
				if err := a.WriteFile(pskSecretPath(dir), []byte("old"), 0o600); err != nil {
					return err
				}
				return a.WriteFile(pskSecretExtraPath(dir), []byte("old\nnext"), 0o600)
			}
			activate := func(participant string) (*profile, error) {
				p := a.getOrCreateProfile("svc", participant, "serial", "")
				p.domainTemplateID = "domain"
				return p, a.fetchAndActivate(p, "", "https://device.test")
			}
			if _, err := activate("first"); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("got %v, want permission failure", err)
			}
			denied = ""
			second, err := activate("second")
			if err != nil {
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
