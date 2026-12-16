// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	CLIConsumerID             = "rticloud"
	InstallationOwnershipFile = "installation.json"
	InstallationLockDirName   = ".installation-lock"
	runtimeUseLockFileName    = ".runtime-use.lock"
	runtimeUseHint            = "Wait for maintenance to finish or stop any running Gateway or Spy commands"
	maxSafeJSONInteger        = int64(9007199254740991)
)

var (
	ErrRuntimeInUse               = errors.New("The Connext runtime is busy")
	ErrUncertainInstallerShutdown = errors.New("installer process shutdown could not be verified")
	ErrShortHashCollision         = errors.New("shared installation checksum does not match its ownership metadata")
	sha256LowerRE                 = regexp.MustCompile(`^[a-f0-9]{64}$`)
	shortHashRE                   = regexp.MustCompile(`^[a-f0-9]{12}$`)
	platformArchRE                = regexp.MustCompile(`^[a-z0-9]+_[a-z0-9_-]+$`)
	exactFourPartVersionRE        = regexp.MustCompile(`^\d+\.\d+\.\d+\.\d+$`)
	strictPositiveIntRE           = regexp.MustCompile(`^[1-9][0-9]*$`)

	localHostnameFunc = os.Hostname
	probeLocalProcess = probeLocalProcessOS
)

type processLiveness uint8

const (
	processAlive processLiveness = iota
	processGone
	processUncertain
)

type sharedInstallationPaths struct {
	InstallationsRoot string
	VersionDirectory  string
	HashDirectory     string
	Prefix            string
	Directory         string
	SHA256            string
	Version           string
	Platform          string
}

type InstallationLockError struct {
	Path string
}

func (e *InstallationLockError) Error() string {
	return fmt.Sprintf(
		"Connext runtime maintenance is locked at %s. Retry after the other operation finishes.\nBefore recovering the lock, verify that all installer and maintenance processes have stopped.",
		e.Path,
	)
}

type RuntimeUseLockError struct {
	Path string
}

func (e *RuntimeUseLockError) Error() string {
	return fmt.Sprintf("%s. %s, then retry.\nLock file: %s", ErrRuntimeInUse, runtimeUseHint, e.Path)
}

func (e *RuntimeUseLockError) Unwrap() error {
	return ErrRuntimeInUse
}

type InstallationSession struct {
	Consumer string
	PID      int64
	Hostname string
	extra    map[string]json.RawMessage
}

type InstallationOwnership struct {
	SchemaVersion  int
	State          string
	SHA256         string
	Consumers      []string
	PendingRemoval *bool
	Sessions       []InstallationSession
	hasSessions    bool
	extra          map[string]json.RawMessage
}

func (o *InstallationOwnership) IsPendingRemoval() bool {
	return o != nil && o.PendingRemoval != nil && *o.PendingRemoval
}

func (o *InstallationOwnership) HasConsumer(consumer string) bool {
	if o == nil {
		return false
	}
	return slices.Contains(o.Consumers, consumer)
}

func (o *InstallationOwnership) AddConsumer(consumer string) {
	if !o.HasConsumer(consumer) {
		o.Consumers = append(o.Consumers, consumer)
	}
}

func (o *InstallationOwnership) RemoveConsumer(consumer string) bool {
	before := len(o.Consumers)
	filtered := make([]string, 0, len(o.Consumers))
	for _, entry := range o.Consumers {
		if entry != consumer {
			filtered = append(filtered, entry)
		}
	}
	o.Consumers = filtered
	return len(filtered) != before
}

func (o *InstallationOwnership) ClearPendingRemoval() {
	o.PendingRemoval = nil
}

func (o *InstallationOwnership) SetPendingRemoval(value bool) {
	v := value
	o.PendingRemoval = &v
}

func decodeJSONObject(data []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("expected JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, fmt.Errorf("expected JSON object")
	}
	return fields, nil
}

func decodeStrictPositiveInt(raw json.RawMessage) (int64, error) {
	trimmed := strings.TrimSpace(string(raw))
	if !strictPositiveIntRE.MatchString(trimmed) {
		return 0, fmt.Errorf("expected positive integer")
	}
	value, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return 0, err
	}
	return value, nil
}

func decodeStrictString(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("expected string")
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", err
	}
	return value, nil
}

