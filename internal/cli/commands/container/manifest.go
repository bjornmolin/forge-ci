// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/cli/regflags"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
)

// manifestGroup wires `forge-ci container manifest <verb>` —
// container manifest-list operations: merge per-platform digests
// into a single manifest, or inspect an existing one.
func manifestGroup() *cli.Command {
	return &cli.Command{
		Name:  "manifest",
		Usage: "inspect, digest, merge, and tag container manifests",
		Commands: []*cli.Command{
			manifestDigestCmd(),
			manifestMergeCmd(),
			manifestInspectCmd(),
			manifestTagCmd(),
		},
	}
}

func manifestTagCmd() *cli.Command {
	return &cli.Command{
		Name:  flagTag,
		Usage: "expose an immutable manifest digest at validated repository tags",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: flagImageRef, Required: true, Sources: cli.EnvVars("IMAGE_REF"), Usage: "immutable image@sha256:digest reference"},
			&cli.StringFlag{Name: flagTags, Required: true, Sources: cli.EnvVars("TAGS"), Usage: "newline-separated fully qualified destination tags"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return appcontainer.TagManifest(ctx, ociregistry.New(), cmd.String(flagImageRef), cmd.String(flagTags))
		},
	}
}

func manifestDigestCmd() *cli.Command {
	return &cli.Command{
		Name:  flagDigest,
		Usage: "print the registry-served raw manifest digest and optionally verify a digestfile",
		Description: `Fetches the raw manifest for --ref, computes its sha256 digest,
optionally verifies a Buildah --digestfile value against it, emits digest/ref
outputs, and prints the verified digest to stdout. This works for single image
manifests and multi-platform indexes alike.`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: flagRef, Required: true, Sources: cli.EnvVars("IMAGE_REF", "MANIFEST_REF"), Usage: "registry image ref whose raw manifest digest should be computed"},
			&cli.StringFlag{Name: "digest-file", Sources: cli.EnvVars("MANIFEST_DIGEST_FILE"), Usage: "optional Buildah digestfile to verify against the registry digest; a named file that cannot be read or holds no digest fails the command"},
			regflags.AuthFile(regflags.AuthFileOpts{Usage: "registry auth file for registry digest verification"}),
			&cli.BoolFlag{Name: flagAnonymous, Usage: "read without credentials; do not consult auth-file, ambient logins or credential helpers"},
			&cli.IntFlag{Name: flagRetryAttempts, Value: appcontainer.DefaultBuildPushRetryAttempts, Sources: cli.EnvVars("MANIFEST_DIGEST_RETRY_ATTEMPTS"), Usage: "registry digest read attempts"},
			&cli.IntFlag{Name: flagRetryDelaySeconds, Value: int(appcontainer.DefaultBuildPushRetryDelay / time.Second), Sources: cli.EnvVars("MANIFEST_DIGEST_RETRY_DELAY_SECONDS"), Usage: "base delay between registry digest read attempts"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(dep *deps.Deps) error {
				registry := ociregistry.WithAuthFile(cmd.String(flagAuthFile))
				if cmd.Bool(flagAnonymous) {
					registry = ociregistry.NewAnonymous()
				}

				result, err := appcontainer.ResolvePushedManifestDigest(ctx, registry, dep.OutputSink, os.Stderr, appcontainer.PushedManifestDigestInput{
					Ref:           cmd.String(flagRef),
					DigestFile:    cmd.String("digest-file"),
					RetryAttempts: cmd.Int(flagRetryAttempts),
					RetryDelay:    time.Duration(cmd.Int(flagRetryDelaySeconds)) * time.Second,
				})
				if err != nil {
					return err
				}

				_, _ = fmt.Fprintln(os.Stdout, result.Digest)

				return nil
			})
		},
	}
}

func manifestMergeCmd() *cli.Command {
	return &cli.Command{
		Name:  "merge",
		Usage: "create a manifest list from digest marker files and tags",
		Description: `EXAMPLE:
   # Assemble a multi-arch index from per-arch digest markers and apply tags
   forge-ci container manifest merge --image-name ghcr.io/owner/app \
     --tags "v1.2.3" --digests-dir /tmp/digests`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: flagImageName, Sources: cli.EnvVars("IMAGE_NAME"), Usage: "base image name (without tag) the manifest list points to"},
			&cli.StringFlag{Name: flagTags, Sources: cli.EnvVars("TAGS"), Usage: "newline-separated tags to publish for the manifest list"},
			&cli.StringFlag{Name: "digests-dir", Value: domaincontainer.DefaultDigestsDir, Sources: cli.EnvVars("DIGESTS_DIR"), Usage: "directory holding the per-arch digest marker files"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return appcontainer.MergeManifest(ctx, ociregistry.New(), os.Stderr, appcontainer.MergeManifestInput{
				ImageName:  cmd.String(flagImageName),
				Tags:       cmd.String(flagTags),
				DigestsDir: cmd.String("digests-dir"),
			})
		},
	}
}

func manifestInspectCmd() *cli.Command {
	return &cli.Command{
		Name:  "inspect",
		Usage: "inspect a pushed manifest list and emit image/digest outputs",
		Description: `EXAMPLE:
   forge-ci container manifest inspect --image-ref ghcr.io/owner/app:v1.2.3`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: flagImageRef, Sources: cli.EnvVars("IMAGE_REF"), Usage: "fully-qualified image reference (registry/owner/name:tag) to inspect"},
			&cli.StringFlag{Name: flagTags, Sources: cli.EnvVars("TAGS"), Usage: "newline-separated tags whose digest output is emitted to the sink"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(d *deps.Deps) error {
				_, err := appcontainer.InspectManifest(ctx, ociregistry.New(), d.OutputSink, os.Stderr, appcontainer.InspectManifestInput{
					Image: cmd.String("image-ref"),
					Tags:  cmd.String(flagTags),
				})

				return err
			})
		},
	}
}
