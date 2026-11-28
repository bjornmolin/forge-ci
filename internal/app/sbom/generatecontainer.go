// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package sbom

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/diggsweden/forge-ci/internal/clicolor"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	domainversion "github.com/diggsweden/forge-ci/internal/domain/version"
	"github.com/diggsweden/forge-ci/internal/listval"
)

// GenerateContainerInput drives GenerateContainer.
type GenerateContainerInput struct {
	// Name distinguishes tag variants in the same repository; empty retains
	// the repository basename for existing direct callers.
	Name string
	// ArtifactTypes is the comma-separated list (e.g. "maven,npm").
	// Empty → a single generation pass with no artifact-type loop.
	ArtifactTypes string
	// RefName is the git ref (typically $CI_REF_NAME). A leading "v"
	// is stripped — `${CI_REF_NAME#v}`.
	RefName string
	// Repo is the org/repo string (typically $CI_REPO). The trailing
	// path component is used as the project name.
	Repo string
	// ImageName is the registry image name (e.g. ghcr.io/owner/app).
	ImageName string
	// ImageDigest is the @sha256:... suffix the bash joins with @.
	ImageDigest string
	// Platform is the platform the digest is the image of, os/arch[/variant]:
	// each platform of a multi-platform image has an SBOM of its own, named
	// for it.
	Platform string
}

// GenerateContainer is the thin wrapper around the SBOM generator for
// `analyzed-container` layer SBOMs produced after a multi-artifact
// container is published.
//
// ArtifactTypes labels the dependencies; the image is scanned only once.
func GenerateContainer(
	ctx context.Context,
	syft SyftOps,
	mvn MavenOps,
	gitRepo GitOps,
	out, stderr io.Writer,
	in GenerateContainerInput,
) error {
	if in.RefName == "" {
		return fmt.Errorf("ref name is required: pass --ref-name <tag> or set $CI_REF_NAME (or $GITHUB_REF_NAME): %w", errs.ErrUsage)
	}

	if in.Repo == "" {
		return fmt.Errorf("repository is required: pass --repository <owner/repo> or set $CI_REPO (or $GITHUB_REPOSITORY): %w", errs.ErrUsage)
	}

	if in.ImageName == "" {
		return fmt.Errorf("image name is required: pass --image-name <ref> or set $IMAGE_NAME: %w", errs.ErrUsage)
	}

	if in.ImageDigest == "" {
		return fmt.Errorf("image digest is required: pass --image-digest <sha256:…> or set $IMAGE_DIGEST: %w", errs.ErrUsage)
	}

	if !domaincontainer.ValidDigest(in.ImageDigest) {
		return fmt.Errorf("image digest must be canonical sha256:<64 lowercase hex>: %w", errs.ErrUsage)
	}

	if !validPlatform(in.Platform) {
		return fmt.Errorf("platform is required as os/arch[/variant]: pass --platform <linux/amd64> or set $PLATFORM: %w", errs.ErrUsage)
	}

	version := domainversion.StripVPrefix(in.RefName)
	projectName := cmp.Or(in.Name, filepath.Base(in.Repo))
	image := in.ImageName + "@" + in.ImageDigest

	gen := GenerateInput{
		Layers:            "analyzed-container",
		Version:           version,
		Name:              projectName,
		ContainerImage:    image,
		ContainerPlatform: in.Platform,
	}

	// The declared artifact types are reported, not iterated over: the
	// analyzed-container layer describes the image and is the same document
	// whichever ecosystems went into it. Generating it once per type wrote
	// the same two files repeatedly, each run overwriting the last, at the
	// cost of a full image scan apiece.
	if declared := declaredArtifactTypes(in.ArtifactTypes); len(declared) == 0 {
		_, _ = fmt.Fprintln(out, "No artifact dependencies - generating SBOM from container image only")
	} else {
		for _, t := range declared {
			_, _ = fmt.Fprintf(out, "Generating SBOM for artifact type: %s\n", t)
		}
	}

	if err := Generate(ctx, syft, mvn, gitRepo, nil, out, stderr, gen); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(out, "%s Container SBOM generation completed\n", clicolor.Check(out))

	return nil
}

// declaredArtifactTypes returns the non-empty, trimmed artifact types the
// caller declared.
func declaredArtifactTypes(raw string) []string {
	out := make([]string, 0, 4)

	for _, t := range listval.Tokens(raw) {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}

	return out
}

// validPlatform holds a platform to os/arch[/variant], each part lowercase
// letters and digits, so that it names a file.
func validPlatform(platform string) bool {
	parts := strings.Split(platform, "/")
	if len(parts) < 2 || len(parts) > 3 {
		return false
	}

	for _, part := range parts {
		if part == "" || strings.Trim(part, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
			return false
		}
	}

	return true
}
