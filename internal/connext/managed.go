// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/realtimeinnovations/connext-cloud-cli/common"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/fileoutput"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/rtipaths"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/terminal"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/tui"
)

var (
	runInstallerCommand = executeInstallerCommand
	hostVersionRE       = regexp.MustCompile(`^(\d+\.\d+\.\d+(?:\.\d+)?)(?:_[A-Za-z0-9._-]+)?$`)
)

func normalizeHostVersion(raw string) (string, bool) {
	match := hostVersionRE.FindStringSubmatch(strings.TrimSpace(raw))
	if len(match) != 2 {
		return "", false
	}
	return match[1], true
}

// Use Studio's Node platform names so both products use the same layout.
func platformDirectory() string {
	platform, arch := Platform()
	if platform == "windows" {
		platform = "win32"
	}
	if arch == "amd64" {
		arch = "x64"
	}
	return platform + "_" + arch
}

func rtiRoot() (string, error) {
	home, err := UserHomeDir()
	if err != nil {
		return "", err
	}
	if home == "" {
		return "", fmt.Errorf("cannot determine user home directory")
	}
	platform, _ := Platform()
	return rtipaths.ResolveRoot(home, platform, os.Getenv("LOCALAPPDATA"))
}

// managedRoot returns the shared RTI installations root (~/.rti/installations
// on Unix, %LOCALAPPDATA%\.rti\installations on Windows).
func managedRoot() (string, error) {
	rti, err := rtiRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(rti, "installations"), nil
}

// cliRoot returns the CLI-private state root (~/.rti/rticloud on Unix,
// %LOCALAPPDATA%\.rti\rticloud on Windows).
func cliRoot() (string, error) {
	rti, err := rtiRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(rti, "rticloud"), nil
}

type installHost struct {
	Version   string `xml:"base_version"`
	Directory string `xml:"install_dirname"`
}

func readInstallHost(directory string) (installHost, error) {
	data, err := os.ReadFile(filepath.Join(directory, "rti_versions.xml"))
	if err != nil {
		return installHost{}, err
	}
	var document struct {
		XMLName xml.Name    `xml:"rti"`
		Host    installHost `xml:"host"`
	}
	err = xml.Unmarshal(data, &document)
	return document.Host, err
}

func safeManagedPath(root, target string) error {
	return rtipaths.ValidateManagedPath(root, target)
}

func validateManagedMetadata(directory, version string) (Install, error) {
	metadata := filepath.Join(directory, "rti_versions.xml")
	if err := safeManagedPath(directory, metadata); err != nil {
		return Install{}, err
	}
	metadataInfo, err := os.Lstat(metadata)
	if err != nil {
		return Install{}, err
	}
	if !metadataInfo.Mode().IsRegular() {
		return Install{}, fmt.Errorf("invalid Connext metadata file: %s", metadata)
	}
	host, err := readInstallHost(directory)
	if err != nil {
		return Install{}, err
	}
	base, err := deriveBaseVersion(version)
	if err != nil {
		return Install{}, err
	}
	hostVersion, ok := normalizeHostVersion(host.Version)
	if !ok || hostVersion != version || host.Directory != "rti_connext_dds-"+base || filepath.Base(directory) != host.Directory {
		return Install{}, fmt.Errorf("invalid Connext metadata at %s: expected version %s (found %q)", directory, version, host.Version)
	}
	return Install{Path: directory, Version: hostVersion, Reason: "shared Connext runtime"}, nil
}

func validateManaged(directory, version string, options DiscoveryOptions) (Install, error) {
	if _, err := validateManagedMetadata(directory, version); err != nil {
		return Install{}, err
	}
	install, err := ValidateInstall(directory, options)
	if err != nil {
		return Install{}, err
	}
	for _, tool := range managedRequiredTools {
		if err := ValidateManagedTool(install, tool, options.MinVersion); err != nil {
			return Install{}, err
		}
	}
	install.Reason = "shared Connext runtime"
	return install, nil
}

func verifyInstaller(file, digest string) error {
	return verifyInstallerContext(context.Background(), file, digest)
}

func verifyInstallerContext(ctx context.Context, file, digest string) error {
	input, err := os.Open(file)
	if err != nil {
		return err
	}
	defer input.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, contextReader{ctx: ctx, reader: input}); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != strings.ToLower(digest) {
		return fmt.Errorf("Connext installer SHA-256 verification failed")
	}
	return nil
}

