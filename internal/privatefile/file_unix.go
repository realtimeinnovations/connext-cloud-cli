//go:build unix

// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package privatefile

import (
	"fmt"
	"os"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

func openExistingLog(path string) (*os.File, error) {
	access := os.O_WRONLY
	if runtime.GOOS == "darwin" {
		// chmod -h opens a readable duplicate of the descriptor.
		access = os.O_RDWR
	}
	// O_NONBLOCK lets us reject a FIFO without waiting for a peer.
	f, err := os.OpenFile(path, access|os.O_APPEND|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if err := restrictOpenFile(f); err != nil {
		f.Close()
		return nil, &os.PathError{Op: "restrict", Path: path, Err: err}
	}
	return f, nil
}

// Publish only an already-private inode. A mount which ignores permission
// changes must never leave a permissive destination for a later key write.
func publishPrivate(dir, path string) (*os.File, error) {
	f, err := os.CreateTemp(dir, ".rticloud-private-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if err = restrictOpenFile(f); err == nil {
		err = os.Link(f.Name(), path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func restrictOpenFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return os.ErrInvalid
	}
	if info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return os.ErrPermission
	}
	return restrictMode(f, 0o600)
}

func restrictMode(f *os.File, mode os.FileMode) error {
	if err := setPrivatePermissions(f, mode); err != nil {
		return err
	}
	// Some mounts accept chmod without changing the visible mode.
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm() != mode {
		return fmt.Errorf("filesystem did not apply owner-only access (mode %03o)", info.Mode().Perm())
	}
	return nil
}
