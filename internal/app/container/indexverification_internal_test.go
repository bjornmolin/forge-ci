// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type retainedIndexRegistry []byte

func (r retainedIndexRegistry) Manifest(context.Context, string) ([]byte, error) { return r, nil }

func TestSharedIndexVerificationRejectsTagsSubstitutionAndForeignRepository(t *testing.T) {
	raw := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"digest":"sha256:%s","platform":{"os":"linux","architecture":"amd64"}}]}`, strings.Repeat("1", 64)))
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(raw))
	derived := signerImageManifestDerived{}
	derived.ImageRepository = "registry.example/org/app"
	derived.Archs = []string{"amd64"}

	derived.Digests = []string{strings.Repeat("1", 64)}
	for _, ref := range []string{derived.ImageRepository + ":latest", derived.ImageRepository + "@sha256:" + strings.Repeat("0", 64), "registry.example/foreign/app@" + digest} {
		_, err := verifyIndexContent(t.Context(), retainedIndexRegistry(raw), ref, derived)
		require.Error(t, err)
	}

	got, err := verifyIndexContent(t.Context(), retainedIndexRegistry(raw), derived.ImageRepository+"@"+digest, derived)
	require.NoError(t, err)
	require.Equal(t, raw, got)

	derived.Archs = []string{"arm64"}
	_, err = verifyIndexContent(t.Context(), retainedIndexRegistry(raw), derived.ImageRepository+"@"+digest, derived)
	require.Error(t, err)
}
