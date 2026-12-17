// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package rtipaths

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/fileoutput"
)

var UserHomeDir = os.UserHomeDir

// Root is the shared RTI directory, including Windows' Local AppData fallback.
func Root(home, platform, localAppData string) string {
	if platform == "windows" {
		if localAppData == "" {
			localAppData = filepath.Join(home, "AppData", "Local")
		}
		return filepath.Join(localAppData, ".rti")
	}
	return filepath.Join(home, ".rti")
}

// ResolveRoot accepts a relocated shared .rti directory, while paths generated
// beneath it (rticloud/auth, installations, etc.) remain subject to validation.
func ResolveRoot(home, platform, localAppData string) (string, error) {
	root := Root(home, platform, localAppData)
	if !filepath.IsAbs(home) || !filepath.IsAbs(root) {
		return "", fmt.Errorf("determine RTI directory: path is not absolute: %s", root)
	}
	return ResolveBaseDirectory(root)
}

// ResolveBaseDirectory accepts relocation of the shared RTI and installer
// cache bases only. Never use it on generated directories or filenames.
func ResolveBaseDirectory(path string) (string, error) {
	resolved, err := fileoutput.ResolveDirectory(path)
	if err == nil || runtime.GOOS != "windows" || !filepath.IsAbs(path) {
		return resolved, err
	}
	// Go reports Windows junctions as ModeIrregular, so EvalSymlinks
	// doesn't follow them. Only follow a readable, live directory junction.
	path = filepath.Clean(path)
	for dir := path; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		info, statErr := os.Lstat(dir)
		if statErr != nil || info.Mode()&os.ModeIrregular == 0 {
			continue
		}
		target, linkErr := os.Readlink(dir)
		if linkErr != nil || !filepath.IsAbs(target) {
			return "", err
		}
		if info, statErr := os.Stat(dir); statErr != nil || !info.IsDir() {
			return "", err
		}
		suffix, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return "", relErr
		}
		return fileoutput.ResolveDirectory(filepath.Join(target, suffix))
	}
	return "", err
}

func CloudRoot() (string, error) {
	_, root, err := resolveHomeAndCloudRoot()
	return root, err
}

func resolveHomeAndCloudRoot() (string, string, error) {
	home, err := UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("determine user home directory: %w", err)
	}
	if home == "" {
		return "", "", fmt.Errorf("determine user home directory: path is empty")
	}
	base, err := ResolveRoot(home, runtime.GOOS, os.Getenv("LOCALAPPDATA"))
	if err != nil {
		return "", "", err
	}
	return home, filepath.Join(base, "rticloud"), nil
}

// ValidateManagedPath checks containment and rejects symlinks throughout the path,
// including ancestors above root. Missing components are allowed for preflight.
func ValidateManagedPath(root, target string) error {
	return fileoutput.ValidateWithin(root, target, fileoutput.FileOrDirectory)
}
