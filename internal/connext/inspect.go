// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

type RuntimeUpdateKind uint8

const (
	RuntimeUpdateNone RuntimeUpdateKind = iota
	RuntimeUpdateRecommended
	RuntimeUpdateRequired
)

type CandidateState uint8

const (
	CandidateAbsent CandidateState = iota
	CandidateReady
	CandidateIncomplete
	CandidateDamaged
)

type SharedCandidateInspection struct {
	Artifact       installerArtifact
	Paths          sharedInstallationPaths
	State          CandidateState
	Install        Install
	Ownership      *InstallationOwnership
	OwnedByCLI     bool
	PendingRemoval bool
	MissingTool    string
	Problem        string
	Err            error
}

type SharedRuntimeStatus struct {
	TargetVersion     string
	MinVersion        string
	Selected          *Install
	SelectedOwned     bool
	UpdateKind        RuntimeUpdateKind
	TargetProblem     string
	Damaged           bool
	DamagedVersion    string
	DamagedPath       string
	DamagedProblem    string
	DamagedErr        error
	FoundIncompatible string
	Candidates        []SharedCandidateInspection
}

var managedRequiredTools = []string{"rtiroutingservice", "rticollectorservicelite", "rtiddsspy"}

func managedToolDisplayName(tool string) string {
	switch tool {
	case "rtiddsspy":
		return "Spy launcher"
	case "rtiroutingservice":
		return "Routing Service launcher"
	case "rticollectorservicelite":
		return "Collector Service Lite launcher"
	default:
		return tool
	}
}

// InspectSharedRuntime performs a strictly read-only inspection of the shared
// runtime store under ~/.rti/installations (or %LOCALAPPDATA%\.rti\installations).
// Gateway, Spy, doctor, and update --check all share this selection logic.
func InspectSharedRuntime(minVersion string) (SharedRuntimeStatus, error) {
	if minVersion == "" {
		minVersion = MinManagedConnextVersion
	}
	root, err := managedRoot()
	if err != nil {
		return SharedRuntimeStatus{}, err
	}
	artifacts, err := trustedArtifacts(Platform())
	if err != nil {
		return SharedRuntimeStatus{}, err
	}
	pinned := artifacts[0]
	status := SharedRuntimeStatus{
		TargetVersion: pinned.version,
		MinVersion:    minVersion,
		Candidates:    make([]SharedCandidateInspection, 0, len(artifacts)),
	}
	for _, artifact := range artifacts {
		status.Candidates = append(status.Candidates, inspectSharedCandidate(root, artifact))
	}

	// Selection order:
	// 1. Newest ready CLI-owned build meeting minVersion.
	// 2. Otherwise, newest ready unowned build meeting minVersion.
	var selected *SharedCandidateInspection
	for i := range status.Candidates {
		c := &status.Candidates[i]
		if c.State == CandidateReady && c.OwnedByCLI && CompareVersion(c.Artifact.version, minVersion) >= 0 {
			selected = c
			break
		}
	}
	if selected == nil {
		for i := range status.Candidates {
			c := &status.Candidates[i]
			if c.State == CandidateReady && CompareVersion(c.Artifact.version, minVersion) >= 0 {
				selected = c
				break
			}
		}
	}

	if selected != nil {
		inst := selected.Install
		status.Selected = &inst
		status.SelectedOwned = selected.OwnedByCLI
		if CompareVersion(selected.Artifact.version, pinned.version) < 0 {
			status.UpdateKind = RuntimeUpdateRecommended
			// Surface why the pinned target was skipped if it exists in a damaged/incomplete state.
			if len(status.Candidates) > 0 && status.Candidates[0].State != CandidateAbsent && status.Candidates[0].State != CandidateReady {
				status.TargetProblem = status.Candidates[0].Problem
			}
		} else {
			status.UpdateKind = RuntimeUpdateNone
		}
		return status, nil
	}

	// No usable build meets minVersion. Check if a ready build exists below minVersion.
	for i := range status.Candidates {
		c := &status.Candidates[i]
		if c.State == CandidateReady && c.OwnedByCLI {
			status.FoundIncompatible = c.Artifact.version
			status.UpdateKind = RuntimeUpdateRequired
			return status, nil
		}
	}
	for i := range status.Candidates {
		c := &status.Candidates[i]
		if c.State == CandidateReady {
			status.FoundIncompatible = c.Artifact.version
			status.UpdateKind = RuntimeUpdateRequired
			return status, nil
		}
	}

	// Distinguish a damaged/incomplete shared build from an empty shared store.
	for i := range status.Candidates {
		c := &status.Candidates[i]
		if c.State == CandidateIncomplete || c.State == CandidateDamaged {
			status.Damaged = true
			status.DamagedVersion = c.Artifact.version
			status.DamagedPath = c.Paths.Directory
			status.DamagedProblem = c.Problem
			status.DamagedErr = c.Err
			break
		}
	}

	// If minVersion is higher than the legacy baseline (i.e. a future required
	// update), an empty store also reports RuntimeUpdateRequired.
	if CompareVersion(minVersion, MinManagedConnextVersion) > 0 {
		status.UpdateKind = RuntimeUpdateRequired
	}
	return status, nil
}

