// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	domainsbom "github.com/diggsweden/forge-ci/internal/domain/sbom"
	"github.com/stretchr/testify/require"
)

type runtimeLedgerRegistry struct{ *fakeSignerImageTool }

func (r runtimeLedgerRegistry) ResolveDigest(context.Context, string) (string, error) {
	return manifestTestDigest(r.raw), nil
}

func TestRuntimeSharedLedgerSigningRequiresExactRetainedEvidence(t *testing.T) {
	for _, bad := range []string{"", "missing ledger", "foreign candidate", "changed inventory"} {
		t.Run(bad, func(t *testing.T) {
			in, registry := runtimeSigningFixture(t)
			ref := in.Manifest.ImageRepository + "@" + manifestTestDigest(registry.raw)

			parts := make([]domainsbom.IndexBOMPart, 0, len(in.Manifest.Archs))

			for i, arch := range in.Manifest.Archs {
				name := "sbom-" + arch + ".json"
				body, err := os.ReadFile(name)
				require.NoError(t, err)

				parts = append(parts, domainsbom.IndexBOMPart{Platform: "linux/" + arch, ImageRef: in.Manifest.ImageRepository + "@sha256:" + strings.Repeat(strconv.Itoa(i+1), 64), Name: name, SHA256: fmt.Sprintf("%x", sha256.Sum256(body)), Document: body})
			}

			bom, err := domainsbom.ComposeIndexBOM(ref, registry.raw, parts)
			require.NoError(t, err)

			path := imageledger.ReleaseImageSBOMPath("", in.Manifest.Name, "v1.2.3", in.Manifest.SourceSHA)
			require.NoError(t, os.WriteFile(filepath.Base(path), bom, 0o600))

			entry := imageledger.Entry{Role: in.Manifest.Name, ImageKind: imageledger.ImageKindRelease, Ref: ref, Digest: manifestTestDigest(registry.raw), SBOM: path, SBOMSHA256: fmt.Sprintf("%x", sha256.Sum256(bom)), FinalTag: in.Manifest.ImageRepository + ":v1.2.3", CandidateTag: in.Manifest.ImageRepository + ":" + in.Manifest.TagName}
			if bad == "foreign candidate" {
				entry.CandidateTag = in.Manifest.ImageRepository + ":staging-other"
			}

			body, err := json.Marshal([]imageledger.Entry{entry})
			require.NoError(t, err)

			if bad != "missing ledger" {
				require.NoError(t, os.WriteFile("release-images.json", body, 0o600))
			} else {
				require.NoError(t, os.Remove("release-images.json"))
			}

			if bad == "changed inventory" {
				require.NoError(t, os.WriteFile(filepath.Base(path), []byte(`{}`), 0o600))
			}

			signer := &recordingImageSigner{}

			err = appcontainer.SignRuntimeLedgerPublication(t.Context(), signer, runtimeLedgerRegistry{registry}, io.Discard, in)
			if bad != "" {
				require.Error(t, err)
				require.Empty(t, signer.signs)
				require.Empty(t, signer.attests)

				return
			}

			require.NoError(t, err)
			require.Len(t, signer.signs, 1)
			require.True(t, signer.signs[0].Recursive)
			require.Len(t, signer.attests, 4, "index inventory, both native inventories, and provenance")
			require.Contains(t, string(signer.attests[3].predicate), in.Manifest.SourceSHA)
			require.Empty(t, registry.mergeTags)
		})
	}
}
