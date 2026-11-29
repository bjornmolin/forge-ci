// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"fmt"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// AdmitBuildCacheRepository checks access before consumer execution. The caller
// must supply an anonymous registry adapter: cache read credentials are not a
// build capability. A private/unavailable cache is an error, not an uncached
// fallback. This probes access, not a promise that a matching layer exists.
func AdmitBuildCacheRepository(ctx context.Context, anonymous provider.ContainerPackageLister, repository string) error {
	if repository == "" {
		return nil
	}

	if !domaincontainer.ValidRepositoryName(repository) || anonymous == nil {
		return fmt.Errorf("cache-repo requires an explicit repository and anonymous reader: %w", errs.ErrUsage)
	}

	if _, err := anonymous.ListContainerPackageVersions(ctx, "", repository); err != nil {
		return fmt.Errorf("cache-repo must be anonymously readable before build; private caches require authenticated materialization outside consumer execution: %w", err)
	}

	return nil
}
