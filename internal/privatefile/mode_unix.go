//go:build unix && !darwin

// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package privatefile

import (
	"os"
	"path/filepath"
)

func createPrivate(path string) (*os.File, error) {
	return publishPrivate(filepath.Dir(path), path)
}

func setPrivatePermissions(f *os.File, mode os.FileMode) error {
	return f.Chmod(mode)
}
