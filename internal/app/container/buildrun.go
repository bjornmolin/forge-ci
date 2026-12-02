// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"fmt"
	"io"

	appenforcement "github.com/diggsweden/forge-ci/internal/app/enforcement"
	appsecurity "github.com/diggsweden/forge-ci/internal/app/security"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/output"
)

// BuildAndScanInput drives BuildAndScan: the build-image parameters plus the
// threshold of the vulnerability scan every exported layout gets.
type BuildAndScanInput struct {
	Build BuildImageInput

	// ScanSeverity is the scan's blocking threshold; see
	// appsecurity.ScanContainerInput.Severity.
	ScanSeverity string
	// TrivyVersion is embedded in the GitLab container-scanning report.
	TrivyVersion string
}

// BuildAndScan builds one platform. In oci mode it scans the exported layout
// before keeping it, so a failed scan leaves no layout for the publication job,
// and the scan writes its SARIF + GitLab container-scanning report at the
// default paths for the forge job to upload. Load and local modes build only.
//
// This is the container sibling of the language `build <eco> run` consolidation:
// the build-logic sequence is owned in Go; the forge job keeps only the
// platform-transport steps (login, artifact download/upload) around it.
func BuildAndScan(
	ctx context.Context,
	builder imageBuilder,
	trivy appsecurity.TrivyOps,
	out, stderr io.Writer,
	annot output.Annotator,
	in BuildAndScanInput,
) error {
	if _, err := appenforcement.Resolve(ctx); err != nil {
		return err
	}

	// A malformed request is named as such before the scan-specific refusals.
	if err := validateBuild(buildRequest(in.Build), in.Build.HostArch); err != nil {
		return err
	}

	if in.Build.Mode != domaincontainer.BuildModeOCI {
		return BuildImage(ctx, builder, out, in.Build)
	}

	// Refused before the build, which it could not repair.
	if in.Build.ImageRef == "" {
		return fmt.Errorf("--image-ref names the image the oci-mode scan reports on: %w", errs.ErrUsage)
	}

	if trivy == nil {
		return fmt.Errorf("admin policy requires a vulnerability scanner: %w", errs.ErrPrerequisite)
	}

	// --cache-to writes during the build, before a scan could refuse it.
	if in.Build.CachePush {
		in.Build.CachePush = false
		_, _ = fmt.Fprintln(out, "Registry cache export disabled for scan-before-publication; cache reads remain enabled.")
	}

	check := func(scanContext context.Context, directory string) error {
		return appsecurity.ScanContainer(scanContext, trivy, out, stderr, annot, appsecurity.ScanContainerInput{
			ImageRef: in.Build.ImageRef, OCILayout: directory, Platform: in.Build.Platform, Severity: in.ScanSeverity, TrivyVersion: in.TrivyVersion,
		})
	}

	return buildImage(ctx, builder, out, in.Build, check)
}
