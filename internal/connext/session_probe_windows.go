//go:build windows

// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"errors"

	"golang.org/x/sys/windows"
)

func probeLocalProcessOS(pid int64) processLiveness {
	return probeWindowsProcess(
		pid,
		func(id uint32) (uintptr, error) {
			handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, id)
			return uintptr(handle), err
		},
		func(handle uintptr) (uint32, error) {
			return windows.WaitForSingleObject(windows.Handle(handle), 0)
		},
		func(handle uintptr) {
			_ = windows.CloseHandle(windows.Handle(handle))
		},
		func(err error) bool { return errors.Is(err, windows.ERROR_INVALID_PARAMETER) },
		func(err error) bool { return errors.Is(err, windows.ERROR_ACCESS_DENIED) },
		windows.WAIT_OBJECT_0,
		uint32(windows.WAIT_TIMEOUT),
	)
}
