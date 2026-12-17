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

	"github.com/realtimeinnovations/connext-cloud-cli/internal/fileoutput"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/rtipaths"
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
	var cache string
	for _, candidate := range []string{"downloads", "temp"} {
		if path, err := helperCachePath(artifact, candidate); err == nil && strings.EqualFold(installer, path) {
			cache = candidate
			break
		}
	}
	if cache == "" {
		return fmt.Errorf("cannot elevate an installer outside the verified Connext cache: %w", cause)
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
	if _, err := fmt.Fprintln(log, "Windows requested elevation. Starting the supervised installer helper."); err != nil {
		warnInstallerLog(out, err)
		log = io.Discard
	}
	process, err := launchInstallerHelper([]string{helperFlag, strconv.Itoa(os.Getpid()), fmt.Sprint(control.Fd()), fmt.Sprint(writer.Fd()), cache})
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	return waitInstallerHelper(ctx, process, signal, reader, writer, log, out)
}

func warnInstallerLog(out io.Writer, err error) {
	fmt.Fprintf(out, "Warning: The Connext installation log is incomplete: %v\n", err)
}

func waitInstallerHelper(ctx context.Context, process windows.Handle, signal, reader, writer *os.File, log, out io.Writer) error {
	// Keep both source handles open until the helper has duplicated them.
	copied := make(chan error, 1)
	go func() {
		_, err := io.Copy(log, reader)
		if err != nil {
			// The helper cannot exit if its log pipe fills while we wait for it.
			// A broken log must not interrupt an otherwise healthy installation.
			_, _ = io.Copy(io.Discard, reader)
		}
		copied <- err
	}()
	defer func() {
		if err := <-copied; err != nil {
			warnInstallerLog(out, err)
		}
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
		return fmt.Errorf("%w: waiting for the elevated helper failed (%d, %v)", ErrUncertainInstallerShutdown, wait, waitErr)
	}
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
	return helperPathsAt(artifact, local)
}

// Match rtiRoot and writableDownloadDirectory: only the selected bases may
// be relocated. Never resolve links in generated paths or caller arguments.
func helperPathsAt(a installerArtifact, local string) (sharedInstallationPaths, error) {
	if !filepath.IsAbs(local) {
		return sharedInstallationPaths{}, errors.New("invalid Windows local application data directory")
	}
	root, err := rtipaths.ResolveBaseDirectory(filepath.Join(local, ".rti"))
	if err != nil {
		return sharedInstallationPaths{}, err
	}
	paths := a.sharedPaths(filepath.Join(root, "installations"))
	if err := fileoutput.ValidateWithin(root, paths.Directory, fileoutput.Directory); err != nil {
		return sharedInstallationPaths{}, err
	}
	return paths, nil
}

func helperCachePath(a installerArtifact, cache string) (string, error) {
	switch cache {
	case "downloads":
		home, err := windows.KnownFolderPath(windows.FOLDERID_Profile, 0)
		if err != nil {
			return "", err
		}
		return helperCachePathIn(a, filepath.Join(home, "Downloads"))
	case "temp":
		return helperCachePathIn(a, os.TempDir())
	default:
		return "", errors.New("invalid installer cache selection")
	}
}

func helperCachePathIn(a installerArtifact, dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", errors.New("invalid installer cache location")
	}
	base, err := rtipaths.ResolveBaseDirectory(dir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(base, installerCacheName(a.url, a.sha256))
	if err := fileoutput.ValidateWithin(base, target, fileoutput.File); err != nil {
		return "", err
	}
	return target, nil
}
