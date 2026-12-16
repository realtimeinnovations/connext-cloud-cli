//go:build !windows

// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"context"
	"io"
	"os/exec"
	"sync"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/terminal"
)

func InstallerHelper([]string) (int, bool) { return 0, false }

func retryElevatedInstaller(_ context.Context, _, _ string, _, _ io.Writer, cause error) error {
	return cause
}

type supervisedInstaller struct {
	cmd *exec.Cmd
}

func startSupervisedInstaller(command string, args []string, wantStdin bool) (*supervisedInstaller, io.ReadCloser, io.ReadCloser, io.WriteCloser, error) {
	cmd := exec.Command(command, args...)
	terminal.PrepareProcess(cmd)

	// Always read via pipes (never pass *os.File directly) so we wait until
	// background installer workers close inherited stdout/stderr handles.
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, nil, nil, nil, err
	}

	var stdin io.WriteCloser
	if wantStdin {
		stdin, err = cmd.StdinPipe()
		if err != nil {
			return nil, nil, nil, nil, err
		}
	}

	if err := cmd.Start(); err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		return nil, nil, nil, nil, err
	}

	return &supervisedInstaller{cmd: cmd}, stdoutPipe, stderrPipe, stdin, nil
}

func (p *supervisedInstaller) Wait(pipeWG *sync.WaitGroup, stdin io.WriteCloser) error {
	pipeWG.Wait()
	if stdin != nil {
		_ = stdin.Close()
	}
	return p.cmd.Wait()
}

func (p *supervisedInstaller) Kill() {
	if p != nil && p.cmd != nil && p.cmd.Process != nil {
		terminal.KillProcess(p.cmd.Process)
	}
}

func (p *supervisedInstaller) Close() {}
