// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

//go:build windows

package terminal

import (
	"fmt"
	"io"
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SupportsPTY reports whether the current platform supports a pseudo-terminal.
// On Windows, PTY is not supported.
func SupportsPTY() bool {
	return false
}

// Join the job before starting the first tool so even short-lived .bat
// launchers and their children inherit it without a start/assign race.
// The CLI owns the only (non-inheritable) job handle. Deliberately keep it
// open for the process lifetime: Windows closes it even on forced exit,
// terminating the whole tree when the CLI can no longer hold its use lock.
var ensureRuntimeJob = sync.OnceValue(func() error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("create Connext runtime job: %w", err)
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		_ = windows.CloseHandle(job)
		return fmt.Errorf("configure Connext runtime job: %w", err)
	}
	if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		_ = windows.CloseHandle(job)
		return fmt.Errorf("join Connext runtime job: %w", err)
	}
	return nil
})

// StartProcess starts cmd with stdout/stderr pipes and returns them.
// Color output from subprocesses is not available on Windows.
func StartProcess(cmd *exec.Cmd) (io.ReadCloser, io.ReadCloser, error) {
	if err := ensureRuntimeJob(); err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, nil, err
	}
	PrepareProcess(cmd)
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return stdout, stderr, nil
}
