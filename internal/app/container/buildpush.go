// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/ci"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/retry"
)

const (
	defaultBuildPushContext = "."

	// tls-verify flag values shared by the push commands.
	tlsVerifyTrue  = "true"
	tlsVerifyFalse = "false"
)

// BuildPushTool is the Buildah surface needed by build-push-oci-image.
type BuildPushTool interface {
	BuildManifest(ctx context.Context, req domaincontainer.BuildPushManifestBuildRequest, out io.Writer) error
	ExportManifestToLayout(ctx context.Context, authFile string, tlsVerify bool, manifest, layoutDir string, out io.Writer) error
}

// BuildPushGit reads checkout identity/timestamp for reproducible labels.
type BuildPushGit interface {
	RevParse(ctx context.Context, ref string) (string, error)
	CommitUnixTime(ctx context.Context, ref string) (string, error)
}

// BuildPushOCIImageInput drives `container build-push-oci-image`, a Go port of
// a public reusable-workflow build-push-oci-image action body.
type BuildPushOCIImageInput struct {
	// OCILabels carries the caller-supplied org.opencontainers.image.*
	// label fields; RefName, Version, Revision, and Documentation default
	// from the tag/checkout when empty.
	domaincontainer.OCILabels

	Tag           string
	Containerfile string
	BuildsJSON    string
	Image         string
	Context       string

	AuthFile      string
	TLSVerify     string
	ServerURL     string
	Repository    string
	RetryAttempts int
	RetryDelay    time.Duration
}

// BuildPushOCIImageOutput is the action output contract.
type BuildPushOCIImageOutput struct {
	Image  string
	Digest string
	// Platforms are the platforms of the pushed manifest list, in plan order.
	Platforms []string
}

// BuildPushOCIImage builds every requested platform into one buildah manifest,
// pushes it, and writes image/digest outputs.
//
//nolint:cyclop // plan, build, push, digest postcondition and optional outputs are independent phases.
func BuildPushOCIImage(ctx context.Context, tool BuildPushTool, registry ManifestPublishRegistry, git BuildPushGit, checkLayout func(context.Context, string, []string) error, sink ci.OutputSink, out io.Writer, in BuildPushOCIImageInput) (*BuildPushOCIImageOutput, error) {
	plan, err := deriveBuildPushPlan(ctx, git, in)
	if err != nil {
		return nil, err
	}

	if buildErr := buildPushPlatforms(ctx, tool, out, in, plan); buildErr != nil {
		return nil, buildErr
	}

	layoutDir, err := os.MkdirTemp("", "forge-ci-build-push-*")
	if err != nil {
		return nil, fmt.Errorf("create build publication layout: %w", err)
	}
	defer func() { _ = os.RemoveAll(layoutDir) }()

	if exportErr := tool.ExportManifestToLayout(ctx, in.AuthFile, plan.TLSVerify, plan.Manifest, layoutDir, out); exportErr != nil {
		return nil, exportErr
	}

	platforms := make([]string, 0, len(plan.Builds))
	for _, build := range plan.Builds {
		platforms = append(platforms, build.Platform)
	}

	if checkLayout != nil {
		if scanErr := checkLayout(ctx, layoutDir, platforms); scanErr != nil {
			return nil, scanErr
		}
	}

	if out != nil {
		_, _ = fmt.Fprintf(out, "Pushing multi-arch manifest %s...\n", plan.Manifest)
	}

	digest, err := retry.Do(ctx, out, retry.Attempts(in.RetryAttempts, defaultBuildPushRetryAttempts), retry.Delay(in.RetryDelay, defaultBuildPushRetryDelay), func() (string, error) {
		return registry.PushIndexLayout(ctx, layoutDir, plan.Manifest)
	})
	if err != nil {
		return nil, err
	}

	if err = verifyPublishedLayout(ctx, registry, out, plan.Manifest, digest, in.RetryAttempts, in.RetryDelay); err != nil {
		return nil, err
	}

	if out != nil {
		_, _ = fmt.Fprintf(out, "Pushed %s@%s\n", plan.Manifest, digest)
	}

	if sink != nil {
		if err := sink.Set(ctx, "image", plan.Image); err != nil {
			return nil, err
		}

		if err := sink.Set(ctx, outputKeyDigest, digest); err != nil {
			return nil, err
		}

		// A later step scans or verifies every platform that was built, and
		// takes the list from here instead of reading the build plan again.
		if err := sink.Set(ctx, "platforms", strings.Join(platforms, ",")); err != nil {
			return nil, err
		}
	}

	return &BuildPushOCIImageOutput{Image: plan.Image, Digest: digest, Platforms: platforms}, nil
}

