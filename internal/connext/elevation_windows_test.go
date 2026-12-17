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
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestInstallerElevationGuards(t *testing.T) {
	if _, ok := InstallerHelper([]string{"runtime", "update"}); ok {
		t.Fatal("intercepted a regular command")
	}
	for _, args := range [][]string{{helperFlag}, {helperFlag, "0", "0", "0", "downloads"}, {helperFlag, "1", "2", "3", "other.exe"}} {
		if code, ok := InstallerHelper(args); !ok || code != helperFailed {
			t.Fatalf("accepted malformed request %q", args)
		}
	}
	for _, cause := range []error{windows.ERROR_ACCESS_DENIED, windows.ERROR_FILE_NOT_FOUND, context.Canceled, ErrUncertainInstallerShutdown} {
		if err := retryElevatedInstaller(t.Context(), "", "", io.Discard, io.Discard, cause); err != cause {
			t.Errorf("changed error %v to %v", cause, err)
		}
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		return
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := retryElevatedInstaller(ctx, "", "", io.Discard, io.Discard, windows.ERROR_ELEVATION_REQUIRED); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	a, err := bundledInstaller("windows", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	paths, err := helperPaths(a)
	if err != nil {
		t.Fatal(err)
	}
	cached, err := helperCachePath(a, "temp")
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{cached, t.TempDir()}, {filepath.Join(t.TempDir(), filepath.Base(cached)), paths.Prefix}} {
		if err := retryElevatedInstaller(t.Context(), pair[0], pair[1], io.Discard, io.Discard, windows.ERROR_ELEVATION_REQUIRED); !errors.Is(err, windows.ERROR_ELEVATION_REQUIRED) {
			t.Errorf("unexpected elevation for invalid path: %v", err)
		}
	}
}

func installerJunction(t *testing.T, link, target string) {
	t.Helper()
	// Directory junctions work without developer mode or administrator rights.
	if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("create junction: %v: %s", err, out)
	}
}

func resolvedJunctionTarget(t *testing.T, dir string) string {
	t.Helper()
	// Windows runners can use an 8.3 alias in TEMP. Expand only the
	// existing fixture base, before appending any generated paths.
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestInstallerHelperRelocatedRoot(t *testing.T) {
	managedTestEnvironment(t)
	local := os.Getenv("LOCALAPPDATA")
	base := filepath.Join(t.TempDir(), "shared RTI data")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	installerJunction(t, filepath.Join(local, ".rti"), base)
	a, err := bundledInstaller(Platform())
	if err != nil {
		t.Fatal(err)
	}
	root, err := managedRoot()
	if err != nil {
		t.Fatal(err)
	}
	paths, err := helperPathsAt(a, local)
	wantRoot := filepath.Join(resolvedJunctionTarget(t, base), "installations")
	if err != nil || paths != a.sharedPaths(root) || paths.InstallationsRoot != wantRoot {
		t.Fatalf("caller root %q, helper paths %+v, want root %q: %v", root, paths, wantRoot, err)
	}
	if err := withInstallationLock(root, func() error {
		if err := prepareSharedInstallation(a.sharedPaths(root), CLIConsumerID); err != nil {
			return err
		}
		return checkInstallRequest(paths, os.Getpid())
	}); err != nil {
		t.Fatal(err)
	}
	installerJunction(t, paths.Directory, t.TempDir())
	if _, err := helperPathsAt(a, local); err == nil {
		t.Fatal("accepted junction at generated runtime directory")
	}
	if _, err := helperPathsAt(a, "relative"); err == nil {
		t.Fatal("accepted relative local application data directory")
	}
}

func TestInstallerHelperRelocatedAncestor(t *testing.T) {
	local := filepath.Join(t.TempDir(), "Local")
	target := t.TempDir()
	installerJunction(t, local, target)
	a, err := bundledInstaller("windows", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	paths, err := helperPathsAt(a, local)
	wantRoot := filepath.Join(resolvedJunctionTarget(t, target), ".rti", "installations")
	if err != nil || paths.InstallationsRoot != wantRoot {
		t.Fatalf("root for relocated LocalAppData %q, want %q: %v", paths.InstallationsRoot, wantRoot, err)
	}
	installerJunction(t, filepath.Join(target, ".rti"), filepath.Join(target, "missing"))
	if _, err := helperPathsAt(a, local); err == nil {
		t.Fatal("accepted dangling .rti junction")
	}
}

func TestInstallerHelperRelocatedCache(t *testing.T) {
	for _, cache := range []string{"downloads", "temp"} {
		t.Run(cache, func(t *testing.T) {
			managedTestEnvironment(t)
			home, _ := UserHomeDir()
			dir := filepath.Join(home, "Downloads")
			base := filepath.Join(t.TempDir(), "installer cache")
			if err := os.Mkdir(base, 0700); err != nil {
				t.Fatal(err)
			}
			if cache == "temp" {
				if err := os.WriteFile(dir, nil, 0600); err != nil {
					t.Fatal(err)
				}
				dir = filepath.Join(home, "temporary")
				t.Setenv("TEMP", dir)
				t.Setenv("TMP", dir)
			}
			installerJunction(t, dir, base)
			body := []byte("cached installer fixture")
			a := installerArtifact{url: "https://example.invalid/test.exe", sha256: fmt.Sprintf("%x", sha256.Sum256(body))}
			target := filepath.Join(resolvedJunctionTarget(t, base), a.sha256+"-test.exe")
			if err := os.WriteFile(target, body, 0600); err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Transport: testRoundTripper(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("unexpected download")
			})}
			caller, err := cachedInstaller(t.Context(), a.url, a.sha256, client, io.Discard)
			if err != nil || caller != target {
				t.Fatalf("caller cache path %q, want %q: %v", caller, target, err)
			}
			resolve := func() (string, error) {
				if cache == "temp" {
					return helperCachePath(a, "temp")
				}
				return helperCachePathIn(a, dir)
			}
			if helper, err := resolve(); err != nil || helper != caller {
				t.Fatalf("helper cache path %q, want %q: %v", helper, caller, err)
			}
			if _, err := helperCachePath(a, base); err == nil {
				t.Fatal("accepted an arbitrary path instead of a cache selector")
			}
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			installerJunction(t, target, home)
			if _, err := resolve(); err == nil {
				t.Fatal("accepted junction at generated installer filename")
			}
		})
	}
}

