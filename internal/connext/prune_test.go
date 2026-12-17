// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPruneManagedInstallationPreservesRuntime(t *testing.T) {
	root := managedTestEnvironment(t)
	artifact, err := bundledInstaller(Platform())
	if err != nil {
		t.Fatal(err)
	}
	directory := writeManagedFixture(t, artifact.sharedPaths(root).Prefix, installerVersion)
	removed := []string{
		"doc", "lib", "third_party/protobuf-32.0", "third_party/protobuf-33.0",
		"resource/python_api", "resource/app/eclipse", "resource/app/node-18", "resource/app/node-20",
		"resource/app/app_support/system_designer", "resource/app/app_support/admin_console",
	}
	preserved := []string{
		"bin", "third_party/openssl-3", "resource/scripts", "resource/app/jre",
		"resource/app/lib", "resource/app/bin", "resource/app/node", "resource/app/app_support/rtiddsgen",
	}
	for _, name := range append(removed, preserved...) {
		path := filepath.Join(directory, filepath.FromSlash(name))
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "keep-or-remove"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{LicenseFileName, "resource/app/node-config.json"} {
		if err := os.WriteFile(filepath.Join(directory, filepath.FromSlash(file)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if warnings := pruneManagedInstallation(directory, artifact, DiscoveryOptions{}); len(warnings) != 0 {
			t.Fatal(warnings)
		}
	}
	for _, name := range removed {
		if _, err := os.Stat(filepath.Join(directory, filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Fatalf("not removed: %s", name)
		}
	}
	for _, name := range append(preserved, LicenseFileName, "rti_versions.xml", "resource/app/node-config.json") {
		if _, err := os.Stat(filepath.Join(directory, filepath.FromSlash(name))); err != nil {
			t.Fatalf("runtime content lost: %s", name)
		}
	}
}

func TestPruneRejectsExternalAndInvalidInstallations(t *testing.T) {
	root := managedTestEnvironment(t)
	artifact, err := bundledInstaller(Platform())
	if err != nil {
		t.Fatal(err)
	}
	external := writeManagedFixture(t, t.TempDir(), installerVersion)
	if warnings := pruneManagedInstallation(external, artifact, DiscoveryOptions{}); len(warnings) == 0 {
		t.Fatal("external installation accepted")
	}
	directory := writeManagedFixture(t, artifact.sharedPaths(root).Prefix, "7.6.0.1")
	if err := os.Mkdir(filepath.Join(directory, "doc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if warnings := pruneManagedInstallation(directory, artifact, DiscoveryOptions{}); len(warnings) == 0 {
		t.Fatal("invalid installation accepted")
	}
	if _, err := os.Stat(filepath.Join(directory, "doc")); err != nil {
		t.Fatal("invalid installation modified")
	}
}

func TestPruneDoesNotFollowSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires symlink privileges")
	}
	for name, child := range map[string]string{
		"doc": "manual", "resource": "app/eclipse", "third_party": "protobuf-33.0",
	} {
		t.Run(name, func(t *testing.T) {
			root := managedTestEnvironment(t)
			artifact, err := bundledInstaller(Platform())
			if err != nil {
				t.Fatal(err)
			}
			directory := writeManagedFixture(t, artifact.sharedPaths(root).Prefix, installerVersion)
			outside := t.TempDir()
			target := filepath.Join(outside, filepath.FromSlash(child))
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(directory, name)); err != nil {
				t.Fatal(err)
			}
			if warnings := pruneManagedInstallation(directory, artifact, DiscoveryOptions{}); len(warnings) == 0 {
				t.Fatal("expected symlink warning")
			}
			if _, err := os.Lstat(filepath.Join(directory, name)); err != nil {
				t.Fatal("removed symlink")
			}
			if _, err := os.Stat(target); err != nil {
				t.Fatal("followed symlink")
			}
		})
	}
}
