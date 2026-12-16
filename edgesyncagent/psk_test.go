// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package edgesyncagent

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/edgestore"
)

func TestRenewPSKMismatchOmitsPassphrases(t *testing.T) {
	const saved, server, next = "local-before-rotation", "server-after-rotation", "staged-for-next-cycle"
	var output bytes.Buffer
	a := NewAgent(edgestore.New(t.TempDir()), &output)
	p := a.getOrCreateProfile("service1", "part1", "serial", "")
	dir := a.pskOutDir(p)
	primary := filepath.Join(dir, "psk_secret.key")
	extra := filepath.Join(dir, "psk_secret_extra.key")
	staged := filepath.Join(dir, "psk_secret_temp.key")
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
	requireOK(os.WriteFile(primary, []byte(saved), 0o600))
	requireOK(os.WriteFile(extra, []byte(saved+"\ninitial-staged-key"), 0o600))
	requireOK(a.initializePSKFiles(p, dir, a.Now()))
	check(staged, "initial-staged-key", 0o600)
	requireOK(os.Chmod(staged, 0o644)) // Model a staged file from an earlier release.

	a.RequestPSKFunc = func(_, _, _, _, _, _ string) error {
		if err := os.WriteFile(primary, []byte(server), 0o600); err != nil {
			return err
		}
		return os.WriteFile(extra, []byte(server+"\n"+next), 0o600)
	}
	_, _, err := a.renewPSKAt80(p, "", "", "", "", dir)
	requireOK(err)
	check(staged, next, 0o644)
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

	requireOK(os.Remove(primary))
	a.pskRotate(p)
	check(primary, next, 0o600)
}

func TestFailedPSKProvisioningAllowsRetry(t *testing.T) {
	ffs := newFakeFS()
	a := buildTestAgent(t, ffs)
	staged := pskSecretTempPath(a.Store.DomainDir("svc", "domain"))
	a.RequestPSKFunc = func(_, _, _, _, _, dir string) error {
		return ffs.WriteFile(pskSecretExtraPath(dir), []byte("old\nnext"), 0o600)
	}
	a.WriteFile = func(path string, data []byte, mode os.FileMode) error {
		if path == staged {
			return os.ErrPermission
		}
		return ffs.WriteFile(path, data, mode)
	}
	activate := func(participant string) error {
		p := a.getOrCreateProfile("svc", participant, "serial", "")
		p.domainTemplateID = "domain"
		return a.fetchAndActivate(p, "", "https://device.test")
	}
	if err := activate("first"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("got %v, want permission failure", err)
	}
	a.WriteFile = ffs.WriteFile
	if err := activate("second"); err != nil {
		t.Fatal(err)
	}
	if got, err := ffs.ReadFile(staged); err != nil || string(got) != "next" {
		t.Fatal("second participant did not finish staging the next key")
	}
}
