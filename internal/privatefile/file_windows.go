// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package privatefile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func createPrivate(path string) (*os.File, error) {
	// On FAT and other volumes without persistent ACLs, CreateFile can ignore
	// the supplied descriptor. Detect this before creating the destination.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := requireACLs(windows.Handle(dir.Fd())); err != nil {
		return nil, &os.PathError{Op: "create private file", Path: path, Err: err}
	}
	return openWindows(path, windows.CREATE_NEW)
}

func openExistingLog(path string) (*os.File, error) {
	return openWindows(path, windows.OPEN_EXISTING)
}

func openWindows(path string, disposition uint32) (*os.File, error) {
	name, err := nativePath(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sid := user.User.Sid.String()
	// Make the process user the owner and grant only that SID full access.
	// The protected DACL prevents broader permissions inherited from the parent.
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;;FA;;;" + sid + ")")
	if err != nil {
		return nil, err
	}
	attrs := windows.SecurityAttributes{SecurityDescriptor: sd}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	access := uint32(windows.FILE_WRITE_DATA)
	if disposition == windows.OPEN_EXISTING {
		access = windows.READ_CONTROL | windows.WRITE_DAC | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE | windows.FILE_APPEND_DATA
	}
	h, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		&attrs, disposition, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if disposition == windows.OPEN_EXISTING {
		if err := restrictLog(h, user.User.Sid, sd); err != nil {
			windows.CloseHandle(h)
			return nil, &os.PathError{Op: "restrict", Path: path, Err: err}
		}
	}
	return os.NewFile(uintptr(h), path), nil
}

// CreateFile needs an extended-length path on Windows installations where
// long paths are disabled. Keep short paths and existing device paths intact.
func nativePath(path string) (*uint16, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if len(absolute) >= 248 && !strings.HasPrefix(absolute, `\\?\`) && !strings.HasPrefix(absolute, `\\.\`) {
		if strings.HasPrefix(absolute, `\\`) {
			path = `\\?\UNC\` + absolute[2:]
		} else {
			path = `\\?\` + absolute
		}
	}
	return windows.UTF16PtrFromString(path)
}

func restrictLog(h windows.Handle, owner *windows.SID, sd *windows.SECURITY_DESCRIPTOR) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("read file attributes: %w", err)
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return os.ErrInvalid
	}
	if err := requireACLs(h); err != nil {
		return err
	}
	current, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read owner: %w", err)
	}
	fileOwner, _, err := current.Owner()
	if err != nil {
		return err
	}
	if fileOwner == nil || !fileOwner.Equals(owner) {
		return fmt.Errorf("file belongs to another account: %w", os.ErrPermission)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	const securityInfo = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, securityInfo, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("set owner-only DACL: %w", err)
	}
	return nil
}

func requireACLs(h windows.Handle) error {
	var flags uint32
	if err := windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, &flags, nil, 0); err != nil {
		return err
	}
	if flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return windows.ERROR_NOT_SUPPORTED
	}
	return nil
}
