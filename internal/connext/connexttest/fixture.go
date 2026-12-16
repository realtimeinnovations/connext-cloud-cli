// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

// Package connexttest builds shared runtime fixtures for CLI and doctor tests.
package connexttest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/connext"
)

// Home keeps Windows launchers and permission checks on the same platform.
// POSIX hosts use the Linux catalog so these tests also work on Intel Macs.
func Home(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("LOCALAPPDATA", home)
	oldHome, oldPlatform := connext.UserHomeDir, connext.Platform
	connext.UserHomeDir = func() (string, error) { return home, nil }
	connext.Platform = func() (string, string) {
		if runtime.GOOS == "windows" {
			return "windows", "amd64"
		}
		return "linux", "amd64"
	}
	t.Cleanup(func() { connext.UserHomeDir, connext.Platform = oldHome, oldPlatform })
	return home
}

// Seed writes a ready installation using the catalog's platform paths and digest.
func Seed(t *testing.T, version string, consumers ...string) string {
	t.Helper()
	status, err := connext.InspectSharedRuntime("")
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range status.Candidates {
		if candidate.Artifact.Version() != version {
			continue
		}
		dir := candidate.Install.Path
		if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"rtiroutingservice", "rticollectorservicelite", "rtiddsspy"} {
			if err := os.WriteFile(connext.Executable(dir, tool), []byte("launcher"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		xml := `<rti><host><base_version>` + version + `</base_version><install_dirname>rti_connext_dds-7.7.0</install_dirname></host></rti>`
		if err := os.WriteFile(filepath.Join(dir, "rti_versions.xml"), []byte(xml), 0o644); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(map[string]any{
			"schemaVersion": 1, "state": "ready", "sha256": candidate.Artifact.SHA256(), "consumers": consumers,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(dir), connext.InstallationOwnershipFile), data, 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Fatalf("missing runtime fixture for %s", version)
	return ""
}
