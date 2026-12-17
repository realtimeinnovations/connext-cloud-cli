// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/clierror"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/connext"
)

func TestRuntimeCommandsHelpAndArguments(t *testing.T) {
	var out bytes.Buffer
	if err := Execute([]string{"--help"}, &out, &out, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "runtime") || !strings.Contains(out.String(), "Manage the Connext runtime used by Gateway and Spy") {
		t.Fatalf("root help missing runtime command:\n%s", out.String())
	}

	out.Reset()
	if err := Execute([]string{"runtime", "--help"}, &out, &out, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "update") ||
		!strings.Contains(out.String(), "Install or select the recommended Connext runtime") ||
		!strings.Contains(out.String(), "uninstall") ||
		!strings.Contains(out.String(), "Release rticloud's ownership of a Connext runtime") {
		t.Fatalf("runtime help missing expected subcommands:\n%s", out.String())
	}

	out.Reset()
	err := Execute([]string{"runtime", "uninstall"}, &out, &out, nil)
	if err == nil {
		t.Fatal("expected error when version argument is omitted")
	}

	if !shouldSkipUpdateNotification([]string{"runtime", "update"}) {
		t.Fatal("expected runtime commands to skip update notification")
	}
}

func TestClassifyConnextRequiredUpdateError(t *testing.T) {
	err := &connext.RequiredUpdateError{MinVersion: "8.1", FoundVersion: "7.7.0.2"}
	wrapped := executionFailure(err, false, true)
	classified := clierror.From(wrapped)
	if classified == nil || classified.Code != clierror.CodeConnextUpdateRequired {
		t.Fatalf("expected CONNEXT_UPDATE_REQUIRED, got %+v", classified)
	}
}