func installPromptMessage(artifact installerArtifact, directory string) string {
	return fmt.Sprintf(
		"%s\nDownload size  %s\n\nrticloud will install Connext runtime %s into the shared RTI installation folder.\nThese do not modify your own Connext installation.\n\nInstallation folder:\n  %s\n\nChoosing ‘Accept license and install’ accepts the RTI License Agreement\non behalf of all users of the installed software.\n  https://www.rti.com/downloads/license-agreement.html\n\n%s\n\nContinue with installation?",
		tui.StyleStrong("Install Connext runtime "+artifact.version),
		formatSizeMiB(artifact.sizeBytes),
		artifact.version,
		directory,
		tui.Dim(alternativeInstallationHint()),
	)
}

func selectOrInstallManaged(options DiscoveryOptions) (Install, error) {
	options = normalizeOptions(options)
	out := options.Output
	if out == nil {
		out = os.Stdout
	}
	root, err := managedRoot()
	if err != nil {
		return Install{}, err
	}
	status, err := InspectSharedRuntime(options.MinVersion)
	if err != nil {
		return Install{}, err
	}
	if status.Selected != nil {
		if status.SelectedOwned {
			return *status.Selected, nil
		}
		// Unowned ready build found: adopt it under the shared root lock.
		for _, candidate := range status.Candidates {
			if candidate.Paths.Directory == status.Selected.Path {
				var adopted Install
				lockErr := withInstallationLock(root, func() error {
					rechecked := inspectSharedCandidate(root, candidate.Artifact)
					if rechecked.State != CandidateReady {
						return fmt.Errorf("shared Connext runtime %s is no longer ready", candidate.Artifact.version)
					}
					if err := adoptSharedInstallation(candidate.Paths, CLIConsumerID); err != nil {
						return err
					}
					adopted = rechecked.Install
					return nil
				})
				if lockErr != nil {
					return Install{}, lockErr
				}
				return adopted, nil
			}
		}
	}

	pinned, err := bundledInstaller(Platform())
	if err != nil {
		return Install{}, err
	}

	requiredUpdate := status.UpdateKind == RuntimeUpdateRequired
	if CompareVersion(pinned.version, options.MinVersion) < 0 {
		return Install{}, &RequiredUpdateError{MinVersion: options.MinVersion, FoundVersion: status.FoundIncompatible}
	}
	if requiredUpdate {
		if options.Confirmations == nil {
			return Install{}, &RequiredUpdateError{MinVersion: options.MinVersion, FoundVersion: status.FoundIncompatible}
		}
		fmt.Fprintln(out, RequiredUpdateHeadline(options.MinVersion, status.FoundIncompatible))
	}

	install, _, err := installSharedArtifact(options, pinned, installFlowLaunch, status.FoundIncompatible)
	return install, err
}

type installFlowMode uint8

const (
	installFlowLaunch installFlowMode = iota
	installFlowUpdate
)

