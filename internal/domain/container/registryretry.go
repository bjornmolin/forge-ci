// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import "time"

// Registry transport retries tolerate transient base-image resolver failures:
// five more attempts 15 seconds apart, 75 seconds in all. Buildah uses the
// count and delay for the pulls it judges worth retrying, and the engine runs
// a Buildah build again with the same budget when Buildah gave up on a
// registry it could not reach; kaniko uses the count with exponential
// backoff. Neither retries a single build step.
const (
	RegistryRetries    = 5
	RegistryRetryDelay = 15 * time.Second
)
