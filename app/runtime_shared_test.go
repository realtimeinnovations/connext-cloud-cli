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
	"github.com/realtimeinnovations/connext-cloud-cli/internal/connext/connexttest"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/update"
)

func newTestUpdater(version string) *update.Manager {
	mgr := update.New(nil, nil)
	mgr.CurrentVersion = func() string { return version }
	mgr.Platform = func() (string, string) { return "linux", "amd64" }
	return mgr
}

func TestExternalLaunchDoesNotNeedWritableRuntimeStore(t *testing.T) {
	home := connexttest.Home(t)
	// A regular file blocks lock creation even when tests run with elevated privileges.
	setupWrite(t, filepath.Join(home, ".rti", "rticloud"), "unavailable")
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "rti_connext_dds-7.7.0.2")
	t.Setenv("NDDSHOME", dir)
	for _, tool := range []string{"rtiddsspy", "rtiroutingservice"} {
		setupWrite(t, internalconnext.Executable(dir, tool), "launcher")
		options := internalconnext.DiscoveryOptions{ExecutableName: tool, MinVersion: "7.7.0.1"}
		install, lock, err := resolveAndLockRuntimeConnext(nil, true, true, nil, options)
		defer lock.Release()
		if err != nil || install.Path != dir || lock != nil {
			t.Fatalf("%s: install=%+v lock=%v err=%v", tool, install, lock, err)
		}
	}
}

func TestSharedRuntimeAliasStillLocksDuringLaunch(t *testing.T) {
	connexttest.Home(t)
	dir := connexttest.Seed(t, "7.7.0.2", "rticloud")
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Skipf("cannot create directory symlink: %v", err)
	}
	values := map[string]any{"runtime": map[string]any{"connext_home": alias}}
	options := internalconnext.DiscoveryOptions{ExecutableName: "rtiddsspy", MinVersion: "7.7.0.1"}
	_, lock, err := resolveAndLockRuntimeConnext(values, false, true, nil, options)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	exclusive, err := internalconnext.TryAcquireRuntimeUseExclusive()
	defer exclusive.Release()
	if !errors.Is(err, internalconnext.ErrRuntimeInUse) {
		t.Fatalf("shared runtime alias should block maintenance, got %v", err)
	}
}

func TestLaunchRejectsRuntimeReleasedAfterSetup(t *testing.T) {
	connexttest.Home(t)

	// First-run setup saves the selection before launch acquires the use lock.
	dir := connexttest.Seed(t, "7.7.0.2", "rticloud", "connext-studio")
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
	home := connexttest.Home(t)
	oldMin := runtimeCheckMinVersion
	t.Cleanup(func() { runtimeCheckMinVersion = oldMin })

	t.Run("dev-build-up-to-date", func(t *testing.T) {
		connexttest.Seed(t, "7.7.0.2", "rticloud")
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
		connexttest.Seed(t, "7.7.0.1", "rticloud")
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
		dir := connexttest.Seed(t, "7.7.0.1", "rticloud")
		setupWrite(t, filepath.Join(filepath.Dir(dir), internalconnext.InstallationOwnershipFile), `{bad json`)
		mgr := newTestUpdater("dev")
		rt := &Runtime{Updater: mgr}
		var out, errOut bytes.Buffer
		_ = rt.RunUpdate(context.Background(), &out, &errOut, update.Options{CheckOnly: true})
		if !strings.Contains(out.String(), "Found 7.7.0.1, but its installation metadata is invalid.\nRun rticloud runtime update to install 7.7.0.2.") {
			t.Fatalf("expected damaged runtime hint, got %q", out.String())
		}
	})
}

func TestUpdateCheckExplainsBlockedOwnershipRepair(t *testing.T) {
	connexttest.Home(t)
	dir := connexttest.Seed(t, "7.7.0.2", "rticloud")
	path := filepath.Join(filepath.Dir(dir), internalconnext.InstallationOwnershipFile)
	setupWrite(t, path, "{broken")
	for _, fallback := range []bool{false, true} {
		if fallback {
			connexttest.Seed(t, "7.7.0.1", "rticloud")
		}
		var out bytes.Buffer
		printRuntimeUpdateCheck(&out, "7.7.0.1")
		got := out.String()
		if !strings.Contains(got, path) || !strings.Contains(got, "RTI Support") || strings.Contains(got, "rticloud runtime update") {
			t.Fatalf("fallback=%v: unexpected recovery advice: %s", fallback, got)
		}
	}
}

func TestUpdateCheckDistinguishesMissingOwnershipFromMissingTool(t *testing.T) {
	connexttest.Home(t)
	dir := connexttest.Seed(t, "7.7.0.2", "rticloud")
	if err := os.Remove(internalconnext.Executable(dir, "rtiddsspy")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printRuntimeUpdateCheck(&out, "7.7.0.1")
	if !strings.Contains(out.String(), "Run rticloud runtime update") {
		t.Fatalf("expected repair for missing launcher: %s", out.String())
	}
	path := filepath.Join(filepath.Dir(dir), internalconnext.InstallationOwnershipFile)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	printRuntimeUpdateCheck(&out, "7.7.0.1")
	if !strings.Contains(out.String(), path) || strings.Contains(out.String(), "rticloud runtime update") {
		t.Fatalf("expected recovery advice for missing ownership: %s", out.String())
	}
}

func TestNonInteractiveRequiredUpdateBlockedEvenWithSkipPreflight(t *testing.T) {
	home := connexttest.Home(t)
	workDir := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(key, home)
	}
	for _, key := range []string{"NDDSHOME", "CONNEXTDDS_DIR", "RTI_LICENSE_FILE"} {
		t.Setenv(key, "")
	}
	oldGWMin, oldSpyMin := gatewayLaunchMinVersion, spyLaunchMinVersion
	gatewayLaunchMinVersion = func() string { return "8.1" }
	spyLaunchMinVersion = func() string { return "8.1" }
	t.Cleanup(func() {
		gatewayLaunchMinVersion, spyLaunchMinVersion = oldGWMin, oldSpyMin
	})

	connexttest.Seed(t, "7.7.0.2", "rticloud")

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
	home := connexttest.Home(t)
	workDir := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(key, home)
	}
	for _, key := range []string{"NDDSHOME", "CONNEXTDDS_DIR", "RTI_LICENSE_FILE"} {
		t.Setenv(key, "")
	}

	dir := connexttest.Seed(t, "7.7.0.2", "rticloud")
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
