//go:build windows

// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const windowsJobPollTimeoutMs = 250

type jobObjectAssociateCompletionPort struct {
	CompletionKey  uintptr
	CompletionPort windows.Handle
}

type jobObjectBasicAccountingInformation struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

type supervisedInstaller struct {
	mu          sync.Mutex
	job         windows.Handle
	iocp        windows.Handle
	process     windows.Handle
	waitStarted bool
	waitDone    bool
	closed      bool
}

func startSupervisedInstaller(command string, args []string, wantStdin bool) (*supervisedInstaller, io.ReadCloser, io.ReadCloser, io.WriteCloser, error) {
	resolved, err := exec.LookPath(command)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	appName, err := windows.UTF16PtrFromString(resolved)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	cmdLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{command}, args...)))
	if err != nil {
		return nil, nil, nil, nil, err
	}

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("create installer job object: %w", err)
	}
	cleanupJob := true
	defer func() {
		if cleanupJob {
			_ = windows.CloseHandle(job)
		}
	}()

	var limitInfo windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limitInfo.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limitInfo)),
		uint32(unsafe.Sizeof(limitInfo)),
	); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("configure installer job limits: %w", err)
	}

	iocp, err := windows.CreateIoCompletionPort(windows.InvalidHandle, 0, 0, 1)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("create installer job completion port: %w", err)
	}
	cleanupIOCP := true
	defer func() {
		if cleanupIOCP {
			_ = windows.CloseHandle(iocp)
		}
	}()

	assoc := jobObjectAssociateCompletionPort{
		CompletionKey:  uintptr(job),
		CompletionPort: iocp,
	}
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectAssociateCompletionPortInformation,
		uintptr(unsafe.Pointer(&assoc)),
		uint32(unsafe.Sizeof(assoc)),
	); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("associate installer job completion port: %w", err)
	}

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	cleanupStdoutR := true
	defer func() {
		if cleanupStdoutR {
			_ = stdoutR.Close()
		}
	}()
	defer stdoutW.Close()

	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	cleanupStderrR := true
	defer func() {
		if cleanupStderrR {
			_ = stderrR.Close()
		}
	}()
	defer stderrW.Close()

	var stdinR, stdinW *os.File
	if wantStdin {
		stdinR, stdinW, err = os.Pipe()
		if err != nil {
			return nil, nil, nil, nil, err
		}
	} else {
		stdinR, err = os.OpenFile(os.DevNull, os.O_RDONLY, 0)
		if err != nil {
			return nil, nil, nil, nil, err
		}
	}
	defer stdinR.Close()
	cleanupStdinW := stdinW != nil
	defer func() {
		if cleanupStdinW && stdinW != nil {
			_ = stdinW.Close()
		}
	}()

	stdinHandle := windows.Handle(stdinR.Fd())
	stdoutHandle := windows.Handle(stdoutW.Fd())
	stderrHandle := windows.Handle(stderrW.Fd())
	handleList := []windows.Handle{stdinHandle, stdoutHandle, stderrHandle}

	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("create installer process attribute list: %w", err)
	}
	defer attrList.Delete()

	if err := attrList.Update(
		windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST,
		unsafe.Pointer(&handleList[0]),
		uintptr(len(handleList))*unsafe.Sizeof(handleList[0]),
	); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("set installer handle inheritance list: %w", err)
	}

	var siEx windows.StartupInfoEx
	siEx.StartupInfo.Cb = uint32(unsafe.Sizeof(siEx))
	siEx.StartupInfo.Flags = windows.STARTF_USESTDHANDLES
	siEx.StartupInfo.StdInput = stdinHandle
	siEx.StartupInfo.StdOutput = stdoutHandle
	siEx.StartupInfo.StdErr = stderrHandle
	siEx.ProcThreadAttributeList = attrList.List()

	var pi windows.ProcessInformation
	syscall.ForkLock.Lock()
	for _, h := range handleList {
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			syscall.ForkLock.Unlock()
			return nil, nil, nil, nil, fmt.Errorf("mark installer stdio handle inheritable: %w", err)
		}
	}
	createErr := windows.CreateProcess(
		appName,
		cmdLine,
		nil,
		nil,
		true,
		windows.CREATE_SUSPENDED|windows.EXTENDED_STARTUPINFO_PRESENT,
		nil,
		nil,
		&siEx.StartupInfo,
		&pi,
	)
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()
	syscall.ForkLock.Unlock()
	runtime.KeepAlive(handleList)
	if createErr != nil {
		return nil, nil, nil, nil, createErr
	}
	defer windows.CloseHandle(pi.Thread)

	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Process)
		return nil, nil, nil, nil, fmt.Errorf("assign installer to job object: %w", err)
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(pi.Process)
		return nil, nil, nil, nil, fmt.Errorf("resume installer process: %w", err)
	}

	cleanupJob = false
	cleanupIOCP = false
	cleanupStdoutR = false
	cleanupStderrR = false
	cleanupStdinW = false

	var stdinCloser io.WriteCloser
	if stdinW != nil {
		stdinCloser = stdinW
	}
	return &supervisedInstaller{
		job:     job,
		iocp:    iocp,
		process: pi.Process,
	}, stdoutR, stderrR, stdinCloser, nil
}