// buildPushPlatforms builds every planned platform into the shared manifest.
func buildPushPlatforms(ctx context.Context, tool BuildPushTool, out io.Writer, in BuildPushOCIImageInput, plan buildPushPlan) error {
	for _, build := range plan.Builds {
		if out != nil {
			_, _ = fmt.Fprintf(out, "Building %s image for %s...\n", build.Platform, plan.Manifest)
		}

		if err := tool.BuildManifest(ctx, domaincontainer.BuildPushManifestBuildRequest{
			AuthFile:        in.AuthFile,
			Manifest:        plan.Manifest,
			TLSVerify:       plan.TLSVerify,
			SourceDateEpoch: plan.SourceDateEpoch,
			Platform:        build.Platform,
			Containerfile:   in.Containerfile,
			BuildArgs:       build.BuildArgs,
			Labels:          plan.Labels,
			Context:         plan.Context,
		}, out); err != nil {
			return err
		}
	}

	return nil
}

type buildPushPlan struct {
	Image           string
	Manifest        string
	Context         string
	TLSVerify       bool
	Builds          []domaincontainer.BuildPushPlatformBuild
	Labels          []string
	SourceDateEpoch string
}

func deriveBuildPushPlan(ctx context.Context, git BuildPushGit, in BuildPushOCIImageInput) (buildPushPlan, error) {
	if err := validateBuildPushInput(in); err != nil {
		return buildPushPlan{}, err
	}

	builds, err := parseBuildPushBuilds(in.BuildsJSON)
	if err != nil {
		return buildPushPlan{}, err
	}

	tlsVerify := in.TLSVerify == tlsVerifyTrue

	image := in.Image
	if image == "" {
		image, err = defaultBuildPushImage(in.ServerURL, in.Repository)
		if err != nil {
			return buildPushPlan{}, err
		}
	}

	url := strings.TrimRight(in.ServerURL, "/") + "/" + in.Repository
	refName := defaultBuildPushString(in.RefName, in.Tag)
	version := defaultBuildPushString(in.Version, in.Tag)
	documentation := defaultBuildPushString(in.Documentation, url+"#readme")

	revision := in.Revision
	if revision == "" {
		revision, err = git.RevParse(ctx, "HEAD")
		if err != nil {
			return buildPushPlan{}, err
		}
	}

	sourceDateEpoch, err := git.CommitUnixTime(ctx, "HEAD")
	if err != nil {
		return buildPushPlan{}, err
	}

	created, err := buildPushCreated(sourceDateEpoch)
	if err != nil {
		return buildPushPlan{}, err
	}

	// Start from the caller-supplied labels and fill in the derived values.
	ociLabels := in.OCILabels
	ociLabels.Version = version
	ociLabels.Revision = revision
	ociLabels.RefName = refName
	ociLabels.Documentation = documentation

	labels, err := OCIReleaseLabels(OCIReleaseLabelsInput{
		OCILabels: ociLabels,
		Created:   created,
		Source:    url,
	})
	if err != nil {
		return buildPushPlan{}, err
	}

	return buildPushPlan{
		Image:           image,
		Manifest:        image + ":" + in.Tag,
		Context:         defaultBuildPushString(in.Context, defaultBuildPushContext),
		TLSVerify:       tlsVerify,
		Builds:          builds,
		Labels:          labels,
		SourceDateEpoch: sourceDateEpoch,
	}, nil
}

