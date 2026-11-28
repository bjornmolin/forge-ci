// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/domain/ci"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

// EmitRuntimeImagesPlan exposes the shared native plan as forge-native matrices.
// It reads policy only; no credentials, registry calls or candidate execution.
func EmitRuntimeImagesPlan(ctx context.Context, sink ci.OutputSink, policy, output string) error {
	if output == "" {
		return fmt.Errorf("runtime planning requires --output for native build/publish jobs: %w", errs.ErrUsage)
	}

	body, err := cliio.ReadRegularFile(policy)
	if err != nil {
		return err
	}

	var input pipeline.RuntimeImagesInput
	if err := decodeRuntimeJSON(body, &input); err != nil {
		return err
	}

	plan, err := pipeline.PlanRuntimeImages(input)
	if err != nil {
		return err
	}

	body, err = json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}

	type buildRow struct {
		Target     string `json:"target"`
		Name       string `json:"name"`
		Arch       string `json:"arch"`
		Repository string `json:"repository"`
		Tag        string `json:"tag"`
	}

	builds := pipeline.Matrix[buildRow]{}

	for _, publication := range plan.Publications {
		for _, build := range publication.Plan.Builds {
			builds.Include = append(builds.Include, buildRow{publication.Target, build.Name, build.Arch, publication.Repository, publication.Tag})
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := cliio.WriteFile(output, append(body, '\n'), 0o644); err != nil {
		return err
	}

	for _, entry := range []struct {
		name  string
		value any
	}{
		{"build-matrix", builds}, {"image-matrix", pipeline.Matrix[pipeline.RuntimeImagePublication]{Include: plan.Publications}},
	} {
		body, err := json.Marshal(entry.value)
		if err != nil {
			return err
		}

		if err := sink.Set(ctx, entry.name, string(body)); err != nil {
			return err
		}
	}

	return nil
}

// WriteRuntimeNativePlan bridges the existing roster/source admission to the
// shared layout jobs. It retains the run-attempt candidate identity used by
// smoke receipts and promotion; it does not grant publication authority.
func WriteRuntimeNativePlan(ctx context.Context, in RuntimePublicationInput, output string) error {
	admitted, err := loadRuntimePublicationPlan(ctx, in)
	if err != nil {
		return err
	}

	var archs []string

	for _, build := range admitted.Builds {
		found := false
		for _, arch := range archs {
			found = found || arch == build.Arch
		}

		if !found {
			archs = append(archs, build.Arch)
		}
	}

	plan, err := pipeline.PlanRuntimeImages(pipeline.RuntimeImagesInput{
		Images: admitted.Images, Architectures: archs, Namespace: in.Namespace,
		SourceSHA: in.SourceSHA, CheckedOutSHA: in.CheckedOutSHA, RunID: in.RunID,
		Ref: in.Ref, PublicationBranch: in.PublicationBranch,
	})
	if err != nil {
		return err
	}

	body, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}

	return cliio.WriteFile(output, append(body, '\n'), 0o644)
}
