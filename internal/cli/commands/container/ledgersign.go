// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/cosign"
	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	"github.com/diggsweden/forge-ci/internal/adapters/syft"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
)

func ledgerEvidenceRootFlag() cli.Flag {
	return &cli.StringFlag{Name: "evidence-root", Usage: "verified canonical workspace root for producer-pinned SBOMs; ledger and provenance paths remain unchanged (no SBOM generation)"}
}

// runLedgerSign is the shared sign body for `release-images sign` and
// `base-images sign`: hand the validated ledger entries to the
// app-layer signer with the package's syft evidence adapter and stderr
// streams. The caller picks the cosign environment (ambient vs
// signer-isolated) and the digest resolver (ambient vs auth-file).
func runLedgerSign(ctx context.Context, signer *cosign.Adapter, resolver *ociregistry.Adapter, in appcontainer.SignLedgerImagesInput) error {
	return appcontainer.SignLedgerImages(ctx,
		signer,
		syft.New(),
		resolver,
		os.Stderr,
		os.Stderr,
		in)
}
