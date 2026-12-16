// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package doctor

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/realtimeinnovations/connext-cloud-cli/gateway"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/connext"
	"github.com/realtimeinnovations/connext-cloud-cli/spy"
)

var doctorMinConnextVersion = func() string {
	if connext.CompareVersion(spy.MinConnextVersion, gateway.MinConnextVersion) > 0 {
		return spy.MinConnextVersion
	}
	return gateway.MinConnextVersion
}

func localChecks(r *Report, options Options) {
	minVersion := doctorMinConnextVersion()
	status, err := connext.InspectSharedRuntime(minVersion)
	ownershipPath, ownershipHint := status.TargetOwnershipIssue()
	c := Check{ID: "managed_connext", Label: "Connext runtime", Status: CheckPass}

	var usable *connext.Install
	switch {
	case err != nil:
		c.Status, c.Code, c.Message = CheckWarn, "MANAGED_UNAVAILABLE", "Shared Connext runtime is unavailable for this platform or home directory"
		c.Details = append(c.Details, detail("Optional setup", "Gateway/Spy can use an external Connext installation selected interactively."))
	case ownershipPath != "":
		c.Status, c.Code, c.Message = CheckFail, "CONNEXT_INVALID", status.TargetProblem
		if status.Selected != nil {
			usable = status.Selected
			c.Status, c.Code = CheckWarn, "CONNEXT_UPDATE_AVAILABLE"
			c.Message = fmt.Sprintf("%s installed. Update to %s blocked.", usable.Version, status.TargetVersion)
			c.Details = append(c.Details, detail("Location", usable.Path), detail("Update status", status.TargetProblem))
		}
		c.Details = append(c.Details, detail("Ownership file", ownershipPath))
		c.RequiredAction, c.NextStep = "recover_connext_ownership", ownershipHint
	case status.UpdateKind == connext.RuntimeUpdateRequired:
		c.Status, c.Code = CheckFail, "CONNEXT_UPDATE_REQUIRED"
		if status.FoundIncompatible != "" {
			c.Message = fmt.Sprintf("%s or later is required. Found %s.", status.MinVersion, status.FoundIncompatible)
		} else {
			c.Message = fmt.Sprintf("%s or later is required. No runtime found.", status.MinVersion)
		}
		c.RequiredAction, c.NextStep = "update_connext_runtime", "Run rticloud runtime update."
	case status.Selected != nil && status.UpdateKind == connext.RuntimeUpdateRecommended:
		usable = status.Selected
		c.Status, c.Code = CheckWarn, "CONNEXT_UPDATE_AVAILABLE"
		c.Message = fmt.Sprintf("%s installed. Update to %s recommended.", status.Selected.Version, status.TargetVersion)
		c.RequiredAction, c.NextStep = "update_connext_runtime", "Run rticloud runtime update."
		if status.TargetProblem != "" {
			c.Details = append(c.Details, detail("Update status", status.TargetProblem))
		}
		c.Details = append(c.Details, detail("Location", status.Selected.Path))
	case status.Selected != nil:
		usable = status.Selected
		c.Status = CheckPass
		c.Message = fmt.Sprintf("%s installed.", status.Selected.Version)
		c.Details = append(c.Details, detail("Location", status.Selected.Path))
	case status.Damaged:
		c.Status, c.Code = CheckFail, "CONNEXT_INVALID"
		c.Message = status.DamagedProblem
		if c.Message == "" {
			c.Message = "Connext runtime installation is incomplete or its metadata is invalid."
		}
		if status.DamagedPath != "" {
			c.Details = append(c.Details, detail("Location", status.DamagedPath))
		}
		c.RequiredAction, c.NextStep = "update_connext_runtime", fmt.Sprintf("Run rticloud runtime update to install %s.", status.TargetVersion)
	default:
		c.Status, c.Code = CheckWarn, "CONNEXT_MISSING"
		c.Message = fmt.Sprintf("No runtime found. Install %s to use Gateway or Spy.", status.TargetVersion)
		c.RequiredAction, c.NextStep = "install_connext_runtime", "Run rticloud runtime update."
		c.Details = append(c.Details, detail("Optional setup", "Installed on first interactive Gateway/Spy setup; not needed for Cloud commands."))
	}
	if home := os.Getenv("NDDSHOME"); home != "" {
		c.Details = append(c.Details, detail("NDDSHOME", home), detail("Selection", "These checks describe the shared Connext runtime; an external NDDSHOME requires confirmation or --skip-preflight."))
	} else if usable != nil {
		c.Details = append(c.Details, detail("Selection", "Shared Connext runtime is the default"))
	}
	r.add(c)
	if usable == nil {
		r.add(skip("gateway_tools", "Gateway tools", "No usable Connext runtime", "managed_connext"))
		r.add(skip("spy_tool", "Spy tool", "No usable Connext runtime", "managed_connext"))
		r.add(skip("license", "Connext license", "No usable Connext runtime", "managed_connext"))
	} else {
		r.add(toolsCheck(*usable, "gateway_tools", "Gateway tools", gateway.MinConnextVersion, []string{"rtiroutingservice", "rticollectorservicelite"}))
		r.add(toolsCheck(*usable, "spy_tool", "Spy tool", spy.MinConnextVersion, []string{"rtiddsspy"}))
		r.add(licenseCheck(*usable, options))
	}
	gatewayPath, spyPath := options.GatewayPath, options.SpyPath
	if gatewayPath == "" {
		gatewayPath = filepath.Join(".connext", "gateway.yaml")
	}
	if spyPath == "" {
		spyPath = filepath.Join(".connext", "spy.yaml")
	}
	r.add(projectCheck("gateway", gatewayPath))
	r.add(projectCheck("spy", spyPath))
}

