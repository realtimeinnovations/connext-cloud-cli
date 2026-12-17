// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/fileoutput"
)

// File validity matches Studio provisioning: readable, regular, and not a
// symlink. License feature/expiry enforcement remains in the RTI runtime.
func readCopyableLicense(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("license must be a readable regular file: %s", path)
	}
	return os.ReadFile(path)
}

// Environment overrides are read directly by Connext and may be symlinks.
func readEnvironmentLicense(path string) ([]byte, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	return readCopyableLicense(resolved)
}

func managedLicensePath() (string, error) {
	dir, err := cliRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "licenses", LicenseFileName), nil
}

func IsManagedInstallation(install Install) bool {
	rti, err := rtiRoot()
	if err != nil {
		return false
	}
	root, err := managedRoot()
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(root, install.Path)
	if err != nil {
		return false
	}
	parts := strings.Split(relative, string(filepath.Separator))
	if len(parts) != 4 || !exactFourPartVersionRE.MatchString(parts[0]) || !shortHashRE.MatchString(parts[1]) || parts[2] != platformDirectory() {
		return false
	}
	base, err := deriveBaseVersion(parts[0])
	if err != nil || parts[3] != "rti_connext_dds-"+base {
		return false
	}
	return safeManagedPath(rti, install.Path) == nil
}

func writeVerifiedLicense(path string, contents []byte) error {
	rti, err := rtiRoot()
	if err != nil {
		return err
	}
	// An invalid destination entry can be replaced, but no parent symlink is followed.
	if err := safeManagedPath(rti, filepath.Dir(path)); err != nil {
		return err
	}
	if err := fileoutput.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeAtomicLicense(path, contents)
}

// Publish a verified temporary file without writing through the destination entry.
func writeAtomicLicense(path string, contents []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".rti-license-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	defer temporary.Close()
	if _, err := temporary.Write(contents); err != nil {
		return err
	}
	if err := temporary.Sync(); err != nil {
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	verified, err := os.ReadFile(temporary.Name())
	if err != nil {
		return err
	}
	if !bytes.Equal(verified, contents) {
		return fmt.Errorf("license copy verification failed")
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		// Remove a symlink or empty invalid directory, never a directory tree.
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return atomicReplaceFile(temporary.Name(), path)
}

const (
	ImportManagedLicenseLabel  = "Copy and use this license"
	DeclineManagedLicenseLabel = "Choose another license"
)

var ErrLicenseSourceUnreadable = errors.New("license file cannot be read")

// ProvisionManagedLicense checks the saved license unless skipPrecheck is set.
// Importing another source requires confirmation.
// An explicit RTI_LICENSE_FILE is used directly without provisioning.
func ProvisionManagedLicense(install Install, confirm Confirmer, skipPrecheck bool) (bool, error) {
	inspection, err := InspectManagedLicense(install)
	if err != nil {
		return false, err
	}
	if inspection.Contents == nil {
		return false, nil
	}
	if os.Getenv("RTI_LICENSE_FILE") != "" {
		return true, nil
	}
	if inspection.Source != inspection.CanonicalPath {
		return writeLicenseFile(install, inspection.Contents, confirm, inspection.Source, skipPrecheck)
	}
	return writeLicenseFile(install, inspection.Contents, confirm, "", skipPrecheck)
}

// ImportLicenseFile imports a user-supplied readable regular file only after
// confirming the source and destination. Feature metadata is checked unless skipped.
func ImportLicenseFile(install Install, source string, confirm Confirmer, skipPrecheck bool) (bool, error) {
	resolved, contents, err := ReadLicenseSource(source)
	if err != nil {
		return false, err
	}
	return writeLicenseFile(install, contents, confirm, resolved, skipPrecheck)
}

// ReadLicenseSource resolves a user-selected file without modifying it.
func ReadLicenseSource(source string) (string, []byte, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return "", nil, fmt.Errorf("%w: path cannot be empty", ErrLicenseSourceUnreadable)
	}
	if source == "~" || strings.HasPrefix(source, "~/") {
		home, err := UserHomeDir()
		if err != nil {
			return "", nil, err
		}
		if home == "" {
			return "", nil, fmt.Errorf("cannot determine user home directory")
		}
		source = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(source, "~"), "/"))
	}
	source, err := filepath.Abs(source)
	if err != nil {
		return "", nil, err
	}
	contents, err := readCopyableLicense(source)
	if err != nil {
		return "", nil, fmt.Errorf("%w (%s): %w", ErrLicenseSourceUnreadable, source, err)
	}
	return source, contents, nil
}

// SavedLicensePath is the shared store, independent of installed Connext versions.
func SavedLicensePath() (string, error) { return managedLicensePath() }

// SaveManagedLicense accepts only candidates with current required feature metadata.
// Runtime signature and entitlement enforcement remains in Connext.
func SaveManagedLicense(contents []byte) (string, error) {
	if err := ValidateReplacementLicense(contents); err != nil {
		return "", err
	}

	path, err := managedLicensePath()
	if err != nil {
		return "", err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return "", fmt.Errorf("saved license must be a regular file: %s", path)
	} else if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if err := writeVerifiedLicense(path, contents); err != nil {
		return "", err
	}
	return path, nil
}