func TestInstallerHelperRejectsCorruptCache(t *testing.T) {
	a, err := bundledInstaller("windows", runtime.GOARCH)
	if err != nil {
		t.Skip(err)
	}
	dir := filepath.Join(t.TempDir(), "temporary")
	target := t.TempDir()
	installerJunction(t, dir, target)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
	if err := os.WriteFile(filepath.Join(target, installerCacheName(a.url, a.sha256)), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	err = runElevatedInstaller(t.Context(), os.Getpid(), "temp", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "SHA-256 verification failed") {
		t.Fatalf("expected checksum rejection before launch, got %v", err)
	}
}

func TestElevatedInstallerRequest(t *testing.T) {
	root := managedTestEnvironment(t)
	a, err := bundledInstaller(Platform())
	if err != nil {
		t.Fatal(err)
	}
	paths := a.sharedPaths(root)
	if err := withInstallationLock(root, func() error {
		if err := prepareSharedInstallation(paths, CLIConsumerID); err != nil {
			return err
		}
		if err := checkInstallRequest(paths, os.Getpid()); err != nil {
			return err
		}
		if err := checkInstallRequest(paths, os.Getpid()+1); err == nil {
			return errors.New("wrong lock owner accepted")
		}
		if err := os.Mkdir(paths.Directory, 0700); err != nil {
			return err
		}
		if err := checkInstallRequest(paths, os.Getpid()); err == nil {
			return errors.New("existing runtime accepted")
		}
		if err := os.Remove(paths.Directory); err != nil {
			return err
		}
		meta, err := readInstallationOwnership(paths.Prefix)
		if err != nil {
			return err
		}
		meta.AddConsumer("other")
		if err := writeInstallationOwnership(paths.Prefix, meta); err != nil {
			return err
		}
		if err := checkInstallRequest(paths, os.Getpid()); err == nil {
			return errors.New("owned prefix accepted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := checkInstallRequest(paths, os.Getpid()); err == nil {
		t.Fatal("no lock")
	}
}

type failingHelperLog struct {
	writes int
	cancel context.CancelFunc
}

func (w *failingHelperLog) Write([]byte) (int, error) {
	w.writes++
	if w.cancel != nil {
		w.cancel()
	}
	return 0, errors.New("test log disk full")
}

func TestInstallerHelperLogFailure(t *testing.T) {
	if mode := os.Getenv("RTICLOUD_TEST_LOG_HELPER"); mode != "" {
		var start [1]byte
		if _, err := io.ReadFull(os.Stdin, start[:]); err != nil || start[0] != 1 {
			os.Exit(2)
		}
		// Exceed the capacity of an anonymous pipe even after the first read.
		if _, err := io.Copy(os.Stdout, strings.NewReader(strings.Repeat("x", 2<<20))); err != nil {
			os.Exit(3)
		}
		switch mode {
		case "cancel":
			if _, err := os.Stdin.Read(start[:]); err != io.EOF {
				os.Exit(4)
			}
			os.Exit(helperCancelled)
		case "uncertain":
			os.Exit(helperUncertain)
		}
		os.Exit(0)
	}

	for _, tc := range []struct {
		mode string
		code int
		want error
	}{
		{"success", 0, nil},
		{"cancel", helperCancelled, context.Canceled},
		{"uncertain", helperUncertain, ErrUncertainInstallerShutdown},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			root := managedTestEnvironment(t)
			control, signal, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer control.Close()
			defer signal.Close()
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()

			// Bound a regression independently of the cancellation being tested.
			timeout, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			cmd := exec.CommandContext(timeout, os.Args[0], "-test.run=^TestInstallerHelperLogFailure$")
			cmd.Env = append(os.Environ(), "RTICLOUD_TEST_LOG_HELPER="+tc.mode)
			cmd.Stdin, cmd.Stdout = control, writer
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			log := &failingHelperLog{}
			if tc.mode == "cancel" {
				log.cancel = cancel
			}
			var out bytes.Buffer
			err = withInstallationLock(root, func() error {
				if err := cmd.Start(); err != nil {
					return err
				}
				defer cmd.Wait()
				process, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid))
				if err != nil {
					_ = cmd.Process.Kill()
					return err
				}
				defer windows.CloseHandle(process)
				return waitInstallerHelper(ctx, process, signal, reader, writer, log, &out)
			})
			if timeout.Err() != nil || !errors.Is(err, tc.want) || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code {
				t.Fatalf("helper status %v, wait error %v, timeout %v", cmd.ProcessState, err, timeout.Err())
			}
			if log.writes != 1 || strings.Count(out.String(), "test log disk full") != 1 {
				t.Fatalf("log writes %d, warning %q", log.writes, out.String())
			}
			_, err = os.Stat(filepath.Join(root, InstallationLockDirName))
			if tc.want == ErrUncertainInstallerShutdown && err != nil || tc.want != ErrUncertainInstallerShutdown && !os.IsNotExist(err) {
				t.Fatalf("unexpected installation lock state: %v", err)
			}
		})
	}
}

func TestInstallerHelperExitStatus(t *testing.T) {
	if err := installerHelperResult(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if err := installerHelperResult(t.Context(), helperCancelled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := installerHelperResult(t.Context(), helperFailed); err == nil || errors.Is(err, ErrUncertainInstallerShutdown) {
		t.Fatal(err)
	}
	for _, code := range []uint32{helperUncertain, 1, 0xc0000005} {
		if err := installerHelperResult(t.Context(), code); !errors.Is(err, ErrUncertainInstallerShutdown) {
			t.Errorf("unknown shutdown %d: %v", code, err)
		}
	}
}

func TestInstallerControlPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	dup, err := parentPipe(windows.CurrentProcess(), fmt.Sprint(r.Fd()), windows.GENERIC_READ)
	if err != nil {
		t.Fatal(err)
	}
	defer dup.Close()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	var buf [1]byte
	if _, err := dup.Read(buf[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("missing parent exit indication: %v", err)
	}
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if p, err := parentPipe(windows.CurrentProcess(), fmt.Sprint(f.Fd()), windows.GENERIC_WRITE); err == nil {
		p.Close()
		t.Fatal("accepted ordinary file")
	}
}