// installSharedArtifact downloads (outside the root lock), validates, and
// installs the exact pinned artifact into the shared runtime store.
func installSharedArtifact(options DiscoveryOptions, artifact installerArtifact, mode installFlowMode, priorVersion string) (Install, bool, error) {
	options = normalizeOptions(options)
	parent := options.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, stop := signal.NotifyContext(parent, terminal.InterruptSignals()...)
	defer stop()
	out := options.Output
	if out == nil {
		out = os.Stdout
	}
	if CompareVersion(artifact.version, options.MinVersion) < 0 {
		return Install{}, false, &RequiredUpdateError{MinVersion: options.MinVersion, FoundVersion: priorVersion}
	}
	root, err := managedRoot()
	if err != nil {
		return Install{}, false, err
	}
	rti, err := rtiRoot()
	if err != nil {
		return Install{}, false, err
	}
	paths := artifact.sharedPaths(root)
	if err := safeManagedPath(rti, paths.Directory); err != nil {
		return Install{}, false, err
	}

	// Check for a ready build before prompting or downloading.
	if candidate := inspectSharedCandidate(root, artifact); candidate.State == CandidateReady {
		if candidate.OwnedByCLI {
			return candidate.Install, true, nil
		}
		var adopted Install
		err := withInstallationLock(root, func() error {
			rechecked := inspectSharedCandidate(root, artifact)
			if rechecked.State != CandidateReady {
				return fmt.Errorf("shared Connext runtime %s is no longer ready", artifact.version)
			}
			if err := adoptSharedInstallation(paths, CLIConsumerID); err != nil {
				return err
			}
			adopted = rechecked.Install
			return nil
		})
		if err != nil {
			return Install{}, false, err
		}
		return adopted, true, nil
	}

	// Fail fast before prompting/downloading if the prefix cannot be repaired.
	if err := preflightSharedPrefix(paths, CLIConsumerID); err != nil {
		return Install{}, false, err
	}
	needsUseLock, err := prefixNeedsExclusiveUseLock(paths)
	if err != nil {
		return Install{}, false, err
	}
	if needsUseLock {
		probeLock, lockErr := TryAcquireRuntimeUseExclusive()
		if errors.Is(lockErr, ErrRuntimeInUse) {
			return Install{}, false, common.UserError{Message: lockErr.Error()}
		}
		if lockErr != nil {
			return Install{}, false, lockErr
		}
		_ = probeLock.Release()
	}

	message := installPromptMessage(artifact, paths.Directory)
	if options.Confirmations == nil {
		if mode == installFlowUpdate {
			return Install{}, false, common.UserError{Message: fmt.Sprintf("Installing Connext runtime %s requires confirmation. Run rticloud runtime update in an interactive terminal.", artifact.version)}
		}
		return Install{}, false, fmt.Errorf("%s\n\nRun interactively to confirm the download and license acceptance.", tui.StripANSIEscapes(message))
	}
	answer, err := options.Confirmations.Confirm(Confirmation{
		Message:      message,
		DeclineLabel: CancelManagedDownloadLabel,
		AcceptLabel:  AcceptManagedDownloadLabel,
	})
	if err != nil {
		return Install{}, false, err
	}
	if !answer {
		if mode == installFlowUpdate {
			return Install{}, false, common.UserError{Message: "Connext runtime update cancelled."}
		}
		return Install{}, false, fmt.Errorf("Connext installation cancelled.\n\n%s", alternativeInstallationHint())
	}

	// Download and verify outside the shared root lock.
	installer, err := cachedInstaller(ctx, artifact.url, artifact.sha256, options.HTTPClient, out)
	if err != nil {
		if mode == installFlowUpdate {
			return Install{}, false, fmt.Errorf("Could not prepare the installer for Connext runtime %s: %w", artifact.version, err)
		}
		return Install{}, false, err
	}

	cliDir, err := cliRoot()
	if err != nil {
		return Install{}, false, err
	}
	logs := filepath.Join(cliDir, "logs")
	if err := safeManagedPath(rti, logs); err != nil {
		return Install{}, false, err
	}
	if err := fileoutput.MkdirAll(logs, 0o755); err != nil {
		return Install{}, false, err
	}

	var useLock *RuntimeUseLock
	defer func() {
		if useLock != nil {
			_ = useLock.Release()
		}
	}()
	needsUseLock, err = prefixNeedsExclusiveUseLock(paths)
	if err != nil {
		return Install{}, false, err
	}
	if needsUseLock {
		useLock, err = TryAcquireRuntimeUseExclusive()
		if errors.Is(err, ErrRuntimeInUse) {
			return Install{}, false, common.UserError{Message: err.Error()}
		}
		if err != nil {
			return Install{}, false, err
		}
	}

	var installed Install
	var reused bool
	lockErr := withInstallationLock(root, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Recheck under the root lock: another product or CLI process may have finished installing.
		if candidate := inspectSharedCandidate(root, artifact); candidate.State == CandidateReady {
			if err := adoptSharedInstallation(paths, CLIConsumerID); err != nil {
				return err
			}
			installed = candidate.Install
			reused = true
			return nil
		}

		if useLock == nil {
			recheckNeed, checkErr := prefixNeedsExclusiveUseLock(paths)
			if checkErr != nil {
				return checkErr
			}
			if recheckNeed {
				var useErr error
				useLock, useErr = TryAcquireRuntimeUseExclusive()
				if errors.Is(useErr, ErrRuntimeInUse) {
					return common.UserError{Message: useErr.Error()}
				}
				if useErr != nil {
					return useErr
				}
			}
		}

		if err := prepareSharedInstallation(paths, CLIConsumerID); err != nil {
			return err
		}

		logFile, err := os.CreateTemp(logs, "connext-install-"+time.Now().UTC().Format("20060102T150405Z")+"-*.log")
		if err != nil {
			return err
		}
		defer logFile.Close()
		fmt.Fprintf(logFile, "Connext setup started: %s\nPlatform: %s\nInstaller: %s\nDestination: %s\n", time.Now().UTC().Format(time.RFC3339), artifact.platform, installer, paths.Directory)

		if err := ctx.Err(); err != nil {
			return err
		}

		// Clear only the extracted runtime directory, preserving installation.json.
		if info, err := os.Lstat(paths.Directory); err == nil {
			if !info.IsDir() {
				return fmt.Errorf("Connext runtime path is not a directory: %s", paths.Directory)
			}
			if err := os.RemoveAll(paths.Directory); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}

		fmt.Fprintf(out, "Installing Connext runtime %s into %s\nInstallation log: %s\n", artifact.version, paths.Prefix, logFile.Name())
		if err := runManagedInstallerContext(ctx, installer, paths.Prefix, logFile, out); err != nil {
			if mode == installFlowUpdate {
				return formatUpdateInstallFailure(artifact.version, logFile.Name(), priorVersion, err)
			}
			return fmt.Errorf("Connext installation failed (see %s): %w", logFile.Name(), err)
		}

		validated, err := validateManaged(paths.Directory, artifact.version, options)
		if err != nil {
			if mode == installFlowUpdate {
				return formatUpdateInstallFailure(artifact.version, logFile.Name(), priorVersion, err)
			}
			return fmt.Errorf("Connext installation validation failed (see %s): %w", logFile.Name(), err)
		}

		ownership, err := readInstallationOwnership(paths.Prefix)
		if err != nil {
			return err
		}
		if ownership == nil {
			ownership = &InstallationOwnership{
				SchemaVersion: 1,
				SHA256:        strings.ToLower(artifact.sha256),
				Consumers:     []string{},
			}
		}
		for _, warning := range pruneManagedInstallation(paths.Directory, artifact, options) {
			fmt.Fprintf(logFile, "WARNING: %v\n", warning)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		ownership.State = "ready"
		ownership.AddConsumer(CLIConsumerID)
		ownership.ClearPendingRemoval()
		if ownership.hasSessions {
			ownership.Sessions = liveInstallationSessions(ownership)
		}
		if err := writeInstallationOwnership(paths.Prefix, ownership); err != nil {
			return err
		}
		installed = validated
		return nil
	})
	if lockErr != nil {
		return Install{}, false, lockErr
	}
	return installed, reused, nil
}