func toolsCheck(install connext.Install, id, label, minimum string, tools []string) Check {
	c := Check{ID: id, Label: label, Status: CheckPass, Message: "Required launchers present and executable"}
	for _, tool := range tools {
		if err := connext.ValidateManagedTool(install, tool, minimum); err != nil {
			c.Status, c.Code, c.Message = CheckFail, "CONNEXT_COMPONENT_INVALID", "Required launcher missing, invalid, or Connext version too old"
			c.RequiredAction, c.NextStep = "update_connext_runtime", "Run rticloud runtime update."
			c.Details = append(c.Details, detail(tool, "Failed · "+connext.Executable(install.Path, tool)))
		} else {
			c.Details = append(c.Details, detail(tool, "OK"))
		}
	}
	return c
}

func licenseCheck(install connext.Install, options Options) Check {
	c := Check{ID: "license", Label: "Connext license", Status: CheckPass, Message: "Required feature and expiration metadata checked; Connext validates the license at runtime"}
	inspection, err := connext.InspectManagedLicense(install)
	environmentLicense := os.Getenv("RTI_LICENSE_FILE") != ""
	if err != nil {
		c.Status, c.Code, c.Message = CheckFail, "LICENSE_UNREADABLE", "License source cannot be read safely"
		c.RequiredAction, c.NextStep = "repair_license", "Check the configured license file paths and permissions, then run rticloud doctor."
		if environmentLicense {
			c.Details = append(c.Details, detail("RTI_LICENSE_FILE", inspection.Source))
			c.NextStep = "Check RTI_LICENSE_FILE and its file permissions, or unset RTI_LICENSE_FILE to use a different license."
		}
		return c
	}
	if inspection.Contents == nil {
		c.Status, c.Code, c.Message = CheckWarn, "LICENSE_MISSING", "No readable license found"
		c.RequiredAction, c.NextStep = "setup_license", "Run rticloud license use <path> or rticloud license refresh, then rerun Gateway/Spy."
		return c
	}
	c.SourceKind = inspection.SourceKind
	c.Details = append(c.Details, detail("Source", inspection.Source))
	if environmentLicense {
		c.Details = append(c.Details, detail("Selection", "Found via RTI_LICENSE_FILE; used directly without copying"), detail("Override", "Unset RTI_LICENSE_FILE to use a different license."))
	} else if inspection.Source != inspection.CanonicalPath {
		c.Status, c.Code, c.Message = CheckWarn, "LICENSE_IMPORT_CONFIRMATION_REQUIRED", "Confirmation is required to copy and use this license file for Connext Professional components"
		c.Details = append(c.Details, detail("Copy destination", inspection.CanonicalPath), detail("Copy", "Explicit confirmation required; license file has not been copied"))
		c.RequiredAction, c.NextStep = "confirm_license_import", "Run rticloud gateway or rticloud spy interactively to copy and use this license file, or download a license from evaluation.rti.com."
	} else {
		c.Details = append(c.Details, detail("Selection", "Saved managed license; managed launches use this file directly"))
	}
	c.Features = connext.ParseLicenseFeatures(inspection.Contents, options.Now)
	unknown, expiring, expired := len(c.Features) == 0, false, false
	for _, f := range c.Features {
		unknown = unknown || f.Status == connext.LicenseUnknown
		expiring = expiring || f.Status == connext.LicenseExpiring
		expired = expired || f.Status == connext.LicenseExpired
	}
	// Concatenated license files can contain alternative grants for a feature.
	// Report expired records, but do not infer runtime rejection from those alone.
	switch {
	case expired:
		c.Status, c.Code, c.Message = CheckWarn, "LICENSE_EXPIRED_RECORDS", "License contains expired feature records; runtime acceptance is not verified"
	case unknown:
		c.Status, c.Code, c.Message = CheckWarn, "LICENSE_EXPIRATION_UNKNOWN", "Some license expiration metadata is unrecognized"
	case expiring:
		c.Status, c.Code, c.Message = CheckWarn, "LICENSE_EXPIRING", "License feature records expire within 14 days"
	}
	if connext.LicenseNeedsRenewal(c.Features) {
		c.RequiredAction, c.NextStep = "renew_license", "Before the required feature grants expire, run rticloud license refresh or rticloud license use <path>."
	}
	if problems := connext.LicenseFeatureProblems(c.Features); len(problems) != 0 {
		c.Status, c.Code, c.Message = CheckWarn, "LICENSE_REQUIRED_FEATURES_UNAVAILABLE", "Required license features are missing, expired, or unverified"
		c.Details = append(c.Details, detail("Required features", strings.Join(connext.RequiredLicenseFeatures(), ", ")))
		for _, problem := range problems {
			c.Details = append(c.Details, detail("Precheck", problem))
		}
		c.RequiredAction, c.NextStep = "review_connext_license", "Run rticloud license use <path> with a current license, or rticloud license refresh. Required metadata: RTIPRO, RTISECURITY, RTIRWT."
	}
	if environmentLicense && c.RequiredAction != "" {
		c.NextStep = "Check or replace the file selected by RTI_LICENSE_FILE, or unset RTI_LICENSE_FILE before running rticloud license use <path> or rticloud license refresh."
	}
	return c
}

