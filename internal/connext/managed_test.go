// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/rtipaths"
)

const installerVersion = "7.7.0.2"

func managedTestEnvironment(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	oldHome, oldPlatform := UserHomeDir, Platform
	UserHomeDir = func() (string, error) { return home, nil }
	t.Setenv("LOCALAPPDATA", home)
	Platform = func() (string, string) {
		if runtime.GOOS == "windows" {
			return "windows", "amd64"
		}
		return "linux", "amd64"
	}
	t.Cleanup(func() { UserHomeDir, Platform = oldHome, oldPlatform })
	root, err := managedRoot()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func writeManagedFixture(t *testing.T, prefix, version string) string {
	t.Helper()
	directory := createConnextInstall(t, prefix, "7.7.0", "rtiroutingservice", "rtiddsspy", "rticollectorservicelite")
	writeVersions(t, directory, fmt.Sprintf(`<rti><host><base_version>%s</base_version><install_dirname>rti_connext_dds-7.7.0</install_dirname></host></rti>`, version))
	return directory
}

func writeSharedFixture(t *testing.T, root, version string) string {
	t.Helper()
	return writeSharedFixtureWithOwners(t, root, version, []string{CLIConsumerID})
}

func writeSharedFixtureWithOwners(t *testing.T, root, version string, consumers []string) string {
	t.Helper()
	goos, goarch := Platform()
	artifact, err := trustedArtifactForVersion(goos, goarch, version)
	if err != nil {
		t.Fatal(err)
	}
	return writeSharedArtifactFixture(t, root, artifact, version, consumers, nil)
}

func writeSharedArtifactFixture(t *testing.T, root string, artifact installerArtifact, xmlVersion string, consumers []string, sessions []InstallationSession) string {
	t.Helper()
	paths := artifact.sharedPaths(root)
	directory := writeManagedFixture(t, paths.Prefix, xmlVersion)
	meta := InstallationOwnership{
		SchemaVersion: 1,
		State:         "ready",
		SHA256:        artifact.sha256,
		Consumers:     consumers,
		Sessions:      sessions,
		hasSessions:   len(sessions) > 0,
	}
	if err := writeInstallationOwnership(paths.Prefix, &meta); err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestRtiRoot(t *testing.T) {
	for _, platform := range []string{"darwin", "linux", "windows"} {
		for _, appData := range []string{"", filepath.Join("custom", "local")} {
			want := filepath.Join("home", ".rti")
			if platform == "windows" {
				base := appData
				if base == "" {
					base = filepath.Join("home", "AppData", "Local")
				}
				want = filepath.Join(base, ".rti")
			}
			if got := rtipaths.Root("home", platform, appData); got != want {
				t.Fatalf("%s: %s != %s", platform, got, want)
			}
		}
	}
}

func TestManagedDiscoveryValidatesMetadataAndPlatform(t *testing.T) {
	root := managedTestEnvironment(t)
	expected := writeSharedFixture(t, root, installerVersion)
	writeManagedFixture(t, filepath.Join(root, "9.0.0.1", "abcdef123456", "linux_x64"), installerVersion)
	writeManagedFixture(t, filepath.Join(root, installerVersion, "abcdef123456", "darwin_arm64"), installerVersion)
	install, err := DiscoverInstall(map[string]string{}, DiscoveryOptions{})
	if err != nil || install.Path != expected || install.Version != installerVersion {
		t.Fatalf("%#v %v", install, err)
	}
	// An explicit environment override still takes precedence.
	custom := createConnextInstall(t, t.TempDir(), "7.8.0", "rtiroutingservice")
	install, err = DiscoverInstall(map[string]string{"NDDSHOME": custom}, DiscoveryOptions{AcceptExternalNDDSHome: true})
	if err != nil || install.Path != custom {
		t.Fatalf("%#v %v", install, err)
	}
}

func TestManagedRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires symlink privileges")
	}
	root := managedTestEnvironment(t)
	if err := os.MkdirAll(filepath.Dir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), root); err != nil {
		t.Fatal(err)
	}
	if _, err := selectOrInstallManaged(DiscoveryOptions{Confirmations: ConfirmationFromSelector(func(string, []string, string) (string, error) {
		return AcceptManagedDownloadLabel, nil
	})}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestManagedReusesValidInstallWithoutNetwork(t *testing.T) {
	const previousVersion = "7.7.0.1"
	for _, test := range []struct {
		name           string
		currentVersion string
		selectPrevious bool
		wantVersion    string
		inspectVersion string
	}{
		{name: "previous only", wantVersion: previousVersion, inspectVersion: previousVersion},
		{name: "prefer current", currentVersion: installerVersion, wantVersion: installerVersion, inspectVersion: installerVersion},
		{name: "invalid current", currentVersion: "7.6.0.1", wantVersion: previousVersion, inspectVersion: previousVersion},
		{name: "explicit previous NDDSHOME", currentVersion: installerVersion, selectPrevious: true, wantVersion: previousVersion, inspectVersion: installerVersion},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := managedTestEnvironment(t)
			previous := writeSharedFixture(t, root, previousVersion)
			var current string
			if test.currentVersion != "" {
				artifact, _ := bundledInstaller(Platform())
				current = writeSharedArtifactFixture(t, root, artifact, test.currentVersion, []string{CLIConsumerID}, nil)
			}
			env := map[string]string{}
			if test.selectPrevious {
				env["NDDSHOME"] = previous
			}
			var out bytes.Buffer
			install, err := DiscoverInstall(env, DiscoveryOptions{HTTPClient: rejectDownloadClient(t), Confirmations: scriptedConfirmation("", &out)})
			wantPath := previous
			if test.wantVersion == installerVersion {
				wantPath = current
			}
			if err != nil || install.Path != wantPath || install.Version != test.wantVersion || !IsManagedInstallation(install) || out.Len() != 0 {
				t.Fatalf("install=%#v err=%v unexpected prompt=%q", install, err, out.String())
			}
			status, err := InspectSharedRuntime("7.7.0.1")
			if err != nil || status.Selected == nil || status.Selected.Version != test.inspectVersion {
				t.Fatalf("status=%#v err=%v", status, err)
			}
		})
	}
}

