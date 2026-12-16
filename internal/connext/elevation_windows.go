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
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	helperFlag      = "--internal-connext-installer"
	helperFailed    = 10
	helperCancelled = 11
	helperUncertain = 12
)

// SHELLEXECUTEINFOW. ShellExecute alone cannot return a waitable handle.
type shellExecuteInfo struct {
	size, mask                        uint32
	window                            windows.Handle
	verb, file, parameters, directory *uint16
	show                              int32
	instance                          windows.Handle
	idList                            uintptr
	class                             *uint16
	classKey                          windows.Handle
	hotKey                            uint32
	icon, process                     windows.Handle
}

var shellExecuteEx = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

func launchInstallerHelper(args []string) (windows.Handle, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return 0, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err != nil && !errors.Is(err, windows.Errno(1)) {
		return 0, fmt.Errorf("initialize Windows shell: %w", err)
	}
	defer windows.CoUninitialize()
	const (
		noCloseProcess = 0x40
		noAsync        = 0x100
		noUI           = 0x400
	)
	info := shellExecuteInfo{
		mask:       noCloseProcess | noAsync | noUI,
		verb:       windows.StringToUTF16Ptr("runas"),
		file:       windows.StringToUTF16Ptr(exe),
		parameters: windows.StringToUTF16Ptr(windows.ComposeCommandLine(args)),
		directory:  windows.StringToUTF16Ptr(dir),
		show:       windows.SW_HIDE,
	}
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, err := shellExecuteEx.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return 0, fmt.Errorf("Windows administrator approval was declined. Run rticloud runtime update to retry: %w", context.Canceled)
		}
		return 0, fmt.Errorf("request Windows administrator approval: %w", err)
	}
	if info.process == 0 {
		return 0, fmt.Errorf("Windows returned no installer helper handle: %w", ErrUncertainInstallerShutdown)
	}
	return info.process, nil
}

// The original CLI owns all metadata, locks and log files. Only the installer
// runs in the elevated helper. The two anonymous pipes outlive the UAC prompt
// but closing the control writer (including on a crash) cancels the job.
func retryElevatedInstaller(ctx context.Context, installer, prefix string, log, out io.Writer, cause error) error {
	if !errors.Is(cause, windows.ERROR_ELEVATION_REQUIRED) || windows.GetCurrentProcessToken().IsElevated() {
		return cause
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	artifact, err := bundledInstaller("windows", runtime.GOARCH)
	if err != nil {
		return err
	}
	paths, err := helperPaths(artifact)
	if err != nil {
		return err
	}
	if !strings.EqualFold(paths.Prefix, prefix) {
		return fmt.Errorf("administrator approval requires the current Windows user's shared Connext folder: %w", cause)
	}
	cache := "downloads"
	if !strings.EqualFold(installer, helperCachePath(artifact, cache)) {
		cache = "temp"
		if !strings.EqualFold(installer, helperCachePath(artifact, cache)) {
			return fmt.Errorf("cannot elevate an installer outside the verified Connext cache: %w", cause)
		}
	}
	control, signal, err := os.Pipe()
	if err != nil {
		return err
	}
	defer control.Close()
	defer signal.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	defer writer.Close()
	fmt.Fprintln(out, "Windows requires administrator permission to install Connext. Approve the Windows prompt to continue.")
	fmt.Fprintln(log, "Windows requested elevation. Starting the supervised installer helper.")
	process, err := launchInstallerHelper([]string{helperFlag, strconv.Itoa(os.Getpid()), fmt.Sprint(control.Fd()), fmt.Sprint(writer.Fd()), cache})
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	// Keep both source handles open until the helper has duplicated them.
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(log, reader)
	}()
	stop := context.AfterFunc(ctx, func() { _ = signal.Close() })
	defer stop()
	if ctx.Err() == nil {
		_, _ = signal.Write([]byte{1})
	}
	wait, waitErr := windows.WaitForSingleObject(process, windows.INFINITE)
	_ = writer.Close()
	if waitErr != nil || wait != windows.WAIT_OBJECT_0 {
		_ = signal.Close()
		_ = reader.Close()
		<-copied
		return fmt.Errorf("%w: waiting for the elevated helper failed (%d, %v)", ErrUncertainInstallerShutdown, wait, waitErr)
	}
	<-copied
	var code uint32
	if err := windows.GetExitCodeProcess(process, &code); err != nil {
		return fmt.Errorf("%w: %v", ErrUncertainInstallerShutdown, err)
	}
	return installerHelperResult(ctx, code)
}

func installerHelperResult(ctx context.Context, code uint32) error {
	switch code {
	case 0:
		return ctx.Err()
	case helperFailed:
		return errors.New("the elevated Connext installer failed. Check the installation log and use the same Windows account for administrator approval")
	case helperCancelled:
		return context.Canceled
	default:
		return fmt.Errorf("%w: elevated installer helper exited with code %d", ErrUncertainInstallerShutdown, code)
	}
}

// Derive both paths from the pinned catalog and the elevated account. The
// helper accepts neither a command line to execute nor an installation target.
func helperPaths(artifact installerArtifact) (sharedInstallationPaths, error) {
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return sharedInstallationPaths{}, err
	}
	return artifact.sharedPaths(filepath.Join(local, ".rti", "installations")), nil
}

func helperCachePath(a installerArtifact, cache string) string {
	dir := os.TempDir()
	if cache == "downloads" {
		home, err := windows.KnownFolderPath(windows.FOLDERID_Profile, 0)
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, "Downloads")
	}
	return filepath.Join(dir, a.sha256+"-"+filepath.Base(a.url))
}
