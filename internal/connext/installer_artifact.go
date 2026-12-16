// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package connext

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/realtimeinnovations/connext-cloud-cli/common"
)

const (
	PinnedConnextVersion     = "7.7.0.2"
	previousManagedVersion   = "7.7.0.1"
	MinManagedConnextVersion = "7.7.0.1"
)

// installerArtifact is a value snapshot of one pinned release artifact. Fields
// are private; callers receive a copy, never mutable shared release metadata.
type installerArtifact struct {
	version   string
	platform  string
	url       string
	sha256    string
	sizeBytes int64
}

func (a installerArtifact) Version() string { return a.version }
func (a installerArtifact) SHA256() string  { return a.sha256 }
func (a installerArtifact) SizeBytes() int64 {
	return a.sizeBytes
}

func (a installerArtifact) sharedPaths(root string) sharedInstallationPaths {
	return buildSharedInstallationPaths(root, a.version, a.sha256, a.platform)
}

func (a installerArtifact) installationPath(root string) string {
	return a.sharedPaths(root).Directory
}

func formatSizeMiB(sizeBytes int64) string {
	const mib = 1024 * 1024
	if sizeBytes <= 0 {
		return "unknown"
	}
	rounded := (sizeBytes + mib/2) / mib
	if rounded < 1 {
		rounded = 1
	}
	return fmt.Sprintf("%d MiB", rounded)
}

// Update the version, build, URLs, pinned digests, and exact S3 byte sizes
// together when changing the pinned Connext runtime release.
func bundledInstaller(goos, arch string) (installerArtifact, error) {
	const version = PinnedConnextVersion
	const build = "RTI_ER_797"
	var platform, bundle, digest string
	var sizeBytes int64
	switch goos + "/" + arch {
	case "linux/amd64":
		platform, bundle = "linux_x64", "x64Linux4gcc8.5.0.run"
		digest = "a28043822d14a13031c7bb23da88fce00c68480859cc8dc98648cb48056cb32e"
		sizeBytes = 935641165
	case "linux/arm64":
		platform, bundle = "linux_arm64", "armv8Linux4gcc8.5.0.run"
		digest = "d6d01bd440b6f8f48f514d81f3cb62fedc965bd8d2588034c9d2ec062aeb122d"
		sizeBytes = 588316298
	case "darwin/arm64":
		platform, bundle = "darwin_arm64", "arm64Darwin23clang16.0.dmg"
		digest = "36a2f09725de04b08cd7265da039bc64e451ea3f837fb9f52983433d7aa0e3e0"
		sizeBytes = 751406454
	case "windows/amd64":
		platform, bundle = "win32_x64", "x64Win64VS2017.exe"
		digest = "a8562e5a603f03ad69603317488511baac17fd7bfa8fd48396225d35c2d468ed"
		sizeBytes = 800128728
	default:
		return installerArtifact{}, common.UserError{Message: fmt.Sprintf("Automatic Connext runtime download is not available for %s/%s.", goos, arch)}
	}
	return installerArtifact{
		version:   version,
		platform:  platform,
		url:       fmt.Sprintf("https://s3.amazonaws.com/RTI/Bundles/%s/Evaluation/rti_connext_dds-%s_%s-lm-%s", version, version, build, bundle),
		sha256:    digest,
		sizeBytes: sizeBytes,
	}, nil
}

// previousManagedArtifact returns the trusted 7.7.0.1 shared artifact identity
// for recognition and reuse. It is never downloaded by rticloud.
func previousManagedArtifact(goos, arch string) (installerArtifact, error) {
	var platform, digest string
	switch goos + "/" + arch {
	case "linux/amd64":
		platform, digest = "linux_x64", "21e29502a38c3d575a9d2f89cb1e5f7d3f6242fb26770fda7b70bbb1476031bc"
	case "linux/arm64":
		platform, digest = "linux_arm64", "a8f5aebd5d554f7a6f5ff6ebc46b2657edf15eeff06278b27cccf336fac6d3ad"
	case "darwin/arm64":
		platform, digest = "darwin_arm64", "9af9b5b45b99da71996ee73a0cb7d56c06bea634b957a71fb68e7026d60acdac"
	case "windows/amd64":
		platform, digest = "win32_x64", "4c3059614577aa1502eda509e2665c39b7976a2d4b8e4d1f9490fa9c1131f76b"
	default:
		return installerArtifact{}, common.UserError{Message: fmt.Sprintf("Automatic Connext runtime download is not available for %s/%s.", goos, arch)}
	}
	return installerArtifact{
		version:  previousManagedVersion,
		platform: platform,
		sha256:   digest,
	}, nil
}

// trustedArtifacts returns approved managed builds for the host, newest first.
func trustedArtifacts(goos, arch string) ([]installerArtifact, error) {
	pinned, err := bundledInstaller(goos, arch)
	if err != nil {
		return nil, err
	}
	prev, err := previousManagedArtifact(goos, arch)
	if err != nil {
		return []installerArtifact{pinned}, nil
	}
	return []installerArtifact{pinned, prev}, nil
}

func trustedArtifactForVersion(goos, arch, version string) (installerArtifact, error) {
	artifacts, err := trustedArtifacts(goos, arch)
	if err != nil {
		return installerArtifact{}, err
	}
	for _, artifact := range artifacts {
		if artifact.version == version {
			return artifact, nil
		}
	}
	return installerArtifact{}, common.UserError{Message: fmt.Sprintf("No rticloud-owned shared Connext runtime matches %s.", version)}
}

func deriveBaseVersion(version string) (string, error) {
	parts := strings.Split(version, ".")
	if len(parts) != 4 {
		return "", fmt.Errorf("invalid exact Connext version: %s", version)
	}
	for _, part := range parts {
		if part == "" {
			return "", fmt.Errorf("invalid exact Connext version: %s", version)
		}
		for _, ch := range part {
			if ch < '0' || ch > '9' {
				return "", fmt.Errorf("invalid exact Connext version: %s", version)
			}
		}
	}
	return strings.Join(parts[:3], "."), nil
}

func buildSharedInstallationPaths(root, version, digest, platform string) sharedInstallationPaths {
	normalizedRoot := filepath.Clean(root)
	digest = strings.ToLower(digest)
	base, err := deriveBaseVersion(version)
	if err != nil {
		parts := strings.Split(version, ".")
		if len(parts) >= 3 {
			base = strings.Join(parts[:3], ".")
		} else {
			base = version
		}
	}
	shortHash := digest
	if len(shortHash) > 12 {
		shortHash = shortHash[:12]
	}
	versionDir := filepath.Join(normalizedRoot, version)
	hashDir := filepath.Join(versionDir, shortHash)
	prefix := filepath.Join(hashDir, platform)
	return sharedInstallationPaths{
		InstallationsRoot: normalizedRoot,
		VersionDirectory:  versionDir,
		HashDirectory:     hashDir,
		Prefix:            prefix,
		Directory:         filepath.Join(prefix, "rti_connext_dds-"+base),
		SHA256:            digest,
		Version:           version,
		Platform:          platform,
	}
}
