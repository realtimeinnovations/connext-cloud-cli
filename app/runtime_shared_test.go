// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package app

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/clierror"
	internalconnext "github.com/realtimeinnovations/connext-cloud-cli/internal/connext"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/update"
)

const (
	testLinux7701SHA = "21e29502a38c3d575a9d2f89cb1e5f7d3f6242fb26770fda7b70bbb1476031bc"
	testLinux7702SHA = "a28043822d14a13031c7bb23da88fce00c68480859cc8dc98648cb48056cb32e"
)

func newTestUpdater(version string) *update.Manager {
	mgr := update.New(nil, nil)
	mgr.CurrentVersion = func() string { return version }
	mgr.Platform = func() (string, string) { return "linux", "amd64" }
	return mgr
}

func seedSharedBuild(t *testing.T, home, version, sha, metadata string) string {
	t.Helper()
	prefix := filepath.Join(home, ".rti", "installations", version, sha[:12], "linux_x64")
	dir := filepath.Join(prefix, "rti_connext_dds-7.7.0")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"rtiroutingservice", "rticollectorservicelite", "rtiddsspy"} {
		if err := os.WriteFile(internalconnext.Executable(dir, tool), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "rti_versions.xml"), []byte(`<rti><host><base_version>`+version+`</base_version><install_dirname>rti_connext_dds-7.7.0</install_dirname></host></rti>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if metadata != "" {
		if err := os.WriteFile(filepath.Join(prefix, internalconnext.InstallationOwnershipFile), []byte(metadata), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLaunchRejectsRuntimeReleasedAfterSetup(t *testing.T) {
	home := t.TempDir()
	oldHome, oldPlatform := internalconnext.UserHomeDir, internalconnext.Platform
	internalconnext.UserHomeDir = func() (string, error) { return home, nil }
	internalconnext.Platform = func() (string, string) { return "linux", "amd64" }
	t.Cleanup(func() {
		internalconnext.UserHomeDir, internalconnext.Platform = oldHome, oldPlatform
	})

	// First-run setup saves the selection before launch acquires the use lock.
	dir := seedSharedBuild(t, home, "7.7.0.2", testLinux7702SHA, `{"schemaVersion":1,"state":"ready","sha256":"`+testLinux7702SHA+`","consumers":["rticloud","connext-studio"]}`)
	values := map[string]any{"runtime": map[string]any{"connext_home": dir}}
	options := internalconnext.DiscoveryOptions{ExecutableName: "rtiddsspy", MinVersion: "7.7.0.1"}
	if err := internalconnext.UninstallSharedRuntime("7.7.0.2", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := internalconnext.ValidateInstall(dir, options); err != nil {
		t.Fatalf("the other owner should have kept the runtime usable: %v", err)
	}

	_, lock, err := resolveAndLockRuntimeConnext(values, false, false, nil, options)
	if lock != nil {
		_ = lock.Release()
		t.Fatal("launch acquired a runtime that rticloud no longer owns")
	}
	if err == nil || !strings.Contains(err.Error(), "changed during startup") {
		t.Fatalf("expected a retryable startup error, got %v", err)
	}
	exclusive, err := internalconnext.TryAcquireRuntimeUseExclusive()
	if err != nil {
		t.Fatalf("failed launch leaked the use lock: %v", err)
	}
	defer exclusive.Release()
	status, err := internalconnext.InspectSharedRuntime(options.MinVersion)
	if err != nil || status.Selected == nil || status.SelectedOwned {
		t.Fatalf("launch should leave the other owner's runtime alone: %+v, %v", status, err)
	}
}

func TestUpdateCheckReportsRuntimeStatusOnDevBuildAndRemoteFailure(t *testing.T) {
	home := t.TempDir()
	oldHome, oldPlatform, oldMin := internalconnext.UserHomeDir, internalconnext.Platform, runtimeCheckMinVersion
	internalconnext.UserHomeDir = func() (string, error) { return home, nil }
	internalconnext.Platform = func() (string, string) { return "linux", "amd64" }
	t.Cleanup(func() {
		internalconnext.UserHomeDir, internalconnext.Platform, runtimeCheckMinVersion = oldHome, oldPlatform, oldMin
	})

	t.Run("dev-build-up-to-date", func(t *testing.T) {
		seedSharedBuild(t, home, "7.7.0.2", testLinux7702SHA, `{"schemaVersion":1,"state":"ready","sha256":"`+testLinux7702SHA+`","consumers":["rticloud"]}`)
		mgr := newTestUpdater("dev")
		rt := &Runtime{Updater: mgr}
		var out, errOut bytes.Buffer
		err := rt.RunUpdate(context.Background(), &out, &errOut, update.Options{CheckOnly: true})
		if err == nil {
			t.Fatal("expected dev build check error to be preserved")
		}
		if !strings.Contains(out.String(), "Connext runtime 7.7.0.2 is up to date.") {
			t.Fatalf("expected runtime status on dev build, got out=%q err=%v", out.String(), err)
		}
	})

	t.Run("remote-lookup-failure-still-prints-available-runtime", func(t *testing.T) {
		if err := os.RemoveAll(filepath.Join(home, ".rti", "installations")); err != nil {
			t.Fatal(err)
		}
		seedSharedBuild(t, home, "7.7.0.1", testLinux7701SHA, `{"schemaVersion":1,"state":"ready","sha256":"`+testLinux7701SHA+`","consumers":["rticloud"]}`)
		mgr := newTestUpdater("1.0.0")
		mgr.HTTPClient = &http.Client{Transport: setupTransport(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("network unreachable")
		})}
		rt := &Runtime{Updater: mgr}
		var out, errOut bytes.Buffer
		err := rt.RunUpdate(context.Background(), &out, &errOut, update.Options{CheckOnly: true})
		if err == nil {
			t.Fatal("expected remote lookup failure to be preserved")
		}
		if !strings.Contains(out.String(), "Connext runtime 7.7.0.2 is available.\nRun rticloud runtime update to install it.") {
			t.Fatalf("expected runtime availability hint despite remote error, got %q", out.String())
		}
	})

	t.Run("required-update-status", func(t *testing.T) {
		runtimeCheckMinVersion = func() string { return "8.1" }
		mgr := newTestUpdater("dev")
		rt := &Runtime{Updater: mgr}
		var out, errOut bytes.Buffer
		_ = rt.RunUpdate(context.Background(), &out, &errOut, update.Options{CheckOnly: true})
		if !strings.Contains(out.String(), "Connext runtime 8.1 or later is required.\nRun rticloud runtime update to install a compatible runtime.") {
			t.Fatalf("expected required-update status, got %q", out.String())
		}
		runtimeCheckMinVersion = oldMin
	})

	t.Run("damaged-runtime-status", func(t *testing.T) {
		if err := os.RemoveAll(filepath.Join(home, ".rti", "installations")); err != nil {
			t.Fatal(err)
		}
		seedSharedBuild(t, home, "7.7.0.1", testLinux7701SHA, `{bad json`)
		mgr := newTestUpdater("dev")
		rt := &Runtime{Updater: mgr}
		var out, errOut bytes.Buffer
		_ = rt.RunUpdate(context.Background(), &out, &errOut, update.Options{CheckOnly: true})
		if !strings.Contains(out.String(), "Found 7.7.0.1, but its installation metadata is invalid.\nRun rticloud runtime update to install 7.7.0.2.") {
			t.Fatalf("expected damaged runtime hint, got %q", out.String())
		}
	})
}

func TestNonInteractiveRequiredUpdateBlockedEvenWithSkipPreflight(t *testing.T) {
	home := t.TempDir()
	workDir := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, home)
	}
	for _, key := range []string{"NDDSHOME", "CONNEXTDDS_DIR", "RTI_LICENSE_FILE"} {
		t.Setenv(key, "")
	}
	oldHome, oldPlatform, oldGWMin, oldSpyMin := internalconnext.UserHomeDir, internalconnext.Platform, gatewayLaunchMinVersion, spyLaunchMinVersion
	internalconnext.UserHomeDir = func() (string, error) { return home, nil }
	internalconnext.Platform = func() (string, string) { return "linux", "amd64" }
	gatewayLaunchMinVersion = func() string { return "8.1" }
	spyLaunchMinVersion = func() string { return "8.1" }
	t.Cleanup(func() {
		internalconnext.UserHomeDir, internalconnext.Platform, gatewayLaunchMinVersion, spyLaunchMinVersion = oldHome, oldPlatform, oldGWMin, oldSpyMin
	})

	seedSharedBuild(t, home, "7.7.0.2", testLinux7702SHA, `{"schemaVersion":1,"state":"ready","sha256":"`+testLinux7702SHA+`","consumers":["rticloud"]}`)

	// Seed minimal local gateway & spy configs + artifacts so --skip-preflight reaches runtime resolution.
	setupWrite(t, filepath.Join(workDir, ".connext", "gateway.yaml"), "databus: db\ntemplates:\n  gateway: gw\n")
	setupWrite(t, filepath.Join(workDir, ".connext", "gateway", "routing", "gw.xml"), "<routing/>")
	setupWrite(t, filepath.Join(workDir, ".connext", "spy.yaml"), "databus: db\ntemplates:\n  app: app1\n")
	setupWrite(t, filepath.Join(workDir, ".connext", "spy", "app", "generated", "app1.qos.xml"), `<dds><qos_library name="l"><qos_profile name="p" is_default_qos="true"/></qos_library></dds>`)

	var out bytes.Buffer
	rt := NewRuntime(workDir, &out)
	rt.WithoutInteraction()

	gwErr := rt.RunGateway("text", true)
	if gwErr == nil || clierror.From(gwErr).Code != clierror.CodeConnextUpdateRequired {
		t.Fatalf("expected CONNEXT_UPDATE_REQUIRED from RunGateway --skip-preflight, got %v (code=%s)", gwErr, clierror.From(gwErr).Code)
	}
	if !strings.Contains(gwErr.Error(), "Connext runtime 8.1 or later is required. Found 7.7.0.2.") {
		t.Fatalf("unexpected gateway error text: %q", gwErr.Error())
	}

	spyErr := rt.RunSpy("text", true)
	if spyErr == nil || clierror.From(spyErr).Code != clierror.CodeConnextUpdateRequired {
		t.Fatalf("expected CONNEXT_UPDATE_REQUIRED from RunSpy --skip-preflight, got %v (code=%s)", spyErr, clierror.From(spyErr).Code)
	}
}

func TestIdleGatewayAndSpyReachRepairPromptWhileDamaged(t *testing.T) {
	home := t.TempDir()
	workDir := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, home)
	}
	for _, key := range []string{"NDDSHOME", "CONNEXTDDS_DIR", "RTI_LICENSE_FILE"} {
		t.Setenv(key, "")
	}
	oldHome, oldPlatform := internalconnext.UserHomeDir, internalconnext.Platform
	internalconnext.UserHomeDir = func() (string, error) { return home, nil }
	internalconnext.Platform = func() (string, string) { return "linux", "amd64" }
	t.Cleanup(func() {
		internalconnext.UserHomeDir, internalconnext.Platform = oldHome, oldPlatform
	})

	dir := seedSharedBuild(t, home, "7.7.0.2", testLinux7702SHA, `{"schemaVersion":1,"state":"ready","sha256":"`+testLinux7702SHA+`","consumers":["rticloud"]}`)
	// Damage the only runtime so launch must enter the repair path.
	if err := os.Remove(internalconnext.Executable(dir, "rtiroutingservice")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(internalconnext.Executable(dir, "rtiddsspy")); err != nil {
		t.Fatal(err)
	}

	setupWrite(t, filepath.Join(workDir, ".connext", "gateway.yaml"), "databus: db\ntemplates:\n  gateway: gw\n")
	setupWrite(t, filepath.Join(workDir, ".connext", "gateway", "routing", "gw.xml"), "<routing/>")
	setupWrite(t, filepath.Join(workDir, ".connext", "spy.yaml"), "databus: db\ntemplates:\n  app: app1\n")
	setupWrite(t, filepath.Join(workDir, ".connext", "spy", "app", "generated", "app1.qos.xml"), `<dds><qos_library name="l"><qos_profile name="p" is_default_qos="true"/></qos_library></dds>`)

	var out bytes.Buffer
	rt := NewRuntime(workDir, &out)
	gwPrompted := false
	rt.Gateway.SelectFunc = func(_ string, _ []string, _ string) (string, error) {
		gwPrompted = true
		return internalconnext.CancelManagedDownloadLabel, nil
	}
	spyPrompted := false
	rt.Spy.SelectFunc = func(_ string, _ []string, _ string) (string, error) {
		spyPrompted = true
		return internalconnext.CancelManagedDownloadLabel, nil
	}

	// Idle Gateway and Spy must reach the repair prompt instead of blocking on their own use lock.
	gwErr := rt.RunGateway("text", true)
	if !gwPrompted || gwErr == nil || !strings.Contains(gwErr.Error(), "Connext installation cancelled.") {
		t.Fatalf("expected idle RunGateway to reach repair prompt, prompted=%v err=%v", gwPrompted, gwErr)
	}
	spyErr := rt.RunSpy("text", true)
	if !spyPrompted || spyErr == nil || !strings.Contains(spyErr.Error(), "Connext installation cancelled.") {
		t.Fatalf("expected idle RunSpy to reach repair prompt, prompted=%v err=%v", spyPrompted, spyErr)
	}

	// When another process actually holds the shared use lock, both must refuse repair before prompting.
	otherLock, err := internalconnext.AcquireRuntimeUseShared()
	if err != nil {
		t.Fatal(err)
	}
	defer otherLock.Release()

	gwPrompted, spyPrompted = false, false
	gwErr = rt.RunGateway("text", true)
	if gwPrompted || gwErr == nil || !strings.Contains(gwErr.Error(), ".runtime-use.lock") {
		t.Fatalf("expected RunGateway repair to block with lock path when another tool holds use lock, prompted=%v err=%v", gwPrompted, gwErr)
	}
	spyErr = rt.RunSpy("text", true)
	if spyPrompted || spyErr == nil || !strings.Contains(spyErr.Error(), ".runtime-use.lock") {
		t.Fatalf("expected RunSpy repair to block with lock path when another tool holds use lock, prompted=%v err=%v", spyPrompted, spyErr)
	}
}