// LicenseInspection describes the shared license or an import candidate requiring
// confirmation, without copying or downloading. Never emit Contents in a report.
type LicenseInspection struct {
	Source             string
	CanonicalPath      string
	Contents           []byte `json:"-"`
	CopyMatches        bool
	SourceKind         string
	InstallationPath   string
	InstallationExists bool
}

func InspectManagedLicense(install Install) (LicenseInspection, error) {
	result := LicenseInspection{InstallationPath: LicenseFilePath(install)}
	if !IsManagedInstallation(install) {
		return result, fmt.Errorf("not a managed Connext runtime: %s", install.Path)
	}
	if env := os.Getenv("RTI_LICENSE_FILE"); env != "" {
		result.Source = environmentLicensePath()
		result.SourceKind = "environment"
		var err error
		result.Contents, err = readEnvironmentLicense(result.Source)
		return result, err
	}
	rti, err := rtiRoot()
	if err != nil {
		return result, err
	}
	canonical, err := managedLicensePath()
	if err != nil {
		return result, err
	}
	result.CanonicalPath = canonical
	if err := safeManagedPath(rti, filepath.Dir(canonical)); err != nil {
		return result, err
	}
	result.Source = canonical
	result.SourceKind = "saved"
	contents, err := readCopyableLicense(canonical)
	if err != nil {
		if !os.IsNotExist(err) {
			return result, err
		}
		result.SourceKind = "import_candidate"
		result.Source = LicenseFilePath(install)
		contents, err = readCopyableLicense(result.Source)
		if err != nil {
			selected := os.Getenv("NDDSHOME")
			if selected != "" && !sameInstallationPath(selected, install.Path) {
				path := filepath.Join(selected, LicenseFileName)
				if _, statErr := os.Lstat(path); statErr == nil {
					result.Source = path
					contents, err = readCopyableLicense(path)
					if err != nil {
						return result, fmt.Errorf("invalid NDDSHOME license; environment fallback is disabled: %w", err)
					}
				} else if !os.IsNotExist(statErr) {
					return result, statErr
				}
			}
			if contents == nil {
				result.Source, contents = previousManagedLicenseSource(install)
			}
		}
	}
	result.Contents = contents
	if contents != nil {
		current, err := readCopyableLicense(LicenseFilePath(install))
		result.CopyMatches = err == nil && bytes.Equal(current, contents)
		_, statErr := os.Lstat(LicenseFilePath(install))
		result.InstallationExists = !os.IsNotExist(statErr)
	} else {
		result.Source = ""
	}
	return result, nil
}

func previousManagedLicenseSource(current Install) (string, []byte) {
	root, err := managedRoot()
	if err != nil {
		return "", nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil
	}
	sort.Slice(entries, func(i, j int) bool { return CompareVersion(entries[i].Name(), entries[j].Name()) > 0 })
	for _, entry := range entries {
		if !entry.IsDir() || !exactFourPartVersionRE.MatchString(entry.Name()) || CompareVersion(entry.Name(), current.Version) >= 0 {
			continue
		}
		base, err := deriveBaseVersion(entry.Name())
		if err != nil {
			continue
		}
		hashEntries, err := os.ReadDir(filepath.Join(root, entry.Name()))
		if err != nil {
			continue
		}
		for _, hashEntry := range hashEntries {
			if !hashEntry.IsDir() || !shortHashRE.MatchString(hashEntry.Name()) {
				continue
			}
			candidate := Install{Path: filepath.Join(root, entry.Name(), hashEntry.Name(), platformDirectory(), "rti_connext_dds-"+base)}
			if !IsManagedInstallation(candidate) {
				continue
			}
			path := LicenseFilePath(candidate)
			if contents, err := readCopyableLicense(path); err == nil {
				return path, contents
			}
		}
	}
	return "", nil
}

// EnvironmentOverrides keeps subprocesses on the selected installation. An
// explicit RTI_LICENSE_FILE retains its selected file across working directories;
// otherwise managed Connext reads the shared saved license.
func (install Install) EnvironmentOverrides() []string {
	overrides := []string{"NDDSHOME=" + install.Path, "CONNEXTDDS_DIR=" + install.Path}
	if os.Getenv("RTI_LICENSE_FILE") != "" {
		overrides = append(overrides, "RTI_LICENSE_FILE="+environmentLicensePath())
	} else if IsManagedInstallation(install) {
		if path, err := managedLicensePath(); err == nil {
			overrides = append(overrides, "RTI_LICENSE_FILE="+path)
		}
	}
	return overrides
}

// LogSharedLicense records the shared license used by a managed subprocess.
func (install Install) LogSharedLicense(out io.Writer) {
	if os.Getenv("RTI_LICENSE_FILE") != "" || !IsManagedInstallation(install) {
		return
	}
	if path, err := managedLicensePath(); err == nil {
		_, _ = fmt.Fprintf(out, "Using saved Connext license: %s\n", path)
	}
}
