// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

// Package privatefile creates owner-only credential and log files.
package privatefile

import "os"

// WriteFile creates a private key file or overwrites an existing key in place
// with its existing permissions.
func WriteFile(path string, data []byte) error {
	openExisting := func() (*os.File, error) {
		return os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	}
	f, err := openExisting()
	if os.IsNotExist(err) {
		f, err = createPrivate(path)
		if os.IsExist(err) {
			// A concurrent creator won. Honor its existing access settings.
			f, err = openExisting()
		}
	}
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// OpenAppend creates a private log or restricts an existing log before append.
func OpenAppend(path string) (*os.File, error) {
	f, err := openExistingLog(path)
	if !os.IsNotExist(err) {
		return f, err
	}
	f, err = createPrivate(path)
	if err == nil {
		err = f.Close()
	}
	if err != nil && !os.IsExist(err) {
		return nil, err
	}
	return openExistingLog(path)
}
