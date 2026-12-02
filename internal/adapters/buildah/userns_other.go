// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build !linux

package buildah

import "context"

// userNamespacesPermitted is Linux's question; Buildah builds only there.
func userNamespacesPermitted(context.Context) (bool, error) { return true, nil }
