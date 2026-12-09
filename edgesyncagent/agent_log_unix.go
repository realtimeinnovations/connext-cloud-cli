//go:build unix

// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package edgesyncagent

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func openAgentLog(path string) (*os.File, error) {
	// Reject symlinks atomically and avoid blocking on a FIFO before Stat.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		switch {
		case !info.Mode().IsRegular():
			err = fmt.Errorf("not a regular file")
		case info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()):
			err = fmt.Errorf("log file belongs to another account: %w", os.ErrPermission)
		case info.Mode() != 0o600:
			err = f.Chmod(0o600)
			if err == nil {
				info, err = f.Stat()
			}
			if err == nil && info.Mode() != 0o600 {
				err = fmt.Errorf("filesystem did not apply owner-only log permissions")
			}
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
