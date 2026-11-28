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

// EmitCustomImagesPlan admits bootstrap policy and writes its plan and CI outputs.
func EmitCustomImagesPlan(ctx context.Context, sink ci.OutputSink, policy, output string) error {
	if output == "" {
		return fmt.Errorf("custom planning requires output: %w", errs.ErrUsage)
	}

	body, err := cliio.ReadRegularFile(policy)
	if err != nil {
		return err
	}

	var input pipeline.CustomImagesInput
	if err := decodeRuntimeJSON(body, &input); err != nil {
		return err
	}

	plan, err := pipeline.PlanCustomImages(input)
	if err != nil {
		return err
	}

	body, err = json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}

	if err := cliio.WriteFile(output, append(body, '\n'), 0o644); err != nil {
		return err
	}

	return sink.Set(ctx, "image-tag", plan.Plan.Images[0].FinalTagName)
}
