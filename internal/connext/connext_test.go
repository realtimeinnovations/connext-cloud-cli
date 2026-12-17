// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLicenseManagedInstallDetectionAndLicenseAvailability(t *testing.T) {
	install := createConnextInstall(t, t.TempDir(), "7.7.0", "rtiddsspy")
	writeVersions(t, install, `
<rti>
  <host>
    <installation_type>LM</installation_type>
  </host>
</rti>`)
	connextInstall := Install{Path: install, Version: "7.7.0"}
	if !IsLicenseManaged(connextInstall) {
		t.Fatal("expected LM installation")
	}
	if HasLicenseAvailable(connextInstall) {
		t.Fatal("did not expect license before writing one")
	}
	if err := WriteLicenseFile(connextInstall, []byte(validTestConnextLicense), nil); err != nil {
		t.Fatal(err)
	}
	if !HasLicenseAvailable(connextInstall) {
		t.Fatal("expected license file in installation directory")
	}
	nonLM := createConnextInstall(t, t.TempDir(), "7.7.0", "rtiddsspy")
	writeVersions(t, nonLM, `
<rti>
  <host>
    <installation_type>HOST</installation_type>
  </host>
</rti>`)
	if IsLicenseManaged(Install{Path: nonLM, Version: "7.7.0"}) {
		t.Fatal("did not expect non-LM installation")
	}
}

func createConnextInstall(t *testing.T, root string, version string, executables ...string) string {
	t.Helper()
	install := filepath.Join(root, "rti_connext_dds-"+version)
	binDir := filepath.Join(install, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, executable := range executables {
		if err := os.WriteFile(Executable(install, executable), []byte(""), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	canonical, err := filepath.EvalSymlinks(install)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func writeVersions(t *testing.T, install string, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(install, "rti_versions.xml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