func validateBuildPushInput(in BuildPushOCIImageInput) error {
	if err := validateBuildPushSources(in); err != nil {
		return err
	}

	return validateBuildPushRegistry(in)
}

// validateBuildPushSources checks the tag and Containerfile inputs.
func validateBuildPushSources(in BuildPushOCIImageInput) error {
	if !domaincontainer.ValidOCITagComponent(in.Tag) {
		return fmt.Errorf("invalid tag: %s: %w", in.Tag, errs.ErrUsage)
	}

	if in.Containerfile == "" {
		return fmt.Errorf("containerfile is required: %w", errs.ErrUsage)
	}

	info, err := os.Stat(in.Containerfile)
	if err != nil || info.IsDir() {
		return fmt.Errorf("containerfile not found: %s: %w", in.Containerfile, errs.ErrMissingInput)
	}

	return nil
}

// validateBuildPushRegistry checks TLS, auth-file, and registry target inputs.
func validateBuildPushRegistry(in BuildPushOCIImageInput) error {
	if in.Image != "" && !domaincontainer.ValidRepositoryName(in.Image) {
		return fmt.Errorf("build image must be a canonical tag-free repository: %w", errs.ErrUsage)
	}

	switch in.TLSVerify {
	case tlsVerifyTrue, tlsVerifyFalse:
	default:
		return fmt.Errorf("tls-verify must be 'true' or 'false', got %q: %w", in.TLSVerify, errs.ErrUsage)
	}

	if in.AuthFile != "" {
		info, err := os.Stat(in.AuthFile)
		if err != nil || info.IsDir() {
			return fmt.Errorf("auth-file not found: %s: %w", in.AuthFile, errs.ErrMissingInput)
		}
	}

	if in.ServerURL == "" || in.Repository == "" {
		return fmt.Errorf("server-url and repository are required: %w", errs.ErrUsage)
	}

	return nil
}

func parseBuildPushBuilds(raw string) ([]domaincontainer.BuildPushPlatformBuild, error) {
	var builds []domaincontainer.BuildPushPlatformBuild
	if err := json.Unmarshal([]byte(raw), &builds); err != nil {
		return nil, fmt.Errorf("parse builds JSON: %w: %w", err, errs.ErrInvalidConfig)
	}

	if len(builds) == 0 {
		return nil, fmt.Errorf("builds must be a non-empty JSON array: %w", errs.ErrUsage)
	}

	for _, build := range builds {
		switch {
		case build.Platform == "":
			return nil, fmt.Errorf("build platform is required: %w", errs.ErrUsage)
		case !strings.HasPrefix(build.Platform, "linux/"):
			return nil, fmt.Errorf("unsupported platform: %s: %w", build.Platform, errs.ErrUsage)
		}
	}

	return builds, nil
}

func buildPushCreated(epoch string) (string, error) {
	seconds, err := strconv.ParseInt(strings.TrimSpace(epoch), 10, 64)
	if err != nil {
		return "", fmt.Errorf("git commit timestamp must be unix seconds, got %q: %w", epoch, errs.ErrInvalidConfig)
	}

	return time.Unix(seconds, 0).UTC().Format("2006-01-02T15:04:05Z"), nil
}

func defaultBuildPushImage(serverURL, repository string) (string, error) {
	host, err := domaincontainer.RegistryHost(serverURL)
	if err != nil {
		return "", fmt.Errorf("derive build image registry: %w", err)
	}

	return domaincontainer.ResolveImageName(domaincontainer.ResolveImageNameInput{Registry: host, Repository: repository})
}

func defaultBuildPushString(value, fallback string) string {
	if value == "" {
		return fallback
	}

	return value
}
