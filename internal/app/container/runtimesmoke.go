// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"os"
	"path/filepath"

	appartifact "github.com/diggsweden/forge-ci/internal/app/artifact"
	"github.com/diggsweden/forge-ci/internal/cliio"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// VerifyRuntimeSmoke reads bounded regular-file evidence without running a
// candidate or contacting a provider. Artifact transport remains the caller's.
func VerifyRuntimeSmoke(ctx context.Context, file string, expected domaincontainer.RuntimeSmokeReceipt) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := domaincontainer.VerifyRuntimeSmokeReceipt(expected, expected); err != nil {
		return err
	}

	body, err := cliio.ReadRegularFile(file)
	if err != nil {
		return err
	}

	var receipt domaincontainer.RuntimeSmokeReceipt
	if err := decodeRuntimeJSON(body, &receipt); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	return domaincontainer.VerifyRuntimeSmokeReceipt(receipt, expected)
}

// VerifyRuntimeSmokeReceipts rechecks the successful jobs' receipts against
// the publisher-admitted child metadata. A green dependency from an earlier
// attempt is not authority to sign new bytes. No candidate code runs here.
func VerifyRuntimeSmokeReceipts(ctx context.Context, downloader provider.RunArtifactDownloader, manifest SignerImageAssembleInput, target string) error {
	derived, err := deriveSignerImageManifest(manifest)
	if err != nil {
		return err
	}

	work, err := os.MkdirTemp("", "runtime-smoke-receipts-*")
	if err != nil {
		return err
	}

	defer func() { _ = os.RemoveAll(work) }()

	for _, arch := range derived.Archs {
		ref, err := runtimeNativeRef(manifest.LayoutsDir, arch, derived.ImageRepository, derived.Name, derived.ManifestTag)
		if err != nil {
			return err
		}

		expected := domaincontainer.RuntimeSmokeReceipt{Source: manifest.SourceSHA, Target: target, Arch: arch, Ref: ref}
		if err := domaincontainer.VerifyRuntimeSmokeReceipt(expected, expected); err != nil {
			return err
		}

		directory := filepath.Join(work, arch)
		if _, err := appartifact.Download(ctx, downloader, nil, nil, provider.RunArtifactDownload{Name: "runtime-smoke-" + target + "-" + arch, Dir: directory}); err != nil {
			return err
		}

		if err := VerifyRuntimeSmoke(ctx, filepath.Join(directory, "receipt.json"), expected); err != nil {
			return err
		}
	}

	return nil
}
