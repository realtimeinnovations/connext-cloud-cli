// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package privatefile

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// An inheritable reader ACL would apply even to a file created with 0600.
// Clear inheritance in an empty staging directory before creating the inode,
// then publish the empty, private file without replacing a concurrent creator.
func createPrivate(path string) (*os.File, error) {
	stage, err := os.MkdirTemp(filepath.Dir(path), ".rticloud-private-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(stage)
	dir, err := os.Open(stage)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := restrictMode(dir, 0o700); err != nil {
		return nil, err
	}
	return publishPrivate(stage, path)
}

func setPrivatePermissions(f *os.File, mode os.FileMode) error {
	var fs unix.Statfs_t
	if err := unix.Fstatfs(int(f.Fd()), &fs); err != nil {
		return err
	}
	if fs.Flags&unix.MNT_IGNORE_OWNERSHIP != 0 {
		return fmt.Errorf("volume ignores file ownership")
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	// macOS evaluates inherited and explicit ACLs before BSD mode bits.
	// -hN opens the descriptor and clears its ACL using fchmodx_np. Passing
	// the open file avoids a second lookup of the user's path.
	cmd := exec.Command("/bin/chmod", "-hN", "/dev/fd/3")
	cmd.ExtraFiles = []*os.File{f}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("clear file ACL: %w (%s)", err, out)
	}
	return nil
}
