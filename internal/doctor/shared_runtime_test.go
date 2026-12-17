// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/realtimeinnovations/connext-cloud-cli/internal/connext"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/connext/connexttest"
)

func TestDoctorBeforeAfterHealthy7701WithBroken7702(t *testing.T) {
	o, home, install7702 := fixture(t)
	// Remove Spy launcher from 7.7.0.2 and add a healthy shared 7.7.0.1.
	if err := os.Remove(connext.Executable(install7702.Path, "rtiddsspy")); err != nil {
		t.Fatal(err)
	}
	install7701 := connexttest.Seed(t, "7.7.0.1", "rticloud")
	before := snapshot(t, home)

	// Doctor and DiscoverInstall must agree on 7.7.0.1.
	launched, err := connext.DiscoverInstall(map[string]string{}, connext.DiscoveryOptions{})
	if err != nil || launched.Path != install7701 || launched.Version != "7.7.0.1" {
		t.Fatalf("launch selected %+v err=%v, want 7.7.0.1 at %s", launched, err, install7701)
	}

	r := Run(context.Background(), o)
	if !r.Healthy || r.ExitCode != 0 {
		t.Fatalf("expected healthy report with recommended update: %+v", r)
	}
	c := check(t, r, "managed_connext")
	if c.Label != "Connext runtime" || c.Status != CheckWarn || c.Message != "7.7.0.1 installed. Update to 7.7.0.2 recommended." {
		t.Fatalf("unexpected managed_connext check: %+v", c)
	}
	if c.NextStep != "Run rticloud runtime update." {
		t.Fatalf("unexpected next step: %+v", c)
	}
	foundUpdateStatus := false
	for _, d := range c.Details {
		if d.Label == "Update status" && d.Value == "The 7.7.0.2 installation is missing the Spy launcher." {
			foundUpdateStatus = true
		}
	}
	if !foundUpdateStatus {
		t.Fatalf("missing Update status detail: %+v", c.Details)
	}
	if spyCheck := check(t, r, "spy_tool"); spyCheck.Status != CheckPass {
		t.Fatalf("expected spy_tool to pass against 7.7.0.1: %+v", spyCheck)
	}
	if gwCheck := check(t, r, "gateway_tools"); gwCheck.Status != CheckPass {
		t.Fatalf("expected gateway_tools to pass against 7.7.0.1: %+v", gwCheck)
	}
	if !reflect.DeepEqual(before, snapshot(t, home)) {
		t.Fatal("doctor mutated files")
	}

	// Verify text and JSON rendering.
	var textOut, jsonOut bytes.Buffer
	if err := r.Write(&textOut, "text"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(textOut.String(), "7.7.0.1 installed. Update to 7.7.0.2 recommended.") ||
		!strings.Contains(textOut.String(), "The 7.7.0.2 installation is missing the Spy launcher.") {
		t.Fatalf("unexpected text output:\n%s", textOut.String())
	}
	if err := r.Write(&jsonOut, "json"); err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(jsonOut.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
}

func TestDoctorExplainsBlockedOwnershipRepair(t *testing.T) {
	o, home, target := fixture(t)
	path := filepath.Join(filepath.Dir(target.Path), connext.InstallationOwnershipFile)
	writeFile(t, path, "{broken")
	for _, fallback := range []bool{false, true} {
		want := CheckFail
		if fallback {
			connexttest.Seed(t, "7.7.0.1", "rticloud")
			want = CheckWarn
		}
		before := snapshot(t, home)
		report := Run(context.Background(), o)
		c := check(t, report, "managed_connext")
		if c.Status != want || c.RequiredAction != "recover_connext_ownership" || !strings.Contains(c.NextStep, "RTI Support") {
			t.Fatalf("fallback=%v: unexpected check: %+v", fallback, c)
		}
		if fallback && (!strings.Contains(c.Message, "7.7.0.1") || check(t, report, "spy_tool").Status != CheckPass) {
			t.Fatal("expected doctor to keep checking the healthy fallback")
		}
		var out bytes.Buffer
		if err := report.Write(&out, "text"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), path) || strings.Contains(out.String(), "rticloud runtime update") {
			t.Fatalf("unexpected recovery guidance: %s", out.String())
		}
		if !reflect.DeepEqual(before, snapshot(t, home)) {
			t.Fatal("doctor changed the installation")
		}
	}
}

func TestDoctorBeforeAfterDamaged7701ReportsDamage(t *testing.T) {
	o, _, install7702 := fixture(t)
	if err := os.RemoveAll(filepath.Dir(filepath.Dir(install7702.Path))); err != nil {
		t.Fatal(err)
	}
	previous := connexttest.Seed(t, "7.7.0.1", "rticloud")
	writeFile(t, filepath.Join(filepath.Dir(previous), connext.InstallationOwnershipFile), `{not valid json`)
	r := Run(context.Background(), o)
	if r.Healthy || r.ExitCode != 1 {
		t.Fatalf("expected failing report for damaged 7.7.0.1: %+v", r)
	}
	c := check(t, r, "managed_connext")
	if c.Status != CheckFail || c.Message != "Found 7.7.0.1, but its installation metadata is invalid." {
		t.Fatalf("unexpected damaged check: %+v", c)
	}
	if c.NextStep != "Run rticloud runtime update to install 7.7.0.2." {
		t.Fatalf("unexpected next step: %+v", c)
	}
	for _, id := range []string{"gateway_tools", "spy_tool", "license"} {
		sc := check(t, r, id)
		if sc.Status != CheckSkip || sc.Message != "No usable Connext runtime" {
			t.Fatalf("unexpected %s skip: %+v", id, sc)
		}
	}
}

func TestDoctorPrivateOnlyCopyReportsNoRuntimeFoundAndLeavesFilesUntouched(t *testing.T) {
	o, home, install7702 := fixture(t)
	if err := os.RemoveAll(filepath.Join(home, ".rti", "installations")); err != nil {
		t.Fatal(err)
	}
	_ = install7702
	privatePath := filepath.Join(home, ".rti", "rticloud", "installations", "7.7.0.1", "linux_x64", "rti_connext_dds-7.7.0")
	writeFile(t, filepath.Join(privatePath, "rti_versions.xml"), `<rti><host><base_version>7.7.0.1</base_version></host></rti>`)
	before := snapshot(t, home)

	r := Run(context.Background(), o)
	if !r.Healthy || r.ExitCode != 0 {
		t.Fatalf("missing runtime should warn, not fail: %+v", r)
	}
	c := check(t, r, "managed_connext")
	if c.Status != CheckWarn || c.Message != "No runtime found. Install 7.7.0.2 to use Gateway or Spy." || c.NextStep != "Run rticloud runtime update." {
		t.Fatalf("unexpected private-only check: %+v", c)
	}
	if !reflect.DeepEqual(before, snapshot(t, home)) {
		t.Fatal("doctor modified private copy")
	}
}

func TestDoctorRequiredUpdateWithAndWithoutInstalledRuntime(t *testing.T) {
	oldMin := doctorMinConnextVersion
	doctorMinConnextVersion = func() string { return "8.1" }
	t.Cleanup(func() { doctorMinConnextVersion = oldMin })

	t.Run("with-7.7.0.2", func(t *testing.T) {
		o, _, _ := fixture(t)
		r := Run(context.Background(), o)
		c := check(t, r, "managed_connext")
		if r.Healthy || r.ExitCode != 1 || c.Status != CheckFail || c.Code != "CONNEXT_UPDATE_REQUIRED" ||
			c.Message != "8.1 or later is required. Found 7.7.0.2." || c.NextStep != "Run rticloud runtime update." {
			t.Fatalf("unexpected required-update check: %+v", c)
		}
	})

	t.Run("empty-store", func(t *testing.T) {
		o, home, _ := fixture(t)
		if err := os.RemoveAll(filepath.Join(home, ".rti", "installations")); err != nil {
			t.Fatal(err)
		}
		r := Run(context.Background(), o)
		c := check(t, r, "managed_connext")
		if r.Healthy || r.ExitCode != 1 || c.Status != CheckFail || c.Code != "CONNEXT_UPDATE_REQUIRED" ||
			c.Message != "8.1 or later is required. No runtime found." || c.NextStep != "Run rticloud runtime update." {
			t.Fatalf("unexpected required-update empty check: %+v", c)
		}
	})
}