func TestManagedInstallVerifiedDownloadAndFailures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX test installer")
	}
	for _, scenario := range []string{"success", "repair", "repair-exit", "checksum", "exit", "metadata"} {
		t.Run(scenario, func(t *testing.T) {
			root := managedTestEnvironment(t)
			version := installerVersion
			if scenario == "metadata" {
				version = "7.6.0.1"
			}
			script := fmt.Sprintf(`#!/bin/sh
while [ "$#" -gt 0 ]; do
 if [ "$1" = "--prefix" ]; then shift; prefix="$1"; fi
 shift
done
mkdir -p "$prefix/rti_connext_dds-7.7.0/bin" "$prefix/rti_connext_dds-7.7.0/doc" "$prefix/rti_connext_dds-7.7.0/lib"
printf '#!/bin/sh\n' > "$prefix/rti_connext_dds-7.7.0/bin/rtiroutingservice"
chmod +x "$prefix/rti_connext_dds-7.7.0/bin/rtiroutingservice"
cp "$prefix/rti_connext_dds-7.7.0/bin/rtiroutingservice" "$prefix/rti_connext_dds-7.7.0/bin/rtiddsspy"
cp "$prefix/rti_connext_dds-7.7.0/bin/rtiroutingservice" "$prefix/rti_connext_dds-7.7.0/bin/rticollectorservicelite"
printf '<rti><host><base_version>%s</base_version><install_dirname>rti_connext_dds-7.7.0</install_dirname></host></rti>' > "$prefix/rti_connext_dds-7.7.0/rti_versions.xml"
echo installed
`, version)
			if scenario == "exit" || scenario == "repair-exit" {
				script = "#!/bin/sh\nexit 1\n"
			}
			artifact, artifactErr := bundledInstaller(Platform())
			if artifactErr != nil {
				t.Fatal(artifactErr)
			}
			artifact.sha256 = fmt.Sprintf("%x", sha256.Sum256([]byte(script)))
			if scenario == "checksum" {
				artifact.sha256 = strings.Repeat("b", 64)
			}
			paths := artifact.sharedPaths(root)
			getFixture := func(string) (*http.Response, error) {
				return &http.Response{StatusCode: 200, ContentLength: -1, Body: io.NopCloser(strings.NewReader(script))}, nil
			}
			var repairedDirectory string
			if scenario == "repair" || scenario == "repair-exit" {
				repairedDirectory = writeSharedArtifactFixture(t, root, artifact, installerVersion, []string{CLIConsumerID}, nil)
				if err := os.Remove(Executable(repairedDirectory, "rtiddsspy")); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(repairedDirectory, "incomplete"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, _, err := installSharedArtifact(DiscoveryOptions{
				HTTPClient:    &http.Client{Transport: testRoundTripper(func(r *http.Request) (*http.Response, error) { return getFixture(r.URL.String()) })},
				Confirmations: scriptedConfirmation("2\n", io.Discard),
				Output:        io.Discard,
			}, artifact, installFlowUpdate, "")
			if scenario == "success" || scenario == "repair" {
				if err != nil || result.Version != installerVersion {
					t.Fatalf("%#v %v", result, err)
				}
				for _, name := range []string{"doc", "lib"} {
					if _, err := os.Lstat(filepath.Join(result.Path, name)); !os.IsNotExist(err) {
						t.Fatalf("%s was not trimmed: %v", name, err)
					}
				}
				meta, metaErr := readInstallationOwnership(paths.Prefix)
				if metaErr != nil || meta == nil || !meta.HasConsumer(CLIConsumerID) {
					t.Fatalf("ownership metadata not written: %+v %v", meta, metaErr)
				}
				cliDir, _ := cliRoot()
				logs, _ := filepath.Glob(filepath.Join(cliDir, "logs", "*.log"))
				if len(logs) != 1 {
					t.Fatal(logs)
				}
				data, _ := os.ReadFile(logs[0])
				if !strings.Contains(string(data), "installed") {
					t.Fatal(string(data))
				}
			} else if err == nil {
				t.Fatal("expected failure")
			}
			if scenario == "metadata" {
				if _, err := os.Stat(filepath.Join(paths.Directory, "doc")); err != nil {
					t.Fatalf("invalid installation modified before validation: %v", err)
				}
			}
			if scenario == "repair" || scenario == "repair-exit" {
				if _, err := os.Stat(filepath.Join(repairedDirectory, "incomplete")); !os.IsNotExist(err) {
					t.Fatal("incomplete tree was not replaced")
				}
			}
			if scenario == "checksum" {
				if _, err := os.Stat(filepath.Join(root, installerVersion)); !os.IsNotExist(err) {
					t.Fatalf("unverified installer executed: %v", err)
				}
			}
			// Shared root lock directory must be released after completion.
			if _, err := os.Stat(filepath.Join(root, InstallationLockDirName)); !os.IsNotExist(err) {
				t.Fatalf("shared root lock was not released: %v", err)
			}
		})
	}
}

func TestVersionIgnoresUnrelatedParentVersion(t *testing.T) {
	directory := createConnextInstall(t, filepath.Join(t.TempDir(), "1.2.3"), "7.7.0", "rtiroutingservice")
	install, err := ValidateInstall(directory, DiscoveryOptions{})
	if err != nil || install.Version != "7.7.0" {
		t.Fatalf("%#v %v", install, err)
	}
}

func TestPlatformInstallerCommands(t *testing.T) {
	for _, platform := range []string{"linux", "windows", "darwin"} {
		t.Run(platform, func(t *testing.T) {
			oldPlatform, oldRun := Platform, runInstallerCommand
			Platform = func() (string, string) { return platform, "arm64" }
			t.Cleanup(func() { Platform, runInstallerCommand = oldPlatform, oldRun })
			installer := filepath.Join(t.TempDir(), "installer")
			if err := os.WriteFile(installer, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			prefix := filepath.Join(t.TempDir(), "space in prefix")
			var calls []string
			runInstallerCommand = func(ctx context.Context, command string, args []string, output, stderr io.Writer, respond func(string) string) error {
				calls = append(calls, command)
				if command == "hdiutil" {
					if args[0] == "attach" {
						mount := args[5]
						fmt.Fprintf(output, "<plist><dict><key>mount-point</key><string>%s</string></dict></plist>", mount)
						app := filepath.Join(mount, "Installer.app", "Contents", "MacOS")
						if err := os.MkdirAll(app, 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(app, "installbuilder.sh"), nil, 0o700); err != nil {
							t.Fatal(err)
						}
					} else if args[0] == "detach" {
						if err := os.RemoveAll(filepath.Join(args[1], "Installer.app")); err != nil {
							t.Fatal(err)
						}
					}
					return nil
				}
				if platform == "windows" {
					if strings.Join(args, "|") != "--allow_unattended|true|--mode|unattended|--unattendedmodeui|minimalWithDialogs|--prefix|"+prefix+"|--disable_copy_examples|true" {
						t.Fatal(args)
					}
				} else if strings.Join(args, "|") != "--mode|text|--prefix|"+prefix {
					t.Fatal(args)
				}
				// Even on installer failure macOS must detach its image.
				return fmt.Errorf("installer failed")
			}
			if err := runManagedInstaller(installer, prefix, io.Discard); err == nil {
				t.Fatal("expected installer error")
			}
			if platform == "darwin" {
				if len(calls) != 3 || calls[0] != "hdiutil" || calls[2] != "hdiutil" {
					t.Fatal(calls)
				}
			} else if len(calls) != 1 || calls[0] != installer {
				t.Fatal(calls)
			}
		})
	}
}

func TestMissingMetadataInstallationIsRejectedWithoutConfirmation(t *testing.T) {
	root := managedTestEnvironment(t)
	artifact, err := bundledInstaller(Platform())
	if err != nil {
		t.Fatal(err)
	}
	paths := artifact.sharedPaths(root)
	writeManagedFixture(t, paths.Prefix, installerVersion)
	if _, err := DiscoverInstall(map[string]string{}, DiscoveryOptions{}); err == nil {
		t.Fatal("discovered installation without ownership metadata")
	}
	if _, err := os.Stat(paths.Prefix); err != nil {
		t.Fatal("existing installation removed")
	}
}

func TestMissingManagedInstallRequiresConsentBeforeDownload(t *testing.T) {
	for _, mode := range []string{"enter", "cancel", "eof", "no-prompt"} {
		t.Run(mode, func(t *testing.T) {
			root := managedTestEnvironment(t)
			var out bytes.Buffer
			options := DiscoveryOptions{AcceptExternalNDDSHome: true, HTTPClient: rejectDownloadClient(t)}
			if mode != "no-prompt" {
				input := ""
				if mode == "enter" {
					input = "\n"
				}
				if mode == "cancel" {
					input = "1\n"
				}
				options.Confirmations = scriptedConfirmation(input, &out)
			}
			if _, err := selectOrInstallManaged(options); err == nil {
				t.Fatal("expected cancellation or missing consent")
			}
			if _, err := os.Stat(filepath.Join(root, installerVersion)); !os.IsNotExist(err) {
				t.Fatal("installation prefix created without consent")
			}
		})
	}
}

func TestAlternativeInstallationHintUsesHostScript(t *testing.T) {
	old := Platform
	t.Cleanup(func() { Platform = old })
	for _, test := range []struct{ platform, arch, shell, script string }{
		{"darwin", "arm64", "/bin/zsh", "rtisetenv_arm64Darwin23clang16.0.zsh"},
		{"darwin", "arm64", "/bin/bash", "rtisetenv_arm64Darwin23clang16.0.bash"},
		{"linux", "amd64", "/bin/bash", "rtisetenv_x64Linux4gcc8.5.0.bash"},
		{"linux", "arm64", "/bin/tcsh", "rtisetenv_armv8Linux4gcc8.5.0.tcsh"},
		{"windows", "amd64", "", "rtisetenv_x64Win64VS2017.bat"},
	} {
		Platform = func() (string, string) { return test.platform, test.arch }
		t.Setenv("SHELL", test.shell)
		hint := alternativeInstallationHint()
		if !strings.Contains(hint, test.script) {
			t.Fatalf("incorrect script: %s", hint)
		}
		if test.platform == "windows" && !strings.Contains(hint, "cmd.exe") {
			t.Fatal(hint)
		}
		if test.platform != "windows" && !strings.Contains(hint, "source ") {
			t.Fatal(hint)
		}
	}
}

type testRoundTripper func(*http.Request) (*http.Response, error)

func (f testRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
