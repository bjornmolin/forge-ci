// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	appartifact "github.com/diggsweden/forge-ci/internal/app/artifact"
	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/domain/ci"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/domain/provenance"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// RuntimeSmokeLeg binds a native smoke job to candidate bytes and a source CLI pin.
type RuntimeSmokeLeg struct {
	Target   string `json:"target"`
	Arch     string `json:"arch"`
	Ref      string `json:"ref"`
	Checksum string `json:"checksum"`
}

// CollectRuntimePublication admits the complete plan and CLI pins before any
// artifact download. Shared ledger/index validation binds every candidate to
// its repository, architecture and run tag. Only a complete set
// is emitted; this operation never contacts a registry or runs candidate code.
func CollectRuntimePublication(ctx context.Context, downloader provider.RunArtifactDownloader, sink ci.OutputSink, workspace string, in RuntimePublicationInput) (retErr error) {
	plan, err := loadRuntimePublicationPlan(ctx, in)
	if err != nil {
		return err
	}

	checksums, err := runtimePlanChecksums(workspace, plan.Builds)
	if err != nil {
		return err
	}

	work, err := os.MkdirTemp(workspace, ".runtime-metadata-*")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(work)) }()

	rows := make([]RuntimeSmokeLeg, 0, len(plan.Builds))
	downloaded := map[string]bool{}

	for _, leg := range plan.Builds {
		name := "runtime-" + leg.Target
		artifactName := "runtime-evidence-" + leg.Target

		if !downloaded[artifactName] {
			if _, err := appartifact.Download(ctx, downloader, nil, nil, provider.RunArtifactDownload{
				Name: artifactName, Dir: filepath.Join(work, artifactName),
			}); err != nil {
				return err
			}

			_, refs, err := readRuntimeIndex(filepath.Join(work, artifactName), in.Namespace+"/"+leg.Name, name, in.Namespace+"/"+leg.Name+":"+plan.CandidateTag)
			if err != nil {
				return err
			}

			expected := 0

			for _, selected := range plan.Builds {
				if selected.Target == leg.Target {
					expected++
				}
			}

			if len(refs) != expected {
				return fmt.Errorf("runtime evidence architecture set differs from plan: %w", errs.ErrValidation)
			}

			downloaded[artifactName] = true
		}

		repository := in.Namespace + "/" + leg.Name

		ref, err := runtimeNativeRef(filepath.Join(work, artifactName), leg.Arch, repository, name, repository+":"+plan.CandidateTag)
		if err != nil {
			return err
		}

		rows = append(rows, RuntimeSmokeLeg{Target: leg.Target, Arch: leg.Arch, Ref: ref, Checksum: checksums[leg.Arch]})
	}

	return writeRuntimeSmokeLegs(ctx, sink, rows)
}

func runtimePlanChecksums(workspace string, builds []domaincontainer.RuntimeBuildLeg) (map[string]string, error) {
	checksums := make(map[string]string)
	for _, leg := range builds {
		if _, ok := checksums[leg.Arch]; ok {
			continue
		}

		checksum, err := runtimeCLIChecksum(workspace, leg.Arch)
		if err != nil {
			return nil, err
		}

		checksums[leg.Arch] = checksum
	}

	return checksums, nil
}

func writeRuntimeSmokeLegs(ctx context.Context, sink ci.OutputSink, rows []RuntimeSmokeLeg) error {
	// A smoke leg's row holds its target and architecture alone: Forgejo
	// appends a row's values to its job's name, where the digest-pinned ref
	// and checksum would only be noise. The job reads them from smoke-legs.
	type smokeRow struct {
		Target string `json:"target"`
		Arch   string `json:"arch"`
	}

	matrix := pipeline.Matrix[smokeRow]{Include: make([]smokeRow, 0, len(rows))}
	legs := map[string]map[string]RuntimeSmokeLeg{}

	for _, leg := range rows {
		matrix.Include = append(matrix.Include, smokeRow{Target: leg.Target, Arch: leg.Arch})

		if legs[leg.Target] == nil {
			legs[leg.Target] = map[string]RuntimeSmokeLeg{}
		}

		legs[leg.Target][leg.Arch] = leg
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	for _, output := range []struct {
		key   string
		value any
	}{{"smoke-matrix", matrix}, {"smoke-legs", legs}} {
		body, err := json.Marshal(output.value)
		if err != nil {
			return err
		}

		if err := sink.Set(ctx, output.key, string(body)); err != nil {
			return err
		}
	}

	return nil
}

func runtimeCLIChecksum(workspace, arch string) (string, error) {
	body, err := cliio.ReadRegularFile(filepath.Join(workspace, ".engine/bin/forge-ci-linux-"+arch+".sha256"))
	if err != nil {
		return "", err
	}

	subjects, err := provenance.ParseChecksums(bytes.NewReader(body))
	if err != nil {
		return "", err
	}

	if len(subjects) != 1 || subjects[0].Name != "bin/forge-ci" {
		return "", fmt.Errorf("runtime CLI checksum must name exactly bin/forge-ci: %w", errs.ErrValidation)
	}

	return subjects[0].SHA256, nil
}
