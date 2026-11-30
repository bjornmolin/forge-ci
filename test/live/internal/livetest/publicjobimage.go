// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// PublicJobImage is the public reference of a prepare's job-image=, which
// hosted GitHub runners can pull, pinned to the digest the registry serves:
// image itself when it is digest-pinned, or the digest its tag names now,
// read without a credential, the multi-arch index for a multi-arch tag. local
// is the image's digests in local storage (podman's RepoDigests): the image
// the prepare publishes to the lab must be the one the tag names, or the lab
// and GitHub would lint with different images. A local build (localhost/)
// has no public reference and gets none.
func PublicJobImage(ctx context.Context, image string, local []string) (string, error) {
	return publicJobImage(image, local, func(ref name.Reference) (*v1.Descriptor, error) {
		return remote.Head(ref, remote.WithContext(ctx))
	})
}

func publicJobImage(image string, local []string, head func(name.Reference) (*v1.Descriptor, error)) (string, error) {
	ref, err := name.ParseReference(image, name.StrictValidation)
	if err != nil {
		return "", fmt.Errorf("job image %q is not a registry reference: %w", image, errs.ErrValidation)
	}

	registry := ref.Context().RegistryStr()
	if registry == "localhost" || strings.HasPrefix(registry, "localhost:") {
		return "", nil
	}

	if _, pinned := ref.(name.Digest); pinned {
		return ref.Name(), nil
	}

	descriptor, err := head(ref)
	if err != nil {
		return "", fmt.Errorf("resolve job image %s: %w", image, err)
	}

	pinned := ref.Context().Name() + "@" + descriptor.Digest.String()
	if !slices.ContainsFunc(local, func(digest string) bool {
		// Compared as references, so docker.io and index.docker.io agree.
		held, err := name.NewDigest(digest)

		return err == nil && held.Name() == pinned
	}) {
		return "", fmt.Errorf("local storage holds another image than %s names now (%s); pull it again: podman pull %s: %w",
			image, descriptor.Digest, image, errs.ErrValidation)
	}

	return pinned, nil
}
