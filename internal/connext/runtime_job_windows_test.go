// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/terminal"
	"golang.org/x/sys/windows"
)

// Exercise a real Windows CLI -> batch launcher -> worker process tree.
// Only the CLI holds the shared lock. Killing it must also stop both descendants.
func TestWindowsRuntimeJob(t *testing.T) {
	const role = "RTICLOUD_TEST_RUNTIME_ROLE"
	switch os.Getenv(role) {
	case "worker":
		fmt.Println(os.Getpid())
		time.Sleep(30 * time.Second)
		return
	case "cli":
		lock, err := AcquireRuntimeUseShared()
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Release()
		args := terminal.PrepareCommand([]string{"runtime launcher.bat"})
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Env = append(os.Environ(), role+"=worker")
		out, stderr, err := terminal.StartProcess(cmd)
		if err != nil {
			t.Fatal(err)
		}
		defer stderr.Close()
		defer out.Close()
		fmt.Println(cmd.Process.Pid)
		_, _ = io.Copy(os.Stdout, out)
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		return
	}

	root := managedTestEnvironment(t)
	dir := writeSharedFixture(t, root, installerVersion)
	prefix := filepath.Dir(dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "@echo off\r\n\"" + exe + "\" -test.run=\"^" + t.Name() + "$\"\r\n"
	if err := os.WriteFile(filepath.Join(dir, "runtime launcher.bat"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cli := exec.CommandContext(ctx, exe, "-test.run=^"+t.Name()+"$")
	cli.Dir = dir
	cli.Env = append(os.Environ(), role+"=cli")
	cli.Stderr = os.Stderr
	out, err := cli.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cli.ProcessState == nil {
			_ = cli.Process.Kill()
			_ = cli.Wait()
		}
	}()
	var launcher, worker uint32
	if _, err := fmt.Fscan(out, &launcher, &worker); err != nil {
		t.Fatalf("launching runtime worker: %v", err)
	}
	var handles []windows.Handle
	for _, pid := range []uint32{launcher, worker} {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, pid)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		defer windows.TerminateProcess(h, 1)
		handles = append(handles, h)
	}
	if err := UninstallSharedRuntime(installerVersion, io.Discard); err == nil || !strings.Contains(err.Error(), ErrRuntimeInUse.Error()) {
		t.Fatalf("uninstall while running: %v", err)
	}
	if err := cli.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cli.Wait()
	if result, err := windows.WaitForMultipleObjects(handles, true, 5000); err != nil || result != windows.WAIT_OBJECT_0 {
		t.Fatalf("runtime processes survived CLI exit: wait=%d err=%v", result, err)
	}
	meta, err := readInstallationOwnership(prefix)
	if err != nil || meta == nil || !meta.HasConsumer(CLIConsumerID) || meta.IsPendingRemoval() {
		t.Fatalf("unexpected ownership after crash: %+v %v", meta, err)
	}
	if err := UninstallSharedRuntime(installerVersion, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(prefix); !os.IsNotExist(err) {
		t.Fatalf("runtime not removed: %v", err)
	}
}