func decodeStrictBool(raw json.RawMessage) (bool, error) {
	trimmed := string(bytes.TrimSpace(raw))
	switch trimmed {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("expected boolean")
	}
}

func parseInstallationOwnership(data []byte) (*InstallationOwnership, error) {
	fields, err := decodeJSONObject(data)
	if err != nil {
		return nil, fmt.Errorf("The installation ownership metadata is invalid.")
	}
	svRaw, ok := fields["schemaVersion"]
	if !ok {
		return nil, fmt.Errorf("The installation ownership metadata is invalid.")
	}
	sv, err := decodeStrictPositiveInt(svRaw)
	if err != nil || sv != 1 {
		return nil, fmt.Errorf("The installation ownership metadata is invalid.")
	}
	stateRaw, ok := fields["state"]
	if !ok {
		return nil, fmt.Errorf("The installation ownership metadata is invalid.")
	}
	state, err := decodeStrictString(stateRaw)
	if err != nil || (state != "installing" && state != "ready") {
		return nil, fmt.Errorf("The installation ownership metadata is invalid.")
	}
	shaRaw, ok := fields["sha256"]
	if !ok {
		return nil, fmt.Errorf("The installation ownership metadata is invalid.")
	}
	digest, err := decodeStrictString(shaRaw)
	if err != nil || !sha256LowerRE.MatchString(digest) {
		return nil, fmt.Errorf("The installation ownership metadata is invalid.")
	}
	consumersRaw, ok := fields["consumers"]
	if !ok {
		return nil, fmt.Errorf("The installation ownership metadata is invalid.")
	}
	trimmedConsumers := bytes.TrimSpace(consumersRaw)
	if len(trimmedConsumers) == 0 || trimmedConsumers[0] != '[' {
		return nil, fmt.Errorf("The installation ownership metadata is invalid.")
	}
	var consumerElements []json.RawMessage
	if err := json.Unmarshal(trimmedConsumers, &consumerElements); err != nil {
		return nil, fmt.Errorf("The installation ownership metadata is invalid.")
	}
	consumers := make([]string, 0, len(consumerElements))
	seenConsumers := make(map[string]struct{}, len(consumerElements))
	for _, elem := range consumerElements {
		c, err := decodeStrictString(elem)
		if err != nil || c == "" {
			return nil, fmt.Errorf("The installation ownership metadata is invalid.")
		}
		if _, dup := seenConsumers[c]; dup {
			return nil, fmt.Errorf("The installation ownership metadata is invalid.")
		}
		seenConsumers[c] = struct{}{}
		consumers = append(consumers, c)
	}

	result := &InstallationOwnership{
		SchemaVersion: 1,
		State:         state,
		SHA256:        digest,
		Consumers:     consumers,
		extra:         map[string]json.RawMessage{},
	}

	if pendingRaw, exists := fields["pendingRemoval"]; exists {
		pending, err := decodeStrictBool(pendingRaw)
		if err != nil {
			return nil, fmt.Errorf("The installation removal metadata is invalid.")
		}
		result.PendingRemoval = &pending
	}

	if sessionsRaw, exists := fields["sessions"]; exists {
		trimmedSessions := bytes.TrimSpace(sessionsRaw)
		if len(trimmedSessions) == 0 || trimmedSessions[0] != '[' {
			return nil, fmt.Errorf("The installation session metadata is invalid.")
		}
		var sessionElements []json.RawMessage
		if err := json.Unmarshal(trimmedSessions, &sessionElements); err != nil {
			return nil, fmt.Errorf("The installation session metadata is invalid.")
		}
		sessions := make([]InstallationSession, 0, len(sessionElements))
		for _, elem := range sessionElements {
			sFields, err := decodeJSONObject(elem)
			if err != nil {
				return nil, fmt.Errorf("The installation session metadata is invalid.")
			}
			cRaw, okC := sFields["consumer"]
			pRaw, okP := sFields["pid"]
			hRaw, okH := sFields["hostname"]
			if !okC || !okP || !okH {
				return nil, fmt.Errorf("The installation session metadata is invalid.")
			}
			consumer, err := decodeStrictString(cRaw)
			if err != nil {
				return nil, fmt.Errorf("The installation session metadata is invalid.")
			}
			pid, err := decodeStrictPositiveInt(pRaw)
			if err != nil || pid < 1 || pid > maxSafeJSONInteger {
				return nil, fmt.Errorf("The installation session metadata is invalid.")
			}
			hostname, err := decodeStrictString(hRaw)
			if err != nil {
				return nil, fmt.Errorf("The installation session metadata is invalid.")
			}
			sExtra := map[string]json.RawMessage{}
			for k, v := range sFields {
				if k != "consumer" && k != "pid" && k != "hostname" {
					sExtra[k] = append(json.RawMessage(nil), v...)
				}
			}
			sessions = append(sessions, InstallationSession{
				Consumer: consumer,
				PID:      pid,
				Hostname: hostname,
				extra:    sExtra,
			})
		}
		result.Sessions = sessions
		result.hasSessions = true
	}

	for k, v := range fields {
		switch k {
		case "schemaVersion", "state", "sha256", "consumers", "pendingRemoval", "sessions":
			continue
		default:
			result.extra[k] = append(json.RawMessage(nil), v...)
		}
	}
	return result, nil
}

