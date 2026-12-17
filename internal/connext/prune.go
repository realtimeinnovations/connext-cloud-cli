// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// pruneManagedInstallation runs under the installation lock after extraction
// and validation, before publishing the runtime as ready. Never trim on adoption.
func pruneManagedInstallation(directory string, artifact installerArtifact, options DiscoveryOptions) []error {
	root, err := managedRoot()
	if err != nil {
		return []error{err}
	}
	if filepath.Clean(directory) != artifact.installationPath(root) {
		return []error{fmt.Errorf("refusing to trim outside the shared runtime destination: %s", directory)}
	}
	if err := safeManagedPath(root, directory); err != nil {
		return []error{err}
	}
	if _, err := validateManaged(directory, artifact.version, options); err != nil {
		return []error{fmt.Errorf("refusing to trim an invalid installation: %w", err)}
	}
	rules := []struct {
		parent, name string
		prefix       bool
	}{
		{"", "doc", false},
		{"", "lib", false},
		{"third_party", "protobuf-", true},
		{"resource", "python_api", false},
		{filepath.Join("resource", "app"), "eclipse", false},
		{filepath.Join("resource", "app"), "node-", true},
		{filepath.Join("resource", "app", "app_support"), "system_designer", false},
		{filepath.Join("resource", "app", "app_support"), "admin_console", false},
	}
	var warnings []error
	for _, rule := range rules {
		parent := filepath.Join(directory, rule.parent)
		if err := safeManagedPath(root, parent); err != nil {
			warnings = append(warnings, err)
			continue
		}
		entries, err := os.ReadDir(parent)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			warnings = append(warnings, err)
			continue
		}
		for _, entry := range entries {
			if entry.Name() != rule.name && !(rule.prefix && strings.HasPrefix(entry.Name(), rule.name)) {
				continue
			}
			target := filepath.Join(parent, entry.Name())
			if err := safeManagedPath(root, target); err != nil {
				warnings = append(warnings, err)
				continue
			}
			if !entry.IsDir() {
				continue
			}
			if err := os.RemoveAll(target); err != nil {
				warnings = append(warnings, fmt.Errorf("unable to trim %s: %w", target, err))
			}
		}
	}
	return warnings
}
