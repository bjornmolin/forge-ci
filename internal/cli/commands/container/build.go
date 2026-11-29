// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	"github.com/diggsweden/forge-ci/internal/adapters/trivy"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/cli/planfile"
	"github.com/diggsweden/forge-ci/internal/cli/regflags"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/security"
)

// planScopeBuild is the plan-file scope of `container build`: the
// $FORGE_CI_PLAN JSON object under this key feeds the build flags
// (flag > plan > env > default).
const planScopeBuild = "container build"

func buildCmd() *cli.Command {
	return &cli.Command{
		Name:  "build",
		Usage: "build a single native-platform container image with buildah or kaniko, optionally pushing it by digest",
		Description: `Builds ONE native-platform image (the multi-arch index is assembled separately
by ` + "`container manifest merge`" + `) and, in push-by-digest mode, emits the pushed
digest for that merge. In push-by-digest and oci modes the exported layout is
scanned before publication; findings at or above --scan-severity with a fix,
and unfixed CRITICAL ones .trivyignore.yaml does not approve, stop it.
Authentication uses --auth-file when supplied, otherwise the shared config written by
` + "`container login`" + `; secrets are read from caller-owned private files
and mounted via ` + "`RUN --mount=type=secret`" + `;
the layer cache is a registry repo. Every flag may also be fed from the
$FORGE_CI_PLAN plan file under the "container build" scope
(flag > plan > env > default).

MODES (--mode):
   push-by-digest  build + push, emit the digest (no tag of its own) — publish-container
   load            build into local storage under --image-ref, for smoke tests — self-runtime
   local           export a stage's filesystem to --output-dir — binary extraction
   oci             retain a fresh OCI --output-dir for a dependent publication job

EXAMPLES:
   # Build a single platform and push by digest (the publish-container path)
   forge-ci container build --file Containerfile --platform linux/amd64 \
     --mode push-by-digest --image-ref ghcr.io/owner/app

   # Build into local storage for a smoke test
   forge-ci container build --mode load --image-ref app:test

   # Build, scan the exported layout, then push it by digest
   forge-ci container build --mode push-by-digest --image-ref ghcr.io/owner/app \
     --platform linux/amd64 --scan-severity HIGH`,
		Flags:  append(append(buildImageFlags(), scanFlags()...), imageBuilderFlags()...),
		Action: runBuild,
	}
}

// runBuild builds one platform and, in the publishing modes, scans it before publication.
func runBuild(ctx context.Context, cmd *cli.Command) error {
	buildInput, err := buildImageInputFromCmd(cmd)
	if err != nil {
		return err
	}

	builder, err := imageBuilderFromCmd(cmd)
	if err != nil {
		return err
	}

	return deps.FromCmd(ctx, cmd, func(dep *deps.Deps) error {
		_, err := appcontainer.BuildAndScan(ctx, builder, ociregistry.WithAuthFile(buildInput.AuthFile), trivy.New(), dep.OutputSink, os.Stderr, os.Stderr, deps.Annotator(cmd),
			appcontainer.BuildAndScanInput{
				Build:        buildInput,
				ScanSeverity: cmd.String("scan-severity"),
				TrivyVersion: cmd.String("trivy-version"),
				DeferScan:    cmd.Bool("defer-scan"),
			})

		return err
	})
}

// scanFlags returns the in-process scan flags of `container build`.
func scanFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "scan-severity", Value: security.DefaultContainerBlockSeverity, Sources: planfile.Vars(planScopeBuild, "scan-severity", "SCAN_SEVERITY"), Usage: "blocking threshold for fixable findings (a level or comma-list whose lowest entry counts); the scan always reports down to HIGH"},
		&cli.StringFlag{Name: "trivy-version", Sources: planfile.Vars(planScopeBuild, "trivy-version", "TRIVY_VERSION"), Usage: "version embedded in the GitLab container-scanning report"},
		&cli.BoolFlag{Name: "defer-scan", Sources: planfile.Vars(planScopeBuild, "defer-scan", "BUILD_DEFER_SCAN"), Usage: "oci mode only: export the layout unscanned for the publication-gating layout scan (security scan container --oci-layout), which runs where Trivy is baked in"},
	}
}

