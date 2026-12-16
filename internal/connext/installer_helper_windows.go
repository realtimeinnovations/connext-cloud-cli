// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
)

// InstallerHelper handles only the private, one-shot UAC entry point. Run it
// before loading credentials, preferences, or any other user configuration.
func InstallerHelper(args []string) (int, bool) {
	if len(args) == 0 || args[0] != helperFlag {
		return 0, false
	}
	if len(args) != 5 || (args[4] != "downloads" && args[4] != "temp") || !windows.GetCurrentProcessToken().IsElevated() {
		return helperFailed, true
	}
	pid, err := strconv.ParseUint(args[1], 10, 32)
	if err != nil || pid == 0 {
		return helperFailed, true
	}
	parent, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return helperFailed, true
	}
	defer windows.CloseHandle(parent)
	exe, err := os.Executable()
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	if err != nil || windows.QueryFullProcessImageName(parent, 0, &buf[0], &n) != nil || !strings.EqualFold(exe, windows.UTF16ToString(buf[:n])) {
		return helperFailed, true
	}
	control, err := parentPipe(parent, args[2], windows.GENERIC_READ)
	if err != nil {
		return helperFailed, true
	}
	defer control.Close()
	log, err := parentPipe(parent, args[3], windows.GENERIC_WRITE)
	if err != nil {
		return helperFailed, true
	}
	defer log.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var start [1]byte
	if _, err := io.ReadFull(control, start[:]); err != nil || start[0] != 1 {
		return helperCancelled, true
	}
	go func() {
		var b [1]byte
		_, _ = control.Read(b[:])
		cancel()
	}()
	err = runElevatedInstaller(ctx, int(pid), args[4], log)
	if err == nil {
		return 0, true
	}
	fmt.Fprintf(log, "Elevated Connext installer: %v\n", err)
	switch {
	case errors.Is(err, ErrUncertainInstallerShutdown):
		return helperUncertain, true
	case errors.Is(err, context.Canceled):
		return helperCancelled, true
	default:
		return helperFailed, true
	}
}

func parentPipe(parent windows.Handle, value string, access uint32) (*os.File, error) {
	id, err := strconv.ParseUint(value, 10, strconv.IntSize)
	if err != nil {
		return nil, err
	}
	var h windows.Handle
	if err := windows.DuplicateHandle(parent, windows.Handle(id), windows.CurrentProcess(), &h, access, false, 0); err != nil {
		return nil, err
	}
	if kind, err := windows.GetFileType(h); err != nil || kind != windows.FILE_TYPE_PIPE {
		_ = windows.CloseHandle(h)
		return nil, errors.New("invalid installer pipe")
	}
	return os.NewFile(uintptr(h), "installer-pipe"), nil
}

func checkInstallRequest(paths sharedInstallationPaths, pid int) error {
	owner := filepath.Join(paths.InstallationsRoot, InstallationLockDirName, "owner.json")
	root := filepath.Dir(filepath.Dir(paths.InstallationsRoot))
	for _, path := range []string{owner, filepath.Join(paths.Prefix, InstallationOwnershipFile), paths.Directory} {
		if err := safeManagedPath(root, path); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(owner)
	if err != nil {
		return err
	}
	var lock struct {
		PID      int
		Hostname string
	}
	host, err := os.Hostname()
	if err != nil || json.Unmarshal(data, &lock) != nil || lock.PID != pid || !strings.EqualFold(lock.Hostname, host) {
		return errors.New("the requesting CLI does not own the installation lock")
	}
	meta, err := readInstallationOwnership(paths.Prefix)
	if err != nil {
		return err
	}
	if meta == nil || meta.State != "installing" || meta.SHA256 != paths.SHA256 || len(meta.Consumers) != 0 || len(meta.Sessions) != 0 || meta.IsPendingRemoval() {
		return errors.New("unexpected Connext installation ownership")
	}
	if _, err := os.Lstat(paths.Directory); !os.IsNotExist(err) {
		return errors.New("the Connext destination must be absent before installation")
	}
	return nil
}

func runElevatedInstaller(ctx context.Context, pid int, cache string, log io.Writer) error {
	a, err := bundledInstaller("windows", runtime.GOARCH)
	if err != nil {
		return err
	}
	paths, err := helperPaths(a)
	if err != nil {
		return err
	}
	installer := helperCachePath(a, cache)
	if !filepath.IsAbs(installer) {
		return errors.New("invalid installer cache location")
	}
	// Deny writes and deletion during re-verification and launch.
	locked, err := windows.CreateFile(windows.StringToUTF16Ptr(installer), windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(locked)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(locked, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("installer is a reparse point")
	}
	if err := verifyInstallerContext(ctx, installer, a.sha256); err != nil {
		return err
	}
	if err := checkInstallRequest(paths, pid); err != nil {
		return err
	}
	fmt.Fprintln(log, "Elevated helper verified the pinned installer and installation lock.")
	return executeInstallerCommand(ctx, installer, windowsInstallerArgs(paths.Prefix), log, log, nil)
}
