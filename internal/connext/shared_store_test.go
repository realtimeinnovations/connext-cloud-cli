// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestOwnershipMetadataRoundTripPreservesUnknownFields(t *testing.T) {
	dir := t.TempDir()
	raw := `{
  "schemaVersion": 1,
  "state": "ready",
  "sha256": "a28043822d14a13031c7bb23da88fce00c68480859cc8dc98648cb48056cb32e",
  "consumers": ["connext-studio"],
  "pendingRemoval": true,
  "futureTopField": {"nested": [1, 2, 3]},
  "sessions": [
    {
      "consumer": "connext-studio",
      "pid": 4242,
      "hostname": "other-host.local",
      "futureSessionField": "keep-me"
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(dir, InstallationOwnershipFile), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	ownership, err := readInstallationOwnership(dir)
	if err != nil || ownership == nil {
		t.Fatalf("read failed: %+v %v", ownership, err)
	}
	ownership.AddConsumer(CLIConsumerID)
	ownership.PendingRemoval = nil
	if err := writeInstallationOwnership(dir, ownership); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, InstallationOwnershipFile))
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["pendingRemoval"]; ok {
		t.Fatalf("pendingRemoval should have been cleared: %s", string(data))
	}
	if _, ok := decoded["futureTopField"]; !ok {
		t.Fatalf("unknown top-level field was lost: %s", string(data))
	}
	sessions := decoded["sessions"].([]any)
	firstSession := sessions[0].(map[string]any)
	if firstSession["futureSessionField"] != "keep-me" {
		t.Fatalf("unknown session field was lost: %s", string(data))
	}
	consumers := decoded["consumers"].([]any)
	if len(consumers) != 2 || consumers[0] != "connext-studio" || consumers[1] != CLIConsumerID {
		t.Fatalf("unexpected consumers: %#v", consumers)
	}
}

func TestOwnershipMetadataValidationRejectsMalformedRecords(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"bad-schema", `{"schemaVersion":2,"state":"ready","sha256":"a28043822d14a13031c7bb23da88fce00c68480859cc8dc98648cb48056cb32e","consumers":[]}`},
		{"bad-state", `{"schemaVersion":1,"state":"corrupt","sha256":"a28043822d14a13031c7bb23da88fce00c68480859cc8dc98648cb48056cb32e","consumers":[]}`},
		{"uppercase-sha", `{"schemaVersion":1,"state":"ready","sha256":"A28043822D14A13031C7BB23DA88FCE00C68480859CC8DC98648CB48056CB32E","consumers":[]}`},
		{"empty-consumer", `{"schemaVersion":1,"state":"ready","sha256":"a28043822d14a13031c7bb23da88fce00c68480859cc8dc98648cb48056cb32e","consumers":[""]}`},
		{"float-pid", `{"schemaVersion":1,"state":"ready","sha256":"a28043822d14a13031c7bb23da88fce00c68480859cc8dc98648cb48056cb32e","consumers":[],"sessions":[{"consumer":"studio","pid":12.5,"hostname":"h"}]}`},
		{"zero-pid", `{"schemaVersion":1,"state":"ready","sha256":"a28043822d14a13031c7bb23da88fce00c68480859cc8dc98648cb48056cb32e","consumers":[],"sessions":[{"consumer":"studio","pid":0,"hostname":"h"}]}`},
		{"non-boolean-pending", `{"schemaVersion":1,"state":"ready","sha256":"a28043822d14a13031c7bb23da88fce00c68480859cc8dc98648cb48056cb32e","consumers":[],"pendingRemoval":"yes"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, InstallationOwnershipFile), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readInstallationOwnership(dir); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestStudioBidirectionalReuseAndAdoptionClearsPendingRemoval(t *testing.T) {
	root := managedTestEnvironment(t)
	artifact, err := bundledInstaller(Platform())
	if err != nil {
		t.Fatal(err)
	}
	paths := artifact.sharedPaths(root)
	dir := writeManagedFixture(t, paths.Prefix, artifact.version)
	// Adoption must preserve even optional directories that a fresh CLI install trims.
	for _, sub := range []string{"doc", "lib", "include"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sub, "marker.txt"), []byte("studio"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pending := true
	if err := writeInstallationOwnership(paths.Prefix, &InstallationOwnership{
		SchemaVersion:  1,
		State:          "ready",
		SHA256:         artifact.sha256,
		Consumers:      []string{"connext-studio"},
		PendingRemoval: &pending,
	}); err != nil {
		t.Fatal(err)
	}

	// CLI discovers and adopts without any download or prompt.
	var out bytes.Buffer
	install, err := DiscoverInstall(map[string]string{}, DiscoveryOptions{
		HTTPClient:    rejectDownloadClient(t),
		Confirmations: scriptedConfirmation("", &out),
		Output:        &out,
	})
	if err != nil || install.Path != dir || out.Len() != 0 {
		t.Fatalf("install=%+v err=%v out=%q", install, err, out.String())
	}
	meta, err := readInstallationOwnership(paths.Prefix)
	if err != nil || meta == nil || !meta.HasConsumer("connext-studio") || !meta.HasConsumer(CLIConsumerID) || meta.IsPendingRemoval() {
		t.Fatalf("unexpected adopted metadata: %+v %v", meta, err)
	}
	for _, sub := range []string{"doc", "lib", "include"} {
		if _, err := os.Stat(filepath.Join(dir, sub, "marker.txt")); err != nil {
			t.Fatalf("CLI removed shared payload %s: %v", sub, err)
		}
	}

	// CLI uninstall releases only rticloud and leaves Studio's files intact.
	out.Reset()
	if err := UninstallSharedRuntime(artifact.version, &out); err != nil {
		t.Fatalf("uninstall failed: %v", err)
	}
	if !strings.Contains(out.String(), "Released rticloud ownership of Connext runtime 7.7.0.2.") ||
		!strings.Contains(out.String(), "another owner is still registered") {
		t.Fatalf("unexpected uninstall output: %q", out.String())
	}
	meta, err = readInstallationOwnership(paths.Prefix)
	if err != nil || meta == nil || !meta.HasConsumer("connext-studio") || meta.HasConsumer(CLIConsumerID) {
		t.Fatalf("unexpected metadata after CLI release: %+v %v", meta, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("shared files removed despite Studio ownership: %v", err)
	}
}

func TestLaunchWithoutHomeRequiresExplicitExternalSelection(t *testing.T) {
	root := managedTestEnvironment(t)
	sharedDir := writeSharedFixture(t, root, installerVersion)
	options := DiscoveryOptions{AcceptExternalNDDSHome: true, ExecutableName: "rtiddsspy"}
	shared, err := DiscoverInstall(map[string]string{"NDDSHOME": sharedDir}, options)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a Linux service without HOME. A previously selected shared
	// runtime must still require ownership verification.
	noHome := errors.New("HOME is not defined")
	UserHomeDir = func() (string, error) { return "", noHome }
	if lock, err := LockRuntimeForLaunch(shared, options); lock != nil || !errors.Is(err, noHome) {
		t.Fatalf("shared launch: lock=%v err=%v", lock, err)
	}
	dir := createConnextInstall(t, t.TempDir(), installerVersion, "rtiddsspy")
	external, err := DiscoverInstall(map[string]string{"NDDSHOME": dir}, options)
	if err != nil {
		t.Fatal(err)
	}
	if lock, err := LockRuntimeForLaunch(external, options); lock != nil || err != nil {
		t.Fatalf("external launch: lock=%v err=%v", lock, err)
	}
	if err := os.Remove(Executable(dir, "rtiddsspy")); err != nil {
		t.Fatal(err)
	}
	if _, err := LockRuntimeForLaunch(external, options); err == nil || !strings.Contains(err.Error(), "Expected executable not found") {
		t.Fatalf("missing external launcher: %v", err)
	}
}

func TestSharedNDDSHomeResolvesLinkBeforeParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows normalizes .. before following directory links")
	}
	root := managedTestEnvironment(t)
	dir := writeSharedFixtureWithOwners(t, root, installerVersion, []string{"connext-studio"})
	link := filepath.Join(t.TempDir(), "tools")
	if err := os.Symlink(filepath.Join(dir, "bin"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// Joining would erase the link before the CLI gets to resolve it.
	install, err := DiscoverInstall(map[string]string{"NDDSHOME": link + "/.."}, DiscoveryOptions{})
	if err != nil || install.Path != dir {
		t.Fatalf("expected shared runtime without an external prompt, got %+v, %v", install, err)
	}
}

func TestRelocatedRTIRootSharesRuntimeAndKeepsCLIStateSeparate(t *testing.T) {
	root := managedTestEnvironment(t)
	storage, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(storage, filepath.Dir(root)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	shared := filepath.Join(storage, "installations")
	dir := writeSharedFixtureWithOwners(t, shared, installerVersion, []string{"connext-studio"})
	relative, err := filepath.Rel(shared, dir)
	if err != nil {
		t.Fatal(err)
	}
	// NDDSHOME through the original .rti path must still acquire shared ownership.
	install, err := DiscoverInstall(map[string]string{"NDDSHOME": filepath.Join(root, relative)}, DiscoveryOptions{})
	if err != nil || install.Path != dir || !IsManagedInstallation(install) {
		t.Fatalf("relocated runtime: %+v, %v", install, err)
	}
	lock, err := LockRuntimeForLaunch(install, DiscoveryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	private := filepath.Join(storage, "rticloud")
	err = UninstallSharedRuntime(installerVersion, io.Discard)
	if err == nil || !strings.Contains(err.Error(), ErrRuntimeInUse.Error()) || !strings.Contains(err.Error(), filepath.Join(private, runtimeUseLockFileName)) {
		t.Fatalf("uninstall during launch: %v", err)
	}
	if license, err := SavedLicensePath(); err != nil || license != filepath.Join(private, "licenses", LicenseFileName) {
		t.Fatalf("license path = %q, %v", license, err)
	}
}

func TestDistinctSHA256UsesSeparateDirectoryAndShortCollisionFails(t *testing.T) {
	root := managedTestEnvironment(t)
	a1 := buildSharedInstallationPaths(root, "7.7.0.2", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "linux_x64")
	a2 := buildSharedInstallationPaths(root, "7.7.0.2", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "linux_x64")
	if a1.HashDirectory == a2.HashDirectory || a1.Directory == a2.Directory {
		t.Fatalf("distinct digests collided: %+v vs %+v", a1, a2)
	}
	// Same 12-char prefix, different full digest -> ErrShortHashCollision.
	collide := buildSharedInstallationPaths(root, "7.7.0.2", "aaaaaaaaaaaaffffffffffffffffffffffffffffffffffffffffffffffffffff", "linux_x64")
	if a1.HashDirectory != collide.HashDirectory {
		t.Fatalf("expected same 12-char hash dir")
	}
	writeManagedFixture(t, a1.Prefix, "7.7.0.2")
	if err := writeInstallationOwnership(a1.Prefix, &InstallationOwnership{
		SchemaVersion: 1,
		State:         "ready",
		SHA256:        a1.SHA256,
		Consumers:     []string{"connext-studio"},
	}); err != nil {
		t.Fatal(err)
	}
	err := adoptSharedInstallation(collide, CLIConsumerID)
	if !errors.Is(err, ErrShortHashCollision) {
		t.Fatalf("expected ErrShortHashCollision, got %v", err)
	}
}

func TestWindowsProcessProbeBranches(t *testing.T) {
	errInvalidParam := errors.New("ERROR_INVALID_PARAMETER")
	errAccessDenied := errors.New("ERROR_ACCESS_DENIED")
	isInvalid := func(err error) bool { return errors.Is(err, errInvalidParam) }
	isDenied := func(err error) bool { return errors.Is(err, errAccessDenied) }
	const (
		waitObject0 = uint32(0x00000000)
		waitTimeout = uint32(0x00000102)
	)
	if got := probeWindowsProcess(1234, func(uint32) (uintptr, error) { return 0, errInvalidParam }, nil, nil, isInvalid, isDenied, waitObject0, waitTimeout); got != processGone {
		t.Fatalf("ERROR_INVALID_PARAMETER: got %v want processGone", got)
	}
	if got := probeWindowsProcess(1234, func(uint32) (uintptr, error) { return 0, errAccessDenied }, nil, nil, isInvalid, isDenied, waitObject0, waitTimeout); got != processUncertain {
		t.Fatalf("ERROR_ACCESS_DENIED: got %v want processUncertain", got)
	}
	closed := false
	if got := probeWindowsProcess(1234, func(uint32) (uintptr, error) { return 99, nil }, func(uintptr) (uint32, error) { return waitObject0, nil }, func(uintptr) { closed = true }, isInvalid, isDenied, waitObject0, waitTimeout); got != processGone || !closed {
		t.Fatalf("WAIT_OBJECT_0: got %v closed=%v", got, closed)
	}
	closed = false
	if got := probeWindowsProcess(1234, func(uint32) (uintptr, error) { return 99, nil }, func(uintptr) (uint32, error) { return waitTimeout, nil }, func(uintptr) { closed = true }, isInvalid, isDenied, waitObject0, waitTimeout); got != processAlive || !closed {
		t.Fatalf("WAIT_TIMEOUT: got %v closed=%v", got, closed)
	}
	if got := probeWindowsProcess(0, nil, nil, nil, isInvalid, isDenied, waitObject0, waitTimeout); got != processUncertain {
		t.Fatalf("invalid pid 0: got %v want processUncertain", got)
	}
	if got := probeWindowsProcess(int64(1)<<40, nil, nil, nil, isInvalid, isDenied, waitObject0, waitTimeout); got != processUncertain {
		t.Fatalf("out-of-range uint32 pid: got %v want processUncertain", got)
	}
}

func TestLiveAndUncertainStudioSessionsDeferRemovalUntilCleared(t *testing.T) {
	root := managedTestEnvironment(t)
	artifact, err := previousManagedArtifact(Platform())
	if err != nil {
		t.Fatal(err)
	}
	paths := artifact.sharedPaths(root)

	oldHost, oldProbe := localHostnameFunc, probeLocalProcess
	localHostnameFunc = func() (string, error) { return "my-host", nil }
	probeState := processAlive
	probeLocalProcess = func(pid int64) processLiveness { return probeState }
	t.Cleanup(func() { localHostnameFunc, probeLocalProcess = oldHost, oldProbe })

	// Create 7.7.0.1 owned by CLI with a live Studio session on the same host.
	writeSharedArtifactFixture(t, root, artifact, "7.7.0.1", []string{CLIConsumerID}, []InstallationSession{
		{Consumer: "connext-studio", PID: 9876, Hostname: "my-host"},
	})

	var out bytes.Buffer
	if err := UninstallSharedRuntime("7.7.0.1", &out); err != nil {
		t.Fatalf("uninstall with active session failed: %v", err)
	}
	if !strings.Contains(out.String(), "Deferred removal of Connext runtime 7.7.0.1 until no sessions are using it.") {
		t.Fatalf("expected deferred removal message, got %q", out.String())
	}
	meta, err := readInstallationOwnership(paths.Prefix)
	if err != nil || meta == nil || meta.HasConsumer(CLIConsumerID) || !meta.IsPendingRemoval() {
		t.Fatalf("expected pendingRemoval after release with live session: %+v %v", meta, err)
	}
	if _, err := os.Stat(paths.Directory); err != nil {
		t.Fatalf("files removed while Studio session alive: %v", err)
	}

	// Uncertain probe also retains the session and files.
	probeState = processUncertain
	res, err := releaseSharedInstallation(paths, CLIConsumerID)
	if err != nil || res.Status != ReleaseDeferredSessions {
		t.Fatalf("uncertain session should defer removal: %+v %v", res, err)
	}

	// Foreign hostname also retains the session and files.
	writeSharedArtifactFixture(t, root, artifact, "7.7.0.1", []string{CLIConsumerID}, []InstallationSession{
		{Consumer: "connext-studio", PID: 9876, Hostname: "different-host"},
	})
	probeState = processGone
	res, err = releaseSharedInstallation(paths, CLIConsumerID)
	if err != nil || res.Status != ReleaseDeferredSessions {
		t.Fatalf("foreign host session should defer removal: %+v %v", res, err)
	}

	// Once local session is gone, retry removes the installation cleanly.
	writeSharedArtifactFixture(t, root, artifact, "7.7.0.1", []string{CLIConsumerID}, []InstallationSession{
		{Consumer: "connext-studio", PID: 9876, Hostname: "my-host"},
	})
	probeState = processGone
	out.Reset()
	if err := UninstallSharedRuntime("7.7.0.1", &out); err != nil {
		t.Fatalf("retry uninstall failed: %v", err)
	}
	if _, err := os.Stat(paths.VersionDirectory); !os.IsNotExist(err) {
		t.Fatalf("expected 7.7.0.1 directory to be removed after session exited, stat err=%v", err)
	}
}

type onRuntimeReuse func()

func (f onRuntimeReuse) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("Reusing Connext runtime ")) {
		f()
	}
	return len(p), nil
}

func TestUpdateKeepsPreviousRuntimeIfReplacementChangesBeforeCleanup(t *testing.T) {
	for _, scenario := range []string{"removed", "other-owner", "damaged"} {
		t.Run(scenario, func(t *testing.T) {
			root := managedTestEnvironment(t)
			previous := writeSharedFixture(t, root, "7.7.0.1")
			owners := []string{}
			if scenario == "other-owner" {
				owners = append(owners, "connext-studio")
			}
			current := writeSharedFixtureWithOwners(t, root, installerVersion, owners)
			// Interleave a second operation after adoption, before cleanup takes its locks.
			change := onRuntimeReuse(func() {
				if scenario == "damaged" {
					if err := os.Remove(Executable(current, "rtiddsspy")); err != nil {
						t.Fatal(err)
					}
				} else if err := UninstallSharedRuntime(installerVersion, io.Discard); err != nil {
					t.Fatal(err)
				}
			})
			var out bytes.Buffer
			err := UpdateSharedRuntime(UpdateRuntimeOptions{Output: io.MultiWriter(&out, change)})
			if err == nil || !strings.Contains(err.Error(), "Kept Connext runtime 7.7.0.1.") {
				t.Fatalf("expected update to keep the previous runtime, got %v, output %q", err, out.String())
			}
			if strings.Contains(out.String(), "selected for the next launch") || strings.Contains(out.String(), "is up to date") {
				t.Fatalf("reported success after replacement changed: %q", out.String())
			}
			status, err := InspectSharedRuntime(MinManagedConnextVersion)
			if err != nil || status.Selected == nil || !status.SelectedOwned || status.Selected.Path != previous {
				t.Fatalf("previous runtime no longer selected and owned: %+v, %v", status, err)
			}
		})
	}
}

func TestConcurrentRuntimeUseLockDefersUpdateCleanupAndBlocksUninstall(t *testing.T) {
	root := managedTestEnvironment(t)
	home, _ := UserHomeDir()

	// Seed a healthy shared 7.7.0.1, an unrelated private install, and an unknown shared dir.
	prevDir := writeSharedFixture(t, root, "7.7.0.1")
	privateDir := filepath.Join(home, ".rti", "rticloud", "installations", "7.7.0.1", platformDirectory(), "rti_connext_dds-7.7.0")
	if err := os.MkdirAll(privateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	unknownDir := filepath.Join(root, "8.0.0.0", "111111111111", platformDirectory())
	if err := os.MkdirAll(unknownDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Hold the shared CLI use lock as Gateway/Spy does while running.
	useLock, err := AcquireRuntimeUseShared()
	if err != nil {
		t.Fatal(err)
	}
	released := false
	t.Cleanup(func() {
		if !released {
			useLock.Release()
		}
	})

	// Uninstall while in use must fail without touching files.
	if err := UninstallSharedRuntime("7.7.0.1", io.Discard); err == nil || !strings.Contains(err.Error(), "another rticloud command") {
		t.Fatalf("expected active-use error on uninstall, got %v", err)
	}
	if _, err := os.Stat(prevDir); err != nil {
		t.Fatalf("active 7.7.0.1 files were touched: %v", err)
	}

	// Test UpdateSharedRuntime when pinned 7.7.0.2 is already ready (owned by Studio) while use lock is held:
	// UpdateSharedRuntime adopts 7.7.0.2, keeps 7.7.0.1 owned because use lock is held, and tells user to retry!
	writeSharedFixtureWithOwners(t, root, "7.7.0.2", []string{"connext-studio"})
	var out bytes.Buffer
	if err := UpdateSharedRuntime(UpdateRuntimeOptions{Output: &out}); err != nil {
		t.Fatalf("update during active use failed: %v", err)
	}
	if !strings.Contains(out.String(), "Connext runtime 7.7.0.2 selected for the next launch.") ||
		!strings.Contains(out.String(), "rticloud runtime uninstall 7.7.0.1") {
		t.Fatalf("expected deferred previous-runtime hint, got %q", out.String())
	}
	// 7.7.0.1 must still exist and still be owned by CLI.
	prevArtifact, _ := previousManagedArtifact(Platform())
	prevMeta, err := readInstallationOwnership(prevArtifact.sharedPaths(root).Prefix)
	if err != nil || prevMeta == nil || !prevMeta.HasConsumer(CLIConsumerID) {
		t.Fatalf("7.7.0.1 should remain CLI-owned while in use: %+v %v", prevMeta, err)
	}
	// 7.7.0.2 must now be owned by both Studio and CLI.
	pinned, err := bundledInstaller(Platform())
	if err != nil {
		t.Fatal(err)
	}
	pinnedMeta, err := readInstallationOwnership(pinned.sharedPaths(root).Prefix)
	if err != nil || pinnedMeta == nil || !pinnedMeta.HasConsumer(CLIConsumerID) || !pinnedMeta.HasConsumer("connext-studio") {
		t.Fatalf("7.7.0.2 ownership wrong: %+v %v", pinnedMeta, err)
	}

	// Release the shared use lock and retry UpdateSharedRuntime -> cleans up 7.7.0.1, preserves private & unknown dirs!
	useLock.Release()
	released = true
	out.Reset()
	if err := UpdateSharedRuntime(UpdateRuntimeOptions{Output: &out}); err != nil {
		t.Fatalf("retry update after stopping tools failed: %v", err)
	}
	if _, err := os.Stat(prevArtifact.sharedPaths(root).VersionDirectory); !os.IsNotExist(err) {
		t.Fatalf("expected 7.7.0.1 to be removed on retry, err=%v", err)
	}
	if _, err := os.Stat(privateDir); err != nil {
		t.Fatalf("legacy private install was touched: %v", err)
	}
	if _, err := os.Stat(unknownDir); err != nil {
		t.Fatalf("unknown shared directory was touched: %v", err)
	}
}

func TestUpdatePromptShowsExactPinnedDownloadSize(t *testing.T) {
	root := managedTestEnvironment(t)
	writeSharedFixture(t, root, "7.7.0.1")
	var prompted string
	err := UpdateSharedRuntime(UpdateRuntimeOptions{
		Output: io.Discard,
		Confirmations: ConfirmFunc(func(req Confirmation) (bool, error) {
			prompted = req.Message
			return false, nil
		}),
	})
	if err == nil {
		t.Fatal("expected cancellation")
	}
	wantSize := "892 MiB"
	if runtime.GOOS == "windows" {
		wantSize = "763 MiB"
	}
	if !strings.Contains(prompted, wantSize) || !strings.Contains(prompted, "7.7.0.2") {
		t.Fatalf("prompt missing pinned version or size: %q", prompted)
	}
}

func TestLockContentionPreservesExistingReadyBuild(t *testing.T) {
	root := managedTestEnvironment(t)
	readyDir := writeSharedFixture(t, root, "7.7.0.1")
	lockDir := filepath.Join(root, InstallationLockDirName)
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "owner.json"), []byte(`{"consumer":"connext-studio","pid":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := UninstallSharedRuntime("7.7.0.1", io.Discard)
	var lockErr *InstallationLockError
	if !errors.As(err, &lockErr) || lockErr.Path != lockDir {
		t.Fatalf("expected InstallationLockError at %s, got %v", lockDir, err)
	}
	if _, err := os.Stat(readyDir); err != nil {
		t.Fatalf("lock contention disturbed ready build: %v", err)
	}
}

func TestInstallerWorkerFixtureHelper(t *testing.T) {
	role := os.Getenv("RTICLOUD_TEST_WORKER_ROLE")
	if role == "" {
		return
	}
	mode := os.Getenv("RTICLOUD_TEST_WORKER_MODE")
	readyPath := os.Getenv("RTICLOUD_TEST_WORKER_READY")
	markerPath := os.Getenv("RTICLOUD_TEST_WORKER_MARKER")

	switch role {
	case "launcher":
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		cmd := exec.Command(exe, "-test.run=^TestInstallerWorkerFixtureHelper$")
		cmd.Env = append(os.Environ(), "RTICLOUD_TEST_WORKER_ROLE=worker")
		if runtime.GOOS == "windows" {
			// Redirect worker stdio to NUL so pipes hit EOF as soon as launcher exits;
			// Windows Job Object supervision must still wait for the worker to exit.
			devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
			if err != nil {
				os.Exit(3)
			}
			cmd.Stdin = devNull
			cmd.Stdout = devNull
			cmd.Stderr = devNull
		} else {
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
		}
		if err := cmd.Start(); err != nil {
			os.Exit(4)
		}
		os.Exit(0)
	case "worker":
		if readyPath != "" {
			_ = os.WriteFile(readyPath, []byte("started"), 0o600)
		}
		switch mode {
		case "success":
			time.Sleep(250 * time.Millisecond)
			_ = os.WriteFile(markerPath, []byte("done"), 0o600)
			os.Exit(0)
		case "cancel":
			time.Sleep(3 * time.Second)
			_ = os.WriteFile(markerPath, []byte("late"), 0o600)
			os.Exit(0)
		default:
			os.Exit(5)
		}
	}
}

func TestLauncherAndWorkerPipeClosureAndCancelRetention(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Worker outlives the launcher (and on Windows redirects stdout/stderr to NUL):
	// executeInstallerCommand must not return until the worker finishes and exits.
	prefix := t.TempDir()
	ready := filepath.Join(prefix, "worker-started.txt")
	marker := filepath.Join(prefix, "worker-finished.txt")
	t.Setenv("RTICLOUD_TEST_WORKER_ROLE", "launcher")
	t.Setenv("RTICLOUD_TEST_WORKER_MODE", "success")
	t.Setenv("RTICLOUD_TEST_WORKER_READY", ready)
	t.Setenv("RTICLOUD_TEST_WORKER_MARKER", marker)

	var logBuf bytes.Buffer
	if err := executeInstallerCommand(context.Background(), exe, []string{"-test.run=^TestInstallerWorkerFixtureHelper$"}, &logBuf, &logBuf, nil); err != nil {
		t.Fatalf("launcher+worker failed: %v (log=%q)", err, logBuf.String())
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "done" {
		t.Fatalf("runner returned before background worker finished: data=%q err=%v log=%q", string(data), err, logBuf.String())
	}

	// 2. Canceling while worker is active stops the worker cleanly (no writes after cancel returns).
	cancelDir := t.TempDir()
	cancelReady := filepath.Join(cancelDir, "worker-started.txt")
	cancelMarker := filepath.Join(cancelDir, "late-write.txt")
	t.Setenv("RTICLOUD_TEST_WORKER_MODE", "cancel")
	t.Setenv("RTICLOUD_TEST_WORKER_READY", cancelReady)
	t.Setenv("RTICLOUD_TEST_WORKER_MARKER", cancelMarker)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() {
		runDone <- executeInstallerCommand(ctx, exe, []string{"-test.run=^TestInstallerWorkerFixtureHelper$"}, io.Discard, io.Discard, nil)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, statErr := os.Stat(cancelReady); statErr == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("timed out waiting for worker fixture to start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()

	err = <-runDone
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if errors.Is(err, ErrUncertainInstallerShutdown) {
		t.Fatalf("cleanly killed worker should not report uncertain shutdown: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(cancelMarker); !os.IsNotExist(err) {
		t.Fatalf("worker wrote to prefix after cancellation")
	}

	// 3. If shutdown cannot be verified (ErrUncertainInstallerShutdown), withInstallationLock
	// must retain .installation-lock for manual recovery.
	root := managedTestEnvironment(t)
	err = withInstallationLock(root, func() error {
		return ErrUncertainInstallerShutdown
	})
	if !errors.Is(err, ErrUncertainInstallerShutdown) {
		t.Fatalf("expected ErrUncertainInstallerShutdown, got %v", err)
	}
	lockDir := filepath.Join(root, InstallationLockDirName)
	if _, statErr := os.Stat(lockDir); statErr != nil {
		t.Fatalf("expected lock %s to be retained on uncertain shutdown, err=%v", lockDir, statErr)
	}
}

func TestWaitWindowsJobDrained(t *testing.T) {
	const jobKey = uintptr(0x1234)

	t.Run("waits past intermediate messages until active process zero", func(t *testing.T) {
		events := []struct {
			msg uint32
			key uintptr
		}{
			{msg: 6, key: jobKey}, // JOB_OBJECT_MSG_NEW_PROCESS
			{msg: 7, key: jobKey}, // JOB_OBJECT_MSG_EXIT_PROCESS
			{msg: jobObjectMsgActiveProcessZero, key: jobKey},
		}
		idx := 0
		err := waitWindowsJobDrained(windowsJobDrainOps{
			expectedKey: jobKey,
			getCompletion: func() (uint32, uintptr, bool, error) {
				ev := events[idx]
				idx++
				return ev.msg, ev.key, false, nil
			},
		})
		if err != nil {
			t.Fatalf("expected nil on ACTIVE_PROCESS_ZERO, got %v", err)
		}
		if idx != len(events) {
			t.Fatalf("expected all %d events to be consumed, got %d", len(events), idx)
		}
	})

	t.Run("polls active process count on timeout so dropped notification cannot hang", func(t *testing.T) {
		counts := []uint32{2, 1, 0}
		polls := 0
		err := waitWindowsJobDrained(windowsJobDrainOps{
			expectedKey: jobKey,
			getCompletion: func() (uint32, uintptr, bool, error) {
				return 0, 0, true, nil
			},
			queryActiveProcs: func() (uint32, error) {
				c := counts[polls]
				polls++
				return c, nil
			},
		})
		if err != nil {
			t.Fatalf("expected nil once ActiveProcesses drops to 0 on timeout, got %v", err)
		}
		if polls != len(counts) {
			t.Fatalf("expected %d timeout polls, got %d", len(counts), polls)
		}
	})

	t.Run("falls back to accounting query when active processes is zero", func(t *testing.T) {
		err := waitWindowsJobDrained(windowsJobDrainOps{
			expectedKey: jobKey,
			getCompletion: func() (uint32, uintptr, bool, error) {
				return 0, 0, false, errors.New("iocp closed")
			},
			queryActiveProcs: func() (uint32, error) {
				return 0, nil
			},
		})
		if err != nil {
			t.Fatalf("expected nil fallback when ActiveProcesses == 0, got %v", err)
		}
	})

	t.Run("returns uncertain shutdown on abort key, query error, or active workers", func(t *testing.T) {
		err := waitWindowsJobDrained(windowsJobDrainOps{
			expectedKey: jobKey,
			getCompletion: func() (uint32, uintptr, bool, error) {
				return 0, jobAbortCompletionKey, false, nil
			},
		})
		if !errors.Is(err, ErrUncertainInstallerShutdown) {
			t.Fatalf("expected ErrUncertainInstallerShutdown on abort key, got %v", err)
		}

		err = waitWindowsJobDrained(windowsJobDrainOps{
			expectedKey: jobKey,
			getCompletion: func() (uint32, uintptr, bool, error) {
				return 0, 0, true, nil
			},
			queryActiveProcs: func() (uint32, error) {
				return 0, errors.New("query failed")
			},
		})
		if !errors.Is(err, ErrUncertainInstallerShutdown) {
			t.Fatalf("expected ErrUncertainInstallerShutdown when timeout query fails, got %v", err)
		}

		err = waitWindowsJobDrained(windowsJobDrainOps{
			expectedKey: jobKey,
			getCompletion: func() (uint32, uintptr, bool, error) {
				return 0, 0, false, errors.New("iocp failed")
			},
			queryActiveProcs: func() (uint32, error) {
				return 1, nil
			},
		})
		if !errors.Is(err, ErrUncertainInstallerShutdown) {
			t.Fatalf("expected ErrUncertainInstallerShutdown when active processes remain, got %v", err)
		}
	})
}

func TestWaitCancelledInstallerPreservesUncertainShutdownAndRetainsLock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// If Wait returns ErrUncertainInstallerShutdown after cancellation, preserve it
	// so withInstallationLock keeps .installation-lock in place.
	done := make(chan error, 1)
	done <- ErrUncertainInstallerShutdown
	err := waitCancelledInstaller(ctx, done, time.Second)
	if !errors.Is(err, ErrUncertainInstallerShutdown) || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected both ErrUncertainInstallerShutdown and context.Canceled, got %v", err)
	}

	root := managedTestEnvironment(t)
	lockErr := withInstallationLock(root, func() error { return err })
	if !errors.Is(lockErr, ErrUncertainInstallerShutdown) {
		t.Fatalf("expected ErrUncertainInstallerShutdown from withInstallationLock, got %v", lockErr)
	}
	lockDir := filepath.Join(root, InstallationLockDirName)
	if _, statErr := os.Stat(lockDir); statErr != nil {
		t.Fatalf("expected %s to remain after uncertain cancel shutdown, err=%v", lockDir, statErr)
	}
}

func TestRepairAndUninstallBlockedByRuntimeUseLockShowLockPath(t *testing.T) {
	root := managedTestEnvironment(t)
	goos, goarch := Platform()
	artifact, err := trustedArtifactForVersion(goos, goarch, "7.7.0.2")
	if err != nil {
		t.Fatal(err)
	}
	paths := artifact.sharedPaths(root)

	// Fresh install into an absent prefix must not require the exclusive use lock.
	needs, err := prefixNeedsExclusiveUseLock(paths)
	if err != nil || needs {
		t.Fatalf("expected absent prefix not to need exclusive use lock: needs=%v err=%v", needs, err)
	}

	dir := writeSharedFixture(t, root, "7.7.0.2")
	// Remove a required executable so 7.7.0.2 is classified as damaged and triggers repair.
	spyPath := Executable(dir, "rtiddsspy")
	if err := os.Remove(spyPath); err != nil {
		t.Fatal(err)
	}

	lockPath, err := runtimeUseLockPath()
	if err != nil {
		t.Fatal(err)
	}
	sharedUseLock, err := AcquireRuntimeUseShared()
	if err != nil {
		t.Fatalf("AcquireRuntimeUseShared: %v", err)
	}
	defer sharedUseLock.Release()

	// 1. Destructive repair must refuse before prompting, preserve installation.json and runtime files,
	// and report the lock file path.
	prompted := false
	err = UpdateSharedRuntime(UpdateRuntimeOptions{
		Context: context.Background(),
		Output:  io.Discard,
		Confirmations: ConfirmFunc(func(req Confirmation) (bool, error) {
			prompted = true
			return true, nil
		}),
	})
	if err == nil {
		t.Fatal("expected repair to fail while shared runtime use lock is held")
	}
	if prompted {
		t.Fatal("repair should fail fast before prompting when runtime use lock is held")
	}
	if !strings.Contains(err.Error(), lockPath) {
		t.Fatalf("expected repair lock error to include lock path %q, got %q", lockPath, err.Error())
	}
	if _, statErr := os.Stat(dir); statErr != nil {
		t.Fatalf("repair deleted runtime directory while use lock was held: %v", statErr)
	}
	ownership, err := readInstallationOwnership(paths.Prefix)
	if err != nil || ownership == nil || ownership.State != "ready" || !ownership.HasConsumer(CLIConsumerID) {
		t.Fatalf("repair mutated ownership metadata while use lock was held: ownership=%+v err=%v", ownership, err)
	}

	// 2. Uninstall while use lock is held reports the lock file path.
	err = UninstallSharedRuntime("7.7.0.2", io.Discard)
	if err == nil || !strings.Contains(err.Error(), lockPath) {
		t.Fatalf("expected uninstall lock error to include lock path %q, got %v", lockPath, err)
	}

	// 3. Deferred previous-runtime cleanup prints the lock file path.
	var cleanupOut bytes.Buffer
	releasePreviousRuntimes(root, artifact, []sharedInstallationPaths{paths}, &cleanupOut, false)
	if !strings.Contains(cleanupOut.String(), lockPath) {
		t.Fatalf("expected deferred cleanup output to include lock path %q, got %q", lockPath, cleanupOut.String())
	}

	// A repair holds the same lock exclusively, even when no tools are running.
	_ = sharedUseLock.Release()
	repairLock, err := TryAcquireRuntimeUseExclusive()
	if err != nil {
		t.Fatal(err)
	}
	err = UninstallSharedRuntime("7.7.0.2", io.Discard)
	cleanupOut.Reset()
	releasePreviousRuntimes(root, artifact, []sharedInstallationPaths{paths}, &cleanupOut, false)
	_ = repairLock.Release()
	want := "Connext runtime is in use by another rticloud command.\nLock file: " + lockPath
	if err == nil || err.Error() != want || !strings.Contains(cleanupOut.String(), want) {
		t.Fatalf("expected the same lock message during repair, got uninstall=%v cleanup=%q", err, cleanupOut.String())
	}

	// Previous-runtime cleanup encountering a held .installation-lock preserves its path and recovery hint.
	installLockDir := filepath.Join(root, InstallationLockDirName)
	if err := os.MkdirAll(installLockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(installLockDir)
	cleanupOut.Reset()
	releasePreviousRuntimes(root, artifact, []sharedInstallationPaths{paths}, &cleanupOut, false)
	if !strings.Contains(cleanupOut.String(), installLockDir) || !strings.Contains(cleanupOut.String(), "Before recovering the lock") {
		t.Fatalf("expected cleanup output to preserve installation lock path %q and recovery hint, got %q", installLockDir, cleanupOut.String())
	}
}

func TestRequiredUpdateInteractiveAndNonInteractive(t *testing.T) {
	root := managedTestEnvironment(t)
	writeSharedFixture(t, root, "7.7.0.1")

	// Non-interactive returns RequiredUpdateError when installed runtime is below MinVersion.
	_, err := DiscoverInstall(map[string]string{}, DiscoveryOptions{MinVersion: "7.7.0.2"})
	if !IsRequiredUpdateError(err) {
		t.Fatalf("expected RequiredUpdateError, got %v", err)
	}
	if !strings.Contains(err.Error(), "Connext runtime 7.7.0.2 or later is required. Found 7.7.0.1.") ||
		!strings.Contains(err.Error(), "Run rticloud runtime update to install a compatible runtime.") {
		t.Fatalf("unexpected required update error text: %q", err.Error())
	}

	// Interactive prints headline and asks for confirmation when pinned runtime satisfies MinVersion.
	var out bytes.Buffer
	prompted := false
	_, err = DiscoverInstall(map[string]string{}, DiscoveryOptions{
		MinVersion: "7.7.0.2",
		Output:     &out,
		Confirmations: ConfirmFunc(func(req Confirmation) (bool, error) {
			prompted = true
			return false, nil
		}),
	})
	if err == nil || !prompted {
		t.Fatalf("expected interactive prompt then cancel: prompted=%v err=%v", prompted, err)
	}
	if !strings.Contains(out.String(), "Connext runtime 7.7.0.2 or later is required. Found 7.7.0.1.") {
		t.Fatalf("missing required-update headline: %q", out.String())
	}

	// When even the pinned runtime cannot satisfy MinVersion, return RequiredUpdateError without prompting.
	prompted = false
	_, err = DiscoverInstall(map[string]string{}, DiscoveryOptions{
		MinVersion: "8.1",
		Output:     &out,
		Confirmations: ConfirmFunc(func(req Confirmation) (bool, error) {
			prompted = true
			return true, nil
		}),
	})
	if !IsRequiredUpdateError(err) || prompted {
		t.Fatalf("expected RequiredUpdateError without prompt when pinned < min: prompted=%v err=%v", prompted, err)
	}
}

func TestERBuildHostVersionAcceptedByValidation(t *testing.T) {
	root := managedTestEnvironment(t)
	dir := writeSharedFixture(t, root, "7.7.0.2")
	writeVersions(t, dir, `<rti><host><base_version>7.7.0.2_RTI_ER_797</base_version><install_dirname>rti_connext_dds-7.7.0</install_dirname></host></rti>`)

	status, err := InspectSharedRuntime("7.7.0.2")
	if err != nil {
		t.Fatal(err)
	}
	if status.Selected == nil || status.Selected.Version != "7.7.0.2" {
		t.Fatalf("expected ER build 7.7.0.2 to be selected with normalized version, got %+v", status)
	}

	install, err := ValidateInstall(dir, DiscoveryOptions{MinVersion: "7.7.0.2", ExecutableName: "rtiddsspy"})
	if err != nil {
		t.Fatalf("ValidateInstall failed for ER build: %v", err)
	}
	if install.Version != "7.7.0.2" {
		t.Fatalf("expected normalized version 7.7.0.2, got %q", install.Version)
	}

	// Malformed or mismatched base_version must still be rejected.
	writeVersions(t, dir, `<rti><host><base_version>7.7.0.1_RTI_ER_791</base_version><install_dirname>rti_connext_dds-7.7.0</install_dirname></host></rti>`)
	if _, err := validateManagedMetadata(dir, "7.7.0.2"); err == nil {
		t.Fatal("expected mismatched ER version 7.7.0.1_RTI_ER_791 to fail 7.7.0.2 validation")
	}
	writeVersions(t, dir, `<rti><host><base_version>7.7.0.2.1</base_version><install_dirname>rti_connext_dds-7.7.0</install_dirname></host></rti>`)
	if _, err := validateManagedMetadata(dir, "7.7.0.2"); err == nil {
		t.Fatal("expected 5-part version 7.7.0.2.1 to fail validation")
	}
}