// buildImageFlags returns the core build flags of `container build`.
// A fresh slice each call so callers can append safely.
func buildImageFlags() []cli.Flag {
	return []cli.Flag{
		regflags.AuthFile(regflags.AuthFileOpts{PlanScope: planScopeBuild, Usage: "explicit registry auth file shared by base/cache reads and publication"}),
		&cli.StringFlag{Name: flagContext, Value: ".", Sources: planfile.Vars(planScopeBuild, "context", "BUILD_CONTEXT"), Usage: "build context directory"},
		&cli.StringFlag{Name: flagFile, Sources: planfile.Vars(planScopeBuild, "file", "CONTAINER_FILE"), Usage: "path to the Containerfile/Dockerfile"},
		&cli.StringFlag{Name: "target", Sources: planfile.Vars(planScopeBuild, "target", "BUILD_TARGET"), Usage: "multi-stage target stage to build"},
		&cli.StringFlag{Name: flagPlatform, Sources: planfile.Vars(planScopeBuild, "platform", "BUILD_PLATFORM"), Usage: "single target platform, e.g. linux/arm64; must be the host's architecture (built natively, never emulated)"},
		&cli.StringFlag{Name: "build-args", Sources: planfile.Vars(planScopeBuild, "build-args", "BUILD_ARGS"), Usage: "newline-separated KEY=VALUE build args"},
		&cli.StringFlag{Name: "secrets", Sources: planfile.Vars(planScopeBuild, "secrets", "BUILD_SECRETS"), Usage: "JSON array or newline-separated id=NAME,src=PATH mounts of caller-owned private secret files"},
		&cli.StringFlag{Name: "labels", Sources: planfile.Vars(planScopeBuild, "labels", "LABELS"), Usage: "newline-separated key=value OCI labels (the labels output of \"container metadata\")"},
		&cli.StringFlag{Name: "source-date-epoch", Sources: planfile.Vars(planScopeBuild, "source-date-epoch", "SOURCE_DATE_EPOCH"), Usage: "unix seconds; clamps image/layer timestamps for reproducible digests"},
		&cli.StringFlag{Name: "cache-repo", Sources: planfile.Vars(planScopeBuild, "cache-repo", "BUILD_CACHE_REPO"), Usage: "dedicated registry repo for the layer cache (e.g. ghcr.io/owner/buildcache). Empty disables caching. Imported best-effort; --cache-push also exports."},
		&cli.BoolFlag{Name: "cache-push", Sources: planfile.Vars(planScopeBuild, "cache-push", "BUILD_CACHE_PUSH"), Usage: "also export the layer cache on trusted builds; disabled in push-by-digest and oci modes, where the scan gates publication"},
		&cli.StringFlag{Name: "mode", Required: true, Sources: planfile.Vars(planScopeBuild, "mode", "BUILD_MODE"), Usage: "output mode: push-by-digest | load | local | oci (never exports registry cache)"},
		&cli.StringFlag{Name: flagImageRef, Sources: planfile.Vars(planScopeBuild, flagImageRef, "IMAGE_REF"), Usage: "push target (push-by-digest) or local tag (load)"},
		&cli.StringFlag{Name: flagOutputDir, Sources: planfile.Vars(planScopeBuild, flagOutputDir, "OUTPUT_DIR"), Usage: "destination for local export, or a fresh directory for oci mode"},
		&cli.StringFlag{Name: "digest-key", Value: flagDigest, Sources: planfile.Vars(planScopeBuild, "digest-key", "DIGEST_KEY"), Usage: "OutputSink key for the pushed digest (push-by-digest mode)"},
	}
}

func buildImageInputFromCmd(cmd *cli.Command) (appcontainer.BuildImageInput, error) {
	secrets, err := splitSecretSpecs(cmd.String("secrets"))
	if err != nil {
		return appcontainer.BuildImageInput{}, err
	}

	return appcontainer.BuildImageInput{
		AuthFile:        cmd.String(regflags.FlagAuthFile),
		Context:         cmd.String(flagContext),
		Containerfile:   cmd.String(flagFile),
		Target:          cmd.String("target"),
		Platform:        cmd.String(flagPlatform),
		HostArch:        runtime.GOARCH,
		BuildArgs:       splitLines(cmd.String("build-args")),
		Secrets:         secrets,
		Labels:          splitLines(cmd.String("labels")),
		SourceDateEpoch: cmd.String("source-date-epoch"),
		CacheRepo:       cmd.String("cache-repo"),
		CachePush:       cmd.Bool("cache-push"),
		Mode:            domaincontainer.BuildOutputMode(cmd.String("mode")),
		ImageRef:        cmd.String("image-ref"),
		OutputDir:       cmd.String(flagOutputDir),
		DigestKey:       cmd.String("digest-key"),
	}, nil
}

func splitSecretSpecs(value string) ([]string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil, nil
	}

	if !strings.HasPrefix(trimmed, "[") {
		return splitLines(value), nil
	}

	var specs []string
	if err := json.Unmarshal([]byte(trimmed), &specs); err != nil {
		return nil, fmt.Errorf("parse --secrets JSON array: %w: %w", err, errs.ErrMalformedInput)
	}

	for _, spec := range specs {
		if strings.TrimSpace(spec) == "" || strings.ContainsAny(spec, "\r\n") {
			return nil, fmt.Errorf("parse --secrets JSON array: entries must be non-empty single-line values: %w", errs.ErrValidation)
		}
	}

	return specs, nil
}

// splitLines splits a multiline flag value into trimmed, non-empty lines.
// Build args, secrets, and labels are newline-separated (NOT comma — a secret
// is "id=NAME,src=PATH", which contains a comma).
func splitLines(s string) []string {
	var out []string

	for line := range strings.SplitSeq(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}

	return out
}