func (p *supervisedInstaller) Wait(pipeWG *sync.WaitGroup, stdin io.WriteCloser) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrUncertainInstallerShutdown
	}
	p.waitStarted = true
	job := p.job
	iocp := p.iocp
	process := p.process
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		p.waitDone = true
		p.releaseHandlesLocked()
		p.mu.Unlock()
	}()

	drainErr := waitWindowsJobDrained(windowsJobDrainOps{
		expectedKey: uintptr(job),
		getCompletion: func() (uint32, uintptr, bool, error) {
			var msgID uint32
			var key uintptr
			var overlapped *windows.Overlapped
			err := windows.GetQueuedCompletionStatus(iocp, &msgID, &key, &overlapped, windowsJobPollTimeoutMs)
			if errors.Is(err, windows.WAIT_TIMEOUT) || errors.Is(err, windows.ERROR_TIMEOUT) {
				return 0, 0, true, nil
			}
			return msgID, key, false, err
		},
		queryActiveProcs: func() (uint32, error) {
			return queryJobActiveProcesses(job)
		},
	})
	if drainErr != nil {
		return drainErr
	}

	if _, err := windows.WaitForSingleObject(process, windows.INFINITE); err != nil {
		return err
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(process, &exitCode); err != nil {
		return err
	}

	pipeWG.Wait()
	if stdin != nil {
		_ = stdin.Close()
	}
	if exitCode != 0 {
		return fmt.Errorf("installer exited with code %d", exitCode)
	}
	return nil
}

func queryJobActiveProcesses(job windows.Handle) (uint32, error) {
	var info jobObjectBasicAccountingInformation
	var retLen uint32
	err := windows.QueryInformationJobObject(
		job,
		windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
		&retLen,
	)
	if err != nil {
		return 0, err
	}
	return info.ActiveProcesses, nil
}

func (p *supervisedInstaller) Kill() {
	if p == nil {
		return
	}
	p.mu.Lock()
	job := p.job
	p.mu.Unlock()
	if job != 0 {
		_ = windows.TerminateJobObject(job, 1)
	}
}

func (p *supervisedInstaller) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	if p.waitStarted && !p.waitDone && p.iocp != 0 {
		_ = windows.PostQueuedCompletionStatus(p.iocp, 0, jobAbortCompletionKey, nil)
	}
	p.releaseHandlesLocked()
	p.mu.Unlock()
}

func (p *supervisedInstaller) releaseHandlesLocked() {
	if !p.closed || (p.waitStarted && !p.waitDone) {
		return
	}
	if p.iocp != 0 {
		_ = windows.CloseHandle(p.iocp)
		p.iocp = 0
	}
	if p.job != 0 {
		_ = windows.CloseHandle(p.job)
		p.job = 0
	}
	if p.process != 0 {
		_ = windows.CloseHandle(p.process)
		p.process = 0
	}
}