func projectCheck(command, path string) Check {
	c := Check{ID: command + "_config", Label: map[string]string{"gateway": "Gateway config", "spy": "Spy config"}[command], Status: CheckPass, Message: "YAML parsed successfully; runtime resources not checked", Details: []Detail{detail("Source", path)}}
	// Use each command's own YAML reader, without its setup/preflight workflow.
	workDir := filepath.Dir(filepath.Dir(path))
	var values map[string]any
	var err error
	if command == "gateway" {
		values, err = gateway.NewGatewayApp(workDir, io.Discard).ReadConfig()
	} else {
		values, err = spy.NewApp(workDir, io.Discard).ReadConfig()
	}
	if err != nil {
		c.Status, c.Message = CheckFail, "Project configuration cannot be read or parsed"
	} else if _, statErr := os.Stat(path); values == nil && os.IsNotExist(statErr) {
		c.Status, c.Code, c.Message = CheckSkip, "PROJECT_NOT_CONFIGURED", "Not configured in this directory · optional, no action needed"
	} else if len(values) == 0 {
		c.Status, c.Message = CheckFail, "Project configuration is empty"
	}
	if c.Status == CheckFail {
		c.Code = "PROJECT_CONFIG_INVALID"
		c.RequiredAction, c.NextStep = "repair_project_configuration", fmt.Sprintf("Repair %s, then run rticloud doctor.", path)
	}
	return c
}