func inspectSharedCandidate(root string, artifact installerArtifact) SharedCandidateInspection {
	paths := artifact.sharedPaths(root)
	result := SharedCandidateInspection{
		Artifact: artifact,
		Paths:    paths,
		Install: Install{
			Path:    paths.Directory,
			Version: artifact.version,
			Reason:  "shared Connext runtime",
		},
	}

	rti, err := rtiRoot()
	if err != nil {
		result.State = CandidateDamaged
		result.Err = err
		result.Problem = err.Error()
		return result
	}
	if err := safeManagedPath(rti, paths.Directory); err != nil {
		result.State = CandidateDamaged
		result.Err = err
		result.Problem = fmt.Sprintf("Found %s, but its installation path is unsafe.", artifact.version)
		return result
	}

	ownership, err := readInstallationOwnership(paths.Prefix)
	if err != nil {
		result.State = CandidateDamaged
		result.Err = err
		result.Problem = fmt.Sprintf("Found %s, but its installation metadata is invalid.", artifact.version)
		return result
	}

	if ownership == nil {
		// Check whether the prefix or install directory has unowned files.
		if _, statErr := os.Lstat(paths.Directory); statErr == nil {
			result.State = CandidateDamaged
			result.Err = fmt.Errorf("missing ownership metadata at %s", paths.Prefix)
			result.Problem = fmt.Sprintf("Found %s, but its installation metadata is invalid.", artifact.version)
			return result
		} else if statErr != nil && !os.IsNotExist(statErr) {
			result.State = CandidateDamaged
			result.Err = statErr
			result.Problem = fmt.Sprintf("Found %s, but its installation metadata is invalid.", artifact.version)
			return result
		}
		if entries, readErr := os.ReadDir(paths.Prefix); readErr == nil && len(entries) > 0 {
			result.State = CandidateDamaged
			result.Err = fmt.Errorf("missing ownership metadata at %s", paths.Prefix)
			result.Problem = fmt.Sprintf("Found %s, but its installation metadata is invalid.", artifact.version)
			return result
		}
		result.State = CandidateAbsent
		return result
	}

	result.Ownership = ownership
	result.OwnedByCLI = ownership.HasConsumer(CLIConsumerID)
	result.PendingRemoval = ownership.IsPendingRemoval()

	if ownership.SHA256 != strings.ToLower(artifact.sha256) {
		result.State = CandidateDamaged
		result.Err = ErrShortHashCollision
		result.Problem = fmt.Sprintf("Found %s, but its installation checksum does not match.", artifact.version)
		return result
	}

	if ownership.State != "ready" {
		result.State = CandidateIncomplete
		result.Err = fmt.Errorf("Connext runtime %s installation is incomplete at %s", artifact.version, paths.Directory)
		result.Problem = fmt.Sprintf("The %s installation is incomplete.", artifact.version)
		return result
	}

	if _, err := os.Lstat(paths.Directory); os.IsNotExist(err) {
		result.State = CandidateDamaged
		result.Err = fmt.Errorf("Connext runtime directory is missing at %s", paths.Directory)
		result.Problem = fmt.Sprintf("Found %s, but its installation directory is missing.", artifact.version)
		return result
	} else if err != nil {
		result.State = CandidateDamaged
		result.Err = err
		result.Problem = fmt.Sprintf("Found %s, but its installation metadata is invalid.", artifact.version)
		return result
	}

	if _, err := validateManagedMetadata(paths.Directory, artifact.version); err != nil {
		result.State = CandidateDamaged
		result.Err = err
		result.Problem = fmt.Sprintf("Found %s, but its installation metadata is invalid.", artifact.version)
		return result
	}

	for _, tool := range managedRequiredTools {
		if err := ValidateManagedTool(result.Install, tool, artifact.version); err != nil {
			result.State = CandidateDamaged
			result.MissingTool = tool
			result.Err = err
			result.Problem = fmt.Sprintf("The %s installation is missing the %s.", artifact.version, managedToolDisplayName(tool))
			return result
		}
	}

	result.State = CandidateReady
	return result
}

// InspectManagedInstallation returns the selected usable shared runtime if one
// exists, or reports a damaged shared build without invoking an installer.
func InspectManagedInstallation() (install Install, exists bool, err error) {
	status, statusErr := InspectSharedRuntime(MinManagedConnextVersion)
	if statusErr != nil {
		return Install{}, false, statusErr
	}
	if status.Selected != nil {
		return *status.Selected, true, nil
	}
	if status.Damaged {
		return Install{Path: status.DamagedPath, Version: status.DamagedVersion}, true, status.DamagedErr
	}
	return Install{}, false, nil
}

// ValidateManagedTool shares the same file and version checks as installation.
func ValidateManagedTool(install Install, tool, minimum string) error {
	if _, err := ValidateInstall(install.Path, DiscoveryOptions{ExecutableName: tool, MinVersion: minimum}); err != nil {
		return err
	}
	executable := Executable(install.Path, tool)
	if err := safeManagedPath(install.Path, executable); err != nil {
		return err
	}
	info, err := os.Lstat(executable)
	if err != nil {
		return err
	}
	platform, _ := Platform()
	if !info.Mode().IsRegular() || (platform != "windows" && info.Mode().Perm()&0o111 == 0) {
		return fmt.Errorf("invalid Connext executable: %s", executable)
	}
	return nil
}

// RequiredUpdateError indicates a command requires a newer Connext runtime
// than what is installed (or available).
type RequiredUpdateError struct {
	MinVersion   string
	FoundVersion string
}

func (e *RequiredUpdateError) Error() string {
	headline := RequiredUpdateHeadline(e.MinVersion, e.FoundVersion)
	return headline + "\nRun rticloud runtime update to install a compatible runtime."
}

func RequiredUpdateHeadline(minVersion, foundVersion string) string {
	if foundVersion != "" {
		return fmt.Sprintf("Connext runtime %s or later is required. Found %s.", minVersion, foundVersion)
	}
	return fmt.Sprintf("Connext runtime %s or later is required. No runtime found.", minVersion)
}

func IsRequiredUpdateError(err error) bool {
	var target *RequiredUpdateError
	return errors.As(err, &target)
}

func IsLockBusyError(err error) bool {
	var target *InstallationLockError
	return errors.As(err, &target)
}
