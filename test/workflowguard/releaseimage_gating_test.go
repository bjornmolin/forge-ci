// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard

import (
	"encoding/json"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Evaluate the boolean subset used by these actual workflow gates. GitHub
// implicitly adds success() unless the expression contains a status function;
// the retained hosted run demonstrates a skipped fetch ancestor makes that
// implicit status false even when the explicitly admitted build succeeds.
func releaseGate(t *testing.T, expression string, values map[string]string, ancestorSuccess, cancelled bool) bool {
	t.Helper()

	expression = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(expression, "${{"), "}}"))

	hasStatus := false
	for _, name := range []string{"success()", "failure()", "cancelled()", "always()"} {
		hasStatus = hasStatus || strings.Contains(expression, name)
	}

	if !hasStatus && !ancestorSuccess {
		return false
	}

	for key, value := range values {
		expression = strings.ReplaceAll(expression, key, value)
	}

	expression = strings.NewReplacer("cancelled()", strconv.FormatBool(cancelled), "success()", strconv.FormatBool(ancestorSuccess), "always()", "true", "'", "\"").Replace(expression)
	value, err := types.Eval(token.NewFileSet(), nil, token.NoPos, expression)
	require.NoError(t, err, expression)
	require.Equal(t, constant.Bool, value.Value.Kind())

	return constant.BoolVal(value.Value)
}

func TestReleaseImageJobsAfterOptionalFetch(t *testing.T) {
	type gateJob struct {
		If    string   `yaml:"if"`
		Needs []string `yaml:"needs"`
		Steps []struct {
			Name string            `yaml:"name"`
			If   string            `yaml:"if"`
			With map[string]string `yaml:"with"`
		} `yaml:"steps"`
	}
	// Some jobs use scalar needs; decode the three boundary jobs independently.
	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-build.yml"), &doc))
	jobs := mappingChild(doc.Content[0], "jobs")

	workflow := struct{ Jobs map[string]gateJob }{Jobs: make(map[string]gateJob)}
	for _, name := range []string{"publish", "public-sbom", "validate-only"} {
		job := workflow.Jobs[name]
		require.NoError(t, mappingChild(jobs, name).Decode(&job))
		workflow.Jobs[name] = job
	}

	for _, variant := range []string{"ordinary-defaults", "runtime-extraction", "no-sbom", "unsigned", "build-only", "prepared-inputs"} {
		t.Run(variant, func(t *testing.T) {
			// Use the shipped Go declaration with the separately reviewed runtime
			// extraction migration, then pass policy controls through the real wire reader.
			body := string(reporoot.ReadFile(t, "examples/go-service/artifacts.yml"))
			body = strings.ReplaceAll(body, "target: export-binary\n        names: [my-service]", "paths: [/usr/local/bin/my-service]")
			cfg, err := config.Parse([]byte(body))
			require.NoError(t, err)
			require.NoError(t, config.Validate(cfg))

			if variant == "no-sbom" {
				cfg.Artifacts[0].SBOMs = "none"
			}

			require.NoError(t, config.Derive(cfg))

			if variant != "runtime-extraction" {
				cfg.Containers[0].Extract = nil
			}

			cp := pipeline.NewConfigPlan(cfg)
			plan, err := pipeline.PlanReleaseImages(cp.Containers.All, pipeline.ReleaseImagesInput{ImageRepository: "ghcr.io/example/app", Repository: "example/app", ReleaseTag: "v0.2.0"})
			require.NoError(t, err)

			if variant == "unsigned" {
				plan.Images[0].SignImage = new(false)
			}

			wire, err := json.Marshal(plan)
			require.NoError(t, err)
			admitted, err := pipeline.ReadImageBuildPlan(string(wire), "ghcr.io/example/app", "v0.2.0")
			require.NoError(t, err)

			public := admitted.Images[0].AnalyzedSBOMEnabled()
			require.Equal(t, variant != "unsigned", admitted.Images[0].SigningEnabled())

			transfer, err := pipeline.NewReleasePlan(pipeline.ReleasePlanInput{ConfigPlan: cp, RefName: "v0.2.0", ReleaseSBOMs: "analyzed-container", ReleasePlatforms: "linux/amd64"})
			require.NoError(t, err)

			found := false

			for _, item := range transfer.ArtifactTransfers.Items {
				if item.Kind == "analyzed_container_sbom" {
					found = true

					require.Equal(t, "analyzed-container-sbom-{run_id}-my-service-amd64", item.NameTemplate)
					require.True(t, item.Required)
				}
			}

			require.Equal(t, public, found)

			push := variant != "build-only"

			values := map[string]string{"inputs['push-image']": strconv.FormatBool(push)}
			for _, name := range []string{"resolve-bootstrap", "plan", "build", "publish"} {
				values["needs."+name+".result"] = `"success"`
			}

			ancestorSuccess := variant == "prepared-inputs"

			for _, name := range []string{"publish", "public-sbom", "validate-only"} {
				job := workflow.Jobs[name]

				want := push
				if name == "validate-only" {
					want = !push
				}

				require.Equal(t, want, releaseGate(t, job.If, values, ancestorSuccess, false), name)
				require.False(t, releaseGate(t, job.If, values, ancestorSuccess, true), name+" cancellation")

				for _, need := range job.Needs {
					for _, status := range []string{"failure", "cancelled", "skipped"} {
						values["needs."+need+".result"] = strconv.Quote(status)
						require.False(t, releaseGate(t, job.If, values, false, false), name+" "+need+" "+status)
					}

					values["needs."+need+".result"] = `"success"`
				}
			}

			checked := 0

			for _, step := range workflow.Jobs["public-sbom"].Steps {
				if step.Name != "Upload selected public inventories" {
					continue
				}

				checked++

				require.Equal(t, "analyzed-container-sbom-${{ github.run_id }}-${{ matrix.name }}-${{ matrix.arch }}", step.With["name"])
				require.Equal(t, "error", step.With["if-no-files-found"])
				require.Equal(t, public, releaseGate(t, step.If, map[string]string{"steps.image.outputs.public-sbom": strconv.Quote(strconv.FormatBool(public))}, true, false))
			}

			require.Equal(t, 1, checked)
		})
	}
}