func marshalInstallationOwnership(o *InstallationOwnership) ([]byte, error) {
	out := make(map[string]any, len(o.extra)+6)
	for k, v := range o.extra {
		out[k] = v
	}
	consumers := o.Consumers
	if consumers == nil {
		consumers = []string{}
	}
	out["schemaVersion"] = o.SchemaVersion
	out["state"] = o.State
	out["sha256"] = strings.ToLower(o.SHA256)
	out["consumers"] = consumers
	if o.PendingRemoval != nil {
		out["pendingRemoval"] = *o.PendingRemoval
	}
	if o.hasSessions || len(o.Sessions) > 0 {
		sessions := make([]map[string]any, 0, len(o.Sessions))
		for _, s := range o.Sessions {
			sm := make(map[string]any, len(s.extra)+3)
			for k, v := range s.extra {
				sm[k] = v
			}
			sm["consumer"] = s.Consumer
			sm["pid"] = s.PID
			sm["hostname"] = s.Hostname
			sessions = append(sessions, sm)
		}
		out["sessions"] = sessions
	}
	encoded, err := json.MarshalIndent(out, "", "    ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

// readInstallationOwnership reads installation.json inside prefix. Returns
// (nil, nil) if installation.json does not exist.
func readInstallationOwnership(prefix string) (*InstallationOwnership, error) {
	filename := filepath.Join(prefix, InstallationOwnershipFile)
	info, err := os.Lstat(filename)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("The installation ownership metadata is not a regular file.")
	}
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	return parseInstallationOwnership(data)
}

func writeInstallationOwnership(prefix string, ownership *InstallationOwnership) error {
	filename := filepath.Join(prefix, InstallationOwnershipFile)
	if info, err := os.Lstat(filename); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("The installation ownership metadata is not a regular file.")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	encoded, err := marshalInstallationOwnership(ownership)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(prefix, InstallationOwnershipFile+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return atomicReplaceFile(tmpName, filename)
}

func liveInstallationSessions(ownership *InstallationOwnership) []InstallationSession {
	if ownership == nil || len(ownership.Sessions) == 0 {
		return nil
	}
	localHost, hostErr := localHostnameFunc()
	live := make([]InstallationSession, 0, len(ownership.Sessions))
	for _, session := range ownership.Sessions {
		if hostErr != nil || localHost == "" || session.Hostname == "" || session.Hostname != localHost {
			live = append(live, session)
			continue
		}
		if probeLocalProcess(session.PID) == processGone {
			continue
		}
		live = append(live, session)
	}
	return live
}

// probeWindowsProcess implements the Windows session PID probe using injected
// Win32 primitives so all branches can be unit-tested on every OS.
func probeWindowsProcess(
	pid int64,
	openProcess func(uint32) (uintptr, error),
	waitZero func(uintptr) (uint32, error),
	closeHandle func(uintptr),
	isInvalidParam func(error) bool,
	isAccessDenied func(error) bool,
	waitObject0 uint32,
	waitTimeout uint32,
) processLiveness {
	if pid <= 0 || pid > math.MaxUint32 {
		return processUncertain
	}
	handle, err := openProcess(uint32(pid))
	if err != nil {
		if isInvalidParam(err) {
			return processGone
		}
		if isAccessDenied(err) {
			return processUncertain
		}
		return processUncertain
	}
	defer closeHandle(handle)
	event, err := waitZero(handle)
	if err != nil {
		return processUncertain
	}
	switch event {
	case waitObject0:
		return processGone
	case waitTimeout:
		return processAlive
	default:
		return processUncertain
	}
}

func assertSharedRootSafe(root string) error {
	rti, err := rtiRoot()
	if err != nil {
		return err
	}
	return safeManagedPath(rti, root)
}

// withInstallationLock acquires Studio's root-wide .installation-lock directory
// lock. It fails fast when the lock already exists and retains the lock when
// operation fails with ErrUncertainInstallerShutdown.
func withInstallationLock(root string, operation func() error) error {
	if err := assertSharedRootSafe(root); err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(root); err != nil {
		return err
	} else if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("The shared installation root must not be a symbolic link.")
	}
	lockDir := filepath.Join(root, InstallationLockDirName)
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		if os.IsExist(err) {
			return &InstallationLockError{Path: lockDir}
		}
		return err
	}
	ownerFile := filepath.Join(lockDir, "owner.json")
	hostname, _ := localHostnameFunc()
	ownerPayload, err := json.Marshal(struct {
		PID       int    `json:"pid"`
		Hostname  string `json:"hostname"`
		StartedAt string `json:"startedAt"`
	}{
		PID:       os.Getpid(),
		Hostname:  hostname,
		StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		_ = os.Remove(lockDir)
		return err
	}
	f, err := os.OpenFile(ownerFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = os.Remove(lockDir)
		return err
	}
	_, writeErr := f.Write(ownerPayload)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(ownerFile)
		_ = os.Remove(lockDir)
		if writeErr != nil {
			return writeErr
		}
		return closeErr
	}

	opErr := operation()
	if !errors.Is(opErr, ErrUncertainInstallerShutdown) {
		_ = os.Remove(ownerFile)
		_ = os.Remove(lockDir)
	}
	return opErr
}

