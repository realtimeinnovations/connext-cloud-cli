//go:build !windows

// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"errors"
	"math"
	"syscall"
)

func probeLocalProcessOS(pid int64) processLiveness {
	if pid <= 0 || pid > math.MaxInt32 {
		return processUncertain
	}
	err := syscall.Kill(int(pid), 0)
	if err == nil {
		return processAlive
	}
	if errors.Is(err, syscall.ESRCH) {
		return processGone
	}
	return processUncertain
}
