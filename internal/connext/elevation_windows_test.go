// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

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
	for _, pair := range [][2]string{{helperCachePath(a, "downloads"), t.TempDir()}, {filepath.Join(t.TempDir(), "other.exe"), paths.Prefix}} {
		if err := retryElevatedInstaller(t.Context(), pair[0], pair[1], io.Discard, io.Discard, windows.ERROR_ELEVATION_REQUIRED); !errors.Is(err, windows.ERROR_ELEVATION_REQUIRED) {
			t.Errorf("unexpected elevation for invalid path: %v", err)
		}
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
