// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/stretchr/testify/require"
)

func TestPublishReleaseImages_LastImageConversionFailurePublishesNothing(t *testing.T) {
	for _, report := range []string{"trivy-results-worker-amd64.sarif", "gl-container-scanning.json"} {
		t.Run(report, func(t *testing.T) {
			fixture := newReleaseImagesPublishFixture(t)
			gate := fixture.in.Gate
			fixture.in.Gate = func(ctx context.Context, layout, platform, severity string) error {
				// At its last platform the first image has completed conversion.
				// Block only the later image's report output, without replacing
				// either real converter. The GitLab report is the publication's
				// one, which the first image has written.
				if platform == "linux/arm64" {
					require.NoError(t, os.RemoveAll(filepath.Join(fixture.in.OutputDir, report)))
					require.NoError(t, os.MkdirAll(filepath.Join(fixture.in.OutputDir, report), 0o700))
				}

				return gate(ctx, layout, platform, severity)
			}
			err := fixture.publish(t)
			require.Error(t, err)
			require.ErrorContains(t, err, "release image worker")
			require.ErrorContains(t, err, "scan report path must be a nonlinked regular file")
			require.Equal(t, []string{"linux/amd64", "linux/arm64"}, *fixture.gated)
			require.FileExists(t, filepath.Join(fixture.in.OutputDir, "trivy-results-worker-amd64.json"))

			if strings.HasPrefix(report, "gl-") {
				require.FileExists(t, filepath.Join(fixture.in.OutputDir, "trivy-results-worker-amd64.sarif"))
			}

			require.Zero(t, fixture.writes.Load())
			require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, appcontainer.ReleaseImagesLedgerName))
		})
	}
}

type failingRequestedSigner struct {
	calls []string
	fail  string
	err   error
}

func (s *failingRequestedSigner) SignImage(_ context.Context, in domaincontainer.ImageSignRequest, _ io.Writer) error {
	return s.attempt("sign " + in.ImageRef)
}

func (s *failingRequestedSigner) AttestImage(_ context.Context, in domaincontainer.ImageAttestRequest, _ io.Writer) error {
	return s.attempt(in.PredicateType + " " + in.ImageRef)
}

func (s *failingRequestedSigner) attempt(call string) error {
	s.calls = append(s.calls, call)
	if call == s.fail {
		return s.err
	}

	return nil
}

func TestSignLedgerImages_RequestedFailuresStopAtFailedPublication(t *testing.T) {
	for _, failure := range []string{"signature", "index SBOM", "second child", "provenance", "second entry"} {
		t.Run(failure, func(t *testing.T) {
			t.Chdir(t.TempDir())
			entry, _, resolver := indexLedgerEntry(t)
			second := entry
			second.Role, second.Flavor = "worker", ""
			second.CandidateTag = "forge.example/examplescope/myapp:staging-v1.2.3-worker"
			second.FinalTag = "forge.example/examplescope/myapp:v1.2.3-worker"
			second.MovingTags = []string{"forge.example/examplescope/myapp:worker"}
			second.SBOM = "dist/image-sbom-worker.cyclonedx.json"
			pinLedgerSBOM(t, &second)
			resolver.fakeLedgerResolver[second.CandidateTag] = second.Digest
			ref := entry.CandidateTag + "@" + entry.Digest
			bom := string(domaincontainer.PredicateTypeCycloneDX) + " "
			sequence := []string{
				"sign " + ref, bom + ref,
				bom + "forge.example/examplescope/myapp@sha256:" + strings.Repeat("1", 64),
				bom + "forge.example/examplescope/myapp@sha256:" + strings.Repeat("2", 64),
				string(domaincontainer.PredicateTypeSLSAProvenance1) + " " + ref,
				"sign " + second.CandidateTag + "@" + second.Digest,
			}
			index := map[string]int{"signature": 0, "index SBOM": 1, "second child": 3, "provenance": 4, "second entry": 5}[failure]
			fault := errors.New("requested signing failed")
			signer := &failingRequestedSigner{fail: sequence[index], err: fault}
			in := signInput(t, entry)
			in.Entries = []imageledger.Entry{entry, second}

			var out bytes.Buffer

			err := appcontainer.SignLedgerImages(t.Context(), signer, &fakeLedgerSyft{}, resolver, &out, io.Discard, in)
			require.ErrorIs(t, err, fault)
			require.Equal(t, sequence[:index+1], signer.calls, "no later attestations or entries after a requested failure")
			require.NotContains(t, out.String(), "worker signed (")

			if failure != "second entry" {
				require.NotContains(t, out.String(), "signed (")
			} else {
				require.Equal(t, 1, strings.Count(out.String(), "signed ("), "only the completed first entry may report success")
			}
		})
	}
}
