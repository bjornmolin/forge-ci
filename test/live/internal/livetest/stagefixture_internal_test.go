// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/stretchr/testify/require"
)

type stageFixtureSigner struct{ signs, attests int }

func (s *stageFixtureSigner) SignImage(context.Context, domaincontainer.ImageSignRequest, io.Writer) error {
	s.signs++

	return nil
}
func (s *stageFixtureSigner) AttestImage(_ context.Context, in domaincontainer.ImageAttestRequest, _ io.Writer) error {
	body, err := os.ReadFile(in.PredicatePath)
	if err != nil {
		return err
	}

	if !json.Valid(body) {
		return errors.New("invalid attestation JSON")
	}

	s.attests++

	return nil
}

type stageFixtureRegistry map[string]string

func (r stageFixtureRegistry) ResolveDigest(_ context.Context, ref string) (string, error) {
	if digest, ok := r[ref]; ok {
		return digest, nil
	}

	return "", fmt.Errorf("unexpected fixture reference %s", ref)
}
func (stageFixtureRegistry) Manifest(context.Context, string) ([]byte, error) {
	return nil, errors.New("unexpected manifest read")
}

type stageFixtureSyft struct{}

func (stageFixtureSyft) Generate(context.Context, string, map[string]string, io.Writer) error {
	return errors.New("pinned fixture must not regenerate SBOM")
}

func TestStageFixtureCombinedSigningAdmission(t *testing.T) {
	// One workspace also proves release generations cannot alias evidence.
	root := t.TempDir()
	t.Chdir(root)

	const repo = "registry.invalid/forgeci/fci-stage-source"

	paths, pins := map[string]bool{}, map[string]bool{}

	for _, version := range []string{"v0.0.1", "v0.0.2"} {
		t.Run(version, func(t *testing.T) {
			entries := make([]imageledger.Entry, 0, 2)

			registry := stageFixtureRegistry{}

			for i, suffix := range []string{"go", "rust"} {
				digest := "sha256:" + strings.Repeat(strconv.Itoa(i+1), 64)
				entry := StageFixtureEntry(t, root, repo, version, suffix, digest)
				entries = append(entries, entry)
				registry[entry.Ref], registry[entry.CandidateTag] = digest, digest
			}

			envelope := filepath.Join(root, "provenance.json")
			require.NoError(t, os.WriteFile(envelope, []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[],"predicateType":"https://slsa.dev/provenance/v1","predicate":{"buildDefinition":{"buildType":"https://fixture.invalid/build","externalParameters":{},"internalParameters":{},"resolvedDependencies":[]},"runDetails":{"builder":{"id":"fixture"},"metadata":{}}}}`), 0600))
			input := appcontainer.SignLedgerImagesInput{Entries: entries, ReleaseTag: version,
				PredicateEnvelopePath: envelope, Method: release.SignMethodKMS, KeyRef: "env://FIXTURE_KEY",
				ExpectedImageRepository: repo, SBOMPathPattern: StageFixtureSBOMPattern(version)}
			signer := &stageFixtureSigner{}
			// One real aggregate signing call: production admission, evidence pins
			// and preparation run before fake registry publication adapters.
			require.NoError(t, appcontainer.SignLedgerImages(t.Context(), signer, stageFixtureSyft{}, registry, io.Discard, io.Discard, input))
			require.Equal(t, 2, signer.signs)
			require.Equal(t, 4, signer.attests)

			for _, entry := range entries {
				require.Equal(t, "image-sbom-stage-"+version+"-"+entry.Role+".cyclonedx.json", entry.SBOM)
				require.Equal(t, entry, StageFixtureEntry(t, root, repo, version, entry.Role, entry.Digest), "fixture evidence must be deterministic")
				body, err := os.ReadFile(filepath.Join(root, entry.SBOM))
				require.NoError(t, err)

				var document struct {
					Metadata struct {
						Component struct {
							Name    string `json:"name"`
							Version string `json:"version"`
						} `json:"component"`
					} `json:"metadata"`
				}
				require.NoError(t, json.Unmarshal(body, &document))
				require.Equal(t, repo+"/"+entry.Role, document.Metadata.Component.Name)
				require.Equal(t, version, document.Metadata.Component.Version)
				require.False(t, paths[entry.SBOM], "aliased path %s", entry.SBOM)
				require.False(t, pins[entry.SBOMSHA256], "aliased content for %s", entry.SBOM)
				paths[entry.SBOM], pins[entry.SBOMSHA256] = true, true
			}
			// Recreate the original defect and ensure the product guard remains
			// effective before any publication, not just in a fixture-only check.
			input.Entries[1].SBOM = input.Entries[0].SBOM
			input.Entries[1].SBOMSHA256 = input.Entries[0].SBOMSHA256
			signer = &stageFixtureSigner{}
			err := appcontainer.SignLedgerImages(t.Context(), signer, stageFixtureSyft{}, registry, io.Discard, io.Discard, input)
			require.ErrorContains(t, err, "ledger entries share an SBOM output path")
			require.Zero(t, signer.signs)
			require.Zero(t, signer.attests)
		})
	}
}
