// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"strings"
)

// RawManifestRegistry fetches the manifest JSON served for an image reference.
type RawManifestRegistry interface {
	Manifest(ctx context.Context, ref string) ([]byte, error)
}

// ImagePublishRegistry publishes the exported bytes of one image and supplies
// their read-back.
type ImagePublishRegistry interface {
	RawManifestRegistry
	PushLayout(ctx context.Context, layoutDir, destination string) (string, error)
}

// ManifestPublishRegistry publishes a complete exported index and reads it back.
type ManifestPublishRegistry interface {
	RawManifestRegistry
	PushIndexLayout(ctx context.Context, layoutDir, destination string) (string, error)
}

func nonEmptyLines(value string) []string {
	var out []string

	for raw := range strings.SplitSeq(value, "\n") {
		line := strings.TrimSpace(raw)
		if line != "" {
			out = append(out, line)
		}
	}

	return out
}
