// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"fmt"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/stretchr/testify/require"
	"io"
	"os"
	"testing"
)

func TestSignLedgerImagesIndependentEvidenceControls(t *testing.T) {
	for _, sign := range []bool{false, true} {
		for _, sbom := range []bool{false, true} {
			for _, slsa := range []bool{false, true} {
				t.Run(fmt.Sprintf("sign=%t/sbom=%t/slsa=%t", sign, sbom, slsa), func(t *testing.T) {
					t.Chdir(t.TempDir())
					entry, _, resolver := indexLedgerEntry(t)

					in := appcontainer.SignLedgerImagesInput{SignImage: new(sign), EnableSLSA: new(slsa), EnableAnalyzedContainerSBOM: new(sbom), Entries: []imageledger.Entry{entry}, ReleaseTag: "v1.2.3", Method: domainrelease.SignMethodKMS, KeyRef: "env://COSIGN_KEY", PredicateEnvelopePath: "absent.json"}
					if sign && slsa {
						in.PredicateEnvelopePath = writeBaseEnvelope(t)
					}

					signer, syft := &recordingImageSigner{}, &fakeLedgerSyft{}
					require.NoError(t, appcontainer.SignLedgerImages(t.Context(), signer, syft, resolver, io.Discard, io.Discard, in))

					wantSigns, wantSBOM, wantSLSA := 0, 0, 0
					if sign {
						wantSigns = 1

						if sbom {
							wantSBOM = 3
						}

						if slsa {
							wantSLSA = 1
						}
					}

					gotSBOM, gotSLSA := 0, 0

					for _, a := range signer.attests {
						switch a.input.PredicateType {
						case domaincontainer.PredicateTypeCycloneDX:
							gotSBOM++
						case domaincontainer.PredicateTypeSLSAProvenance1:
							gotSLSA++
						default:
							t.Fatal(a.input)
						}
					}

					require.Len(t, signer.signs, wantSigns)
					require.Equal(t, wantSBOM, gotSBOM)
					require.Equal(t, wantSLSA, gotSLSA)
					require.Empty(t, syft.targets)

					if sign {
						require.NoError(t, os.WriteFile(entry.SBOM, []byte(`{}`), 0o600))

						signer = &recordingImageSigner{}
						require.Error(t, appcontainer.SignLedgerImages(t.Context(), signer, syft, resolver, io.Discard, io.Discard, in))
						assertNothingPublished(t, signer)
					}
				})
			}
		}
	}
}
