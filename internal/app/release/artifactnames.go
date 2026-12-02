// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release

import (
	"context"
	"fmt"
	"io"

	"github.com/diggsweden/forge-ci/internal/domain/ci"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/diggsweden/forge-ci/internal/domain/version"
)

// ResolveMetadataInput drives `release resolve metadata`.
type ResolveMetadataInput struct {
	Version      string
	Repository   string
	ArtifactName string
}

// ResolveMetadata writes version / version-no-v / project-name to the
// OutputSink. Surfaces a stderr line for the project-name resolution
// path.
func ResolveMetadata(ctx context.Context, sink ci.OutputSink, stderr io.Writer, in ResolveMetadataInput) error {
	if in.Version == "" {
		return fmt.Errorf("version is required: pass --version <ver> or set $VERSION: %w", errs.ErrUsage)
	}

	if in.Repository == "" {
		return fmt.Errorf("repository is required: pass --repository <owner/repo> or set $REPOSITORY: %w", errs.ErrUsage)
	}

	projectName := release.ProjectNameFromRepo(in.ArtifactName, in.Repository)
	if in.ArtifactName != "" {
		_, _ = fmt.Fprintf(stderr, "Using artifact name: %s\n", projectName)
	} else {
		_, _ = fmt.Fprintf(stderr, "Using repository name: %s\n", projectName)
	}

	if err := sink.Set(ctx, "version", in.Version); err != nil {
		return err
	}

	if err := sink.Set(ctx, "version-no-v", version.StripVPrefix(in.Version)); err != nil {
		return err
	}

	return sink.Set(ctx, "project-name", projectName)
}