func formatUpdateInstallFailure(version, logPath, priorVersion string, cause error) error {
	if priorVersion != "" {
		return fmt.Errorf("Could not install Connext runtime %s. See %s.\nConnext runtime %s remains selected.\n%w", version, logPath, priorVersion, cause)
	}
	return fmt.Errorf("Could not install Connext runtime %s. See %s.\n%w", version, logPath, cause)
}

func preflightSharedPrefix(paths sharedInstallationPaths, consumer string) error {
	ownership, err := readInstallationOwnership(paths.Prefix)
	if err != nil {
		return err
	}
	if ownership != nil {
		if ownership.SHA256 != strings.ToLower(paths.SHA256) {
			return ErrShortHashCollision
		}
		if len(liveInstallationSessions(ownership)) > 0 {
			return fmt.Errorf("the existing installation is still used by an active session")
		}
		for _, entry := range ownership.Consumers {
			if entry != consumer {
				return fmt.Errorf("the existing installation is still owned by another product")
			}
		}
		return nil
	}
	if entries, err := os.ReadDir(paths.Prefix); err == nil && len(entries) > 0 {
		return fmt.Errorf("the existing installation has no ownership metadata and cannot be replaced automatically")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

type UpdateRuntimeOptions struct {
	Context       context.Context
	Output        io.Writer
	HTTPClient    *http.Client
	Confirmations Confirmer
}

// UpdateSharedRuntime installs or adopts the exact pinned ER 797 runtime,
// registers CLI ownership, and then releases older CLI-owned shared runtimes
// when Gateway and Spy are not running.
func UpdateSharedRuntime(options UpdateRuntimeOptions) error {
	out := options.Output
	if out == nil {
		out = os.Stdout
	}
	root, err := managedRoot()
	if err != nil {
		return err
	}
	artifacts, err := trustedArtifacts(Platform())
	if err != nil {
		return err
	}
	pinned := artifacts[0]
	priorStatus, err := InspectSharedRuntime(MinManagedConnextVersion)
	if err != nil {
		return err
	}
	priorVersion := ""
	if priorStatus.Selected != nil && priorStatus.Selected.Version != pinned.version {
		priorVersion = priorStatus.Selected.Version
	}

	targetCandidate := inspectSharedCandidate(root, pinned)
	alreadyCurrent := targetCandidate.State == CandidateReady && targetCandidate.OwnedByCLI
	if !alreadyCurrent {
		installed, reused, err := installSharedArtifact(DiscoveryOptions{
			Context:       options.Context,
			Output:        out,
			HTTPClient:    options.HTTPClient,
			MinVersion:    MinManagedConnextVersion,
			Confirmations: options.Confirmations,
		}, pinned, installFlowUpdate, priorVersion)
		if err != nil {
			return err
		}
		if reused {
			fmt.Fprintf(out, "Reusing Connext runtime %s at %s.\n", installed.Version, installed.Path)
		}
	}

	// Preserve message order without announcing success before the locked recheck.
	var cleanup strings.Builder
	if targets := findCleanupTargets(root, artifacts[1:]); len(targets) > 0 {
		if err := releasePreviousRuntimes(root, pinned, targets, &cleanup, !alreadyCurrent); err != nil {
			return err
		}
	}
	if alreadyCurrent {
		fmt.Fprintf(out, "%sConnext runtime %s is up to date.\n", cleanup.String(), pinned.version)
	} else {
		fmt.Fprintf(out, "Connext runtime %s selected for the next launch.\n%s", pinned.version, cleanup.String())
	}
	return nil
}

func findCleanupTargets(root string, artifacts []installerArtifact) []sharedInstallationPaths {
	var targets []sharedInstallationPaths
	for _, artifact := range artifacts {
		paths := artifact.sharedPaths(root)
		ownership, err := readInstallationOwnership(paths.Prefix)
		if err != nil || ownership == nil {
			continue
		}
		if ownership.SHA256 != strings.ToLower(artifact.sha256) {
			continue
		}
		if ownership.HasConsumer(CLIConsumerID) || ownership.IsPendingRemoval() {
			targets = append(targets, paths)
		}
	}
	return targets
}

func prefixNeedsExclusiveUseLock(paths sharedInstallationPaths) (bool, error) {
	if _, err := os.Lstat(paths.Directory); err == nil {
		return true, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	ownership, err := readInstallationOwnership(paths.Prefix)
	if err != nil {
		return true, nil
	}
	if ownership != nil && (ownership.State == "ready" || ownership.HasConsumer(CLIConsumerID)) {
		return true, nil
	}
	return false, nil
}

func releasePreviousRuntimes(root string, pinned installerArtifact, targets []sharedInstallationPaths, out io.Writer, duringSelection bool) error {
	useLock, err := TryAcquireRuntimeUseExclusive()
	if errors.Is(err, ErrRuntimeInUse) {
		fmt.Fprintln(out, err)
		for _, target := range targets {
			fmt.Fprintf(out, "Kept Connext runtime %s. To remove it, run rticloud runtime uninstall %s.\n", target.Version, target.Version)
		}
		return nil
	}
	if err != nil {
		fmt.Fprintln(out, "Could not release the previous runtime. Run rticloud runtime update again to retry cleanup.")
		return nil
	}
	defer useLock.Release()

	var releaseFailed bool
	lockErr := withInstallationLock(root, func() error {
		// Uninstall may have released the replacement since selection.
		replacement := inspectSharedCandidate(root, pinned)
		if replacement.State != CandidateReady || !replacement.OwnedByCLI {
			message := fmt.Sprintf("Connext runtime %s is no longer available.", pinned.version)
			for _, target := range targets {
				message += fmt.Sprintf("\nKept Connext runtime %s.", target.Version)
			}
			return common.UserError{Message: message}
		}
		for _, target := range targets {
			res, relErr := releaseSharedInstallation(target, CLIConsumerID)
			if relErr != nil || res.Status == ReleaseRemovalFailed {
				releaseFailed = true
				continue
			}
			if !duringSelection {
				switch res.Status {
				case ReleaseRemoved:
					fmt.Fprintf(out, "Removed Connext runtime %s.\n", target.Version)
				case ReleaseKeptOtherOwners:
					fmt.Fprintf(out, "Released rticloud ownership of Connext runtime %s.\nKept the runtime because another owner is still registered.\n", target.Version)
				case ReleaseDeferredSessions:
					fmt.Fprintf(out, "Deferred removal of Connext runtime %s until no sessions are using it.\n", target.Version)
				}
			}
		}
		return nil
	})
	if lockErr != nil {
		var updateErr common.UserError
		if errors.As(lockErr, &updateErr) {
			return updateErr
		}
		var installLockErr *InstallationLockError
		if errors.As(lockErr, &installLockErr) {
			fmt.Fprintf(out, "Could not release the previous runtime: %s\n", installLockErr.Error())
		} else {
			fmt.Fprintln(out, "Could not release the previous runtime. Run rticloud runtime update again to retry cleanup.")
		}
		return nil
	}
	if releaseFailed {
		fmt.Fprintln(out, "Could not release the previous runtime. Run rticloud runtime update again to retry cleanup.")
	}
	return nil
}

// UninstallSharedRuntime releases the CLI's ownership of a trusted shared
// runtime version and removes files only when no other owners or live sessions remain.
func UninstallSharedRuntime(version string, out io.Writer) error {
	if out == nil {
		out = os.Stdout
	}
	version = strings.TrimSpace(version)
	goos, goarch := Platform()
	artifact, err := trustedArtifactForVersion(goos, goarch, version)
	if err != nil {
		return err
	}
	root, err := managedRoot()
	if err != nil {
		return err
	}
	paths := artifact.sharedPaths(root)

	useLock, err := TryAcquireRuntimeUseExclusive()
	if errors.Is(err, ErrRuntimeInUse) {
		return common.UserError{Message: err.Error()}
	}
	if err != nil {
		return err
	}
	defer useLock.Release()

	var result ReleaseResult
	lockErr := withInstallationLock(root, func() error {
		var relErr error
		result, relErr = releaseSharedInstallation(paths, CLIConsumerID)
		return relErr
	})
	if lockErr != nil {
		return lockErr
	}

	switch result.Status {
	case ReleaseNotOwned:
		return common.UserError{Message: fmt.Sprintf("No rticloud-owned shared Connext runtime matches %s.", version)}
	case ReleaseRemoved:
		fmt.Fprintf(out, "Removed Connext runtime %s.\n", version)
		return nil
	case ReleaseKeptOtherOwners:
		fmt.Fprintf(out, "Released rticloud ownership of Connext runtime %s.\nKept the runtime because another owner is still registered.\n", version)
		return nil
	case ReleaseDeferredSessions:
		if result.ReleasedOwner {
			fmt.Fprintf(out, "Released rticloud ownership of Connext runtime %s.\n", version)
		}
		fmt.Fprintf(out, "Deferred removal of Connext runtime %s until no sessions are using it.\n", version)
		return nil
	case ReleaseRemovalFailed:
		return common.UserError{Message: fmt.Sprintf("Could not remove Connext runtime %s. Close any programs using it, then retry.\n%v", version, result.Err)}
	default:
		return nil
	}
}

const (
	CancelManagedDownloadLabel = "Cancel"
	AcceptManagedDownloadLabel = "Accept license and install"
)

func alternativeInstallationHint() string {
	platform, arch := Platform()
	bundle := "<architecture>"
	switch platform {
	case "darwin":
		bundle = "arm64Darwin23clang16.0"
	case "linux":
		if arch == "arm64" {
			bundle = "armv8Linux4gcc8.5.0"
		} else {
			bundle = "x64Linux4gcc8.5.0"
		}
	case "windows":
		bundle = "x64Win64VS2017"
	}
	if platform == "windows" {
		return "To use another installation, set NDDSHOME or run its environment script in cmd.exe, then run rticloud in the same window:\n  call \"<installation-dir>\\resource\\scripts\\rtisetenv_" + bundle + ".bat\"\nIn PowerShell, set $env:NDDSHOME to the installation directory."
	}
	shell := filepath.Base(os.Getenv("SHELL"))
	extension := "bash"
	if shell == "zsh" || shell == "tcsh" {
		extension = shell
	}
	return "To use another installation, set NDDSHOME or source its environment script:\n  source \"<installation-dir>/resource/scripts/rtisetenv_" + bundle + "." + extension + "\""
}