// RuntimeUseLock holds a shared or exclusive OS file lock under ~/.rti/rticloud.
// Acquire this lock BEFORE acquiring the shared root .installation-lock whenever
// both locks are needed.
type RuntimeUseLock struct {
	file *os.File
}

func (l *RuntimeUseLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	_ = unlockFile(f)
	return f.Close()
}

func runtimeUseLockPath() (string, error) {
	rti, err := rtiRoot()
	if err != nil {
		return "", err
	}
	dir, err := cliRoot()
	if err != nil {
		return "", err
	}
	lockPath := filepath.Join(dir, runtimeUseLockFileName)
	if err := safeManagedPath(rti, lockPath); err != nil {
		return "", err
	}
	return lockPath, nil
}

func openRuntimeUseLockFile() (*os.File, string, error) {
	lockPath, err := runtimeUseLockPath()
	if err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, "", err
	}
	if info, err := os.Lstat(lockPath); err == nil && !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("runtime use lock path is not a regular file: %s", lockPath)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, "", err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, "", err
	}
	return f, lockPath, nil
}

func AcquireRuntimeUseShared() (*RuntimeUseLock, error) {
	f, _, err := openRuntimeUseLockFile()
	if err != nil {
		return nil, err
	}
	if err := lockFileShared(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &RuntimeUseLock{file: f}, nil
}

func TryAcquireRuntimeUseExclusive() (*RuntimeUseLock, error) {
	f, lockPath, err := openRuntimeUseLockFile()
	if err != nil {
		return nil, err
	}
	if err := tryLockFileExclusive(f); err != nil {
		_ = f.Close()
		if errors.Is(err, ErrRuntimeInUse) {
			return nil, &RuntimeUseLockError{Path: lockPath}
		}
		return nil, err
	}
	return &RuntimeUseLock{file: f}, nil
}

// adoptSharedInstallation registers consumer on an already-validated ready build
// under the shared root lock, clearing pendingRemoval and preserving unknown fields.
func adoptSharedInstallation(paths sharedInstallationPaths, consumer string) error {
	if err := safeManagedPath(paths.InstallationsRoot, paths.Directory); err != nil {
		return err
	}
	ownership, err := readInstallationOwnership(paths.Prefix)
	if err != nil {
		return err
	}
	if ownership == nil || ownership.SHA256 != strings.ToLower(paths.SHA256) {
		return ErrShortHashCollision
	}
	if ownership.State != "ready" {
		return fmt.Errorf("shared installation is not ready: %s", paths.Prefix)
	}
	ownership.AddConsumer(consumer)
	ownership.ClearPendingRemoval()
	if ownership.hasSessions {
		ownership.Sessions = liveInstallationSessions(ownership)
	}
	return writeInstallationOwnership(paths.Prefix, ownership)
}

// prepareSharedInstallation prepares an empty destination or retries an
// incomplete build matching sha256 with no unrelated owners or live sessions.
// Call under the shared root lock.
func prepareSharedInstallation(paths sharedInstallationPaths, consumer string) error {
	if err := safeManagedPath(paths.InstallationsRoot, paths.Directory); err != nil {
		return err
	}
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
		ownership.State = "installing"
		ownership.Consumers = []string{}
		ownership.ClearPendingRemoval()
		if ownership.hasSessions {
			ownership.Sessions = []InstallationSession{}
		}
		return writeInstallationOwnership(paths.Prefix, ownership)
	}
	entries, err := os.ReadDir(paths.Prefix)
	if err == nil && len(entries) > 0 {
		return fmt.Errorf("the existing installation has no ownership metadata and cannot be replaced automatically")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(paths.Prefix, 0o755); err != nil {
		return err
	}
	return writeInstallationOwnership(paths.Prefix, &InstallationOwnership{
		SchemaVersion: 1,
		State:         "installing",
		SHA256:        strings.ToLower(paths.SHA256),
		Consumers:     []string{},
	})
}

type ReleaseStatus uint8

const (
	ReleaseNotOwned ReleaseStatus = iota
	ReleaseKeptOtherOwners
	ReleaseDeferredSessions
	ReleaseRemoved
	ReleaseRemovalFailed
)

type ReleaseResult struct {
	Status        ReleaseStatus
	Version       string
	Path          string
	ReleasedOwner bool
	Err           error
}

// releaseSharedInstallation releases consumer ownership for paths under the
// shared root lock, following Studio protocol v1 release and deferred deletion.
func releaseSharedInstallation(paths sharedInstallationPaths, consumer string) (ReleaseResult, error) {
	result := ReleaseResult{Version: paths.Version, Path: paths.Directory}
	if err := safeManagedPath(paths.InstallationsRoot, paths.Directory); err != nil {
		return result, err
	}
	ownership, err := readInstallationOwnership(paths.Prefix)
	if err != nil {
		return result, err
	}
	if ownership == nil {
		result.Status = ReleaseNotOwned
		return result, nil
	}
	if ownership.SHA256 != strings.ToLower(paths.SHA256) {
		return result, ErrShortHashCollision
	}
	wasOwner := ownership.HasConsumer(consumer)
	if !wasOwner && !ownership.IsPendingRemoval() {
		result.Status = ReleaseNotOwned
		return result, nil
	}
	ownership.RemoveConsumer(consumer)
	result.ReleasedOwner = wasOwner
	if len(ownership.Consumers) == 0 {
		ownership.SetPendingRemoval(true)
	} else {
		ownership.ClearPendingRemoval()
	}
	live := liveInstallationSessions(ownership)
	if ownership.hasSessions {
		ownership.Sessions = live
	}
	if err := writeInstallationOwnership(paths.Prefix, ownership); err != nil {
		return result, err
	}
	if len(ownership.Consumers) > 0 {
		result.Status = ReleaseKeptOtherOwners
		return result, nil
	}
	if len(live) > 0 {
		result.Status = ReleaseDeferredSessions
		return result, nil
	}
	if err := os.RemoveAll(paths.Directory); err != nil {
		result.Status = ReleaseRemovalFailed
		result.Err = err
		return result, nil
	}
	if err := os.Remove(filepath.Join(paths.Prefix, InstallationOwnershipFile)); err != nil && !os.IsNotExist(err) {
		result.Status = ReleaseRemovalFailed
		result.Err = err
		return result, nil
	}
	if removeDirIfEmpty(paths.Prefix) && removeDirIfEmpty(paths.HashDirectory) {
		removeDirIfEmpty(paths.VersionDirectory)
	}
	result.Status = ReleaseRemoved
	return result, nil
}

func removeDirIfEmpty(directory string) bool {
	err := os.Remove(directory)
	if err == nil || os.IsNotExist(err) {
		return true
	}
	return false
}
