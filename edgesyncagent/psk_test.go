// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package edgesyncagent

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/edgestore"
)

func TestRenewPSKMismatchOmitsPassphrases(t *testing.T) {
	const saved, server, next = "local-before-rotation", "server-after-rotation", "staged-for-next-cycle"
	dir := t.TempDir()
	primary := pskSecretPath(dir)
	if err := os.WriteFile(primary, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	a := NewAgent(edgestore.New(dir), &output)
	a.RequestPSKFunc = func(_, _, _, _, _, _ string) error {
		if err := os.WriteFile(primary, []byte(server), 0o600); err != nil {
			return err
		}
		return os.WriteFile(pskSecretExtraPath(dir), []byte(server+"\n"+next), 0o600)
	}

	p := &profile{serviceID: "service1", participantID: "part1"}
	if _, _, err := a.renewPSKAt80(p, "", "", "", "", dir); err != nil {
		t.Fatal(err)
	}
	detail := output.String()
	if !strings.Contains(detail, "server has already rotated") ||
		!strings.Contains(detail, "service=service1 participant=part1") {
		t.Error("renewal warning lacks rotation or profile details")
	}
	for _, passphrase := range []string{saved, server, next} {
		if strings.Contains(detail, passphrase) {
			t.Error("renewal warning contains a PSK")
		}
	}
}
