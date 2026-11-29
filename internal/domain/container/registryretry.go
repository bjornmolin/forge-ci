// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

// Registry transport retries tolerate transient base-image resolver failures.
// Buildah uses the count and delay; kaniko uses the count with exponential
// backoff. Neither retries a build step.
const (
	RegistryRetries    = 5
	RegistryRetryDelay = "15s"
)
