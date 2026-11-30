// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package gitlabpipeline

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// BaseStage is one stage of the release's base image graph, from the
// base-stages policy input: a root, one flavor without a parent, or the
// children of one parent, one flavor or siblings.
type BaseStage struct {
	// Flavors are the base images the stage builds.
	Flavors []string
	// Parent is the flavor every image of the stage builds on; empty for a
	// root.
	Parent string
}

// Name is the stage's name in its jobs' names and as their argument.
func (s BaseStage) Name() string { return strings.Join(s.Flavors, "+") }

var baseFlavorPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// ParseBaseStages reads the base-stages policy input: stages separated by
// spaces, each <flavor> for a root or <flavor>[+<flavor>...]:<parent> for
// the children of one parent, which an earlier stage builds. Either image
// builder builds a stage: a child's build job starts from the verified
// parent bytes its parent job fetched, without a registry credential.
func ParseBaseStages(input string) ([]BaseStage, error) {
	var stages []BaseStage

	known := map[string]bool{}

	for spec := range strings.FieldsSeq(input) {
		flavors, parent, child := strings.Cut(spec, ":")
		stage := BaseStage{Flavors: strings.Split(flavors, "+"), Parent: parent}

		for _, flavor := range append(slices.Clone(stage.Flavors), parent) {
			if flavor == parent && !child {
				continue
			}

			if !baseFlavorPattern.MatchString(flavor) {
				return nil, fmt.Errorf("base-stages entry %q: %q is no base flavor, a lowercase name of letters, digits and hyphens: %w", spec, flavor, errs.ErrUsage)
			}
		}

		switch {
		case !child && len(stage.Flavors) != 1:
			return nil, fmt.Errorf("base-stages entry %q: a root stage is one flavor; siblings name their parent as <flavor>+<flavor>:<parent>: %w", spec, errs.ErrUsage)
		case child && !known[parent]:
			return nil, fmt.Errorf("base-stages entry %q: the parent %q is no flavor of an earlier stage: %w", spec, parent, errs.ErrUsage)
		}

		for _, flavor := range stage.Flavors {
			if known[flavor] {
				return nil, fmt.Errorf("base-stages names the flavor %q twice: %w", flavor, errs.ErrUsage)
			}

			known[flavor] = true
		}

		stages = append(stages, stage)
	}

	return stages, nil
}

// What a base stage's jobs do, named by BaseJobName. The build is one job
// per architecture; the gate is one job.
const (
	BaseJobPlan    = "plan"
	BaseJobParent  = "parent"
	BaseJobBuild   = "build"
	BaseJobPublish = "publish"
	BaseJobPromote = "sign and promote"
	jobBaseGate    = "Images: bases promoted"
	jobPrepare     = "Prepare: release commit and tag"
)

// BaseJobName names the job that does what for a base stage: `Images: base
// <what> (<stage>)`, and a build `Images: base build (<stage>, <arch>)`.
func BaseJobName(what, stage string, arch ...string) string {
	return "Images: base " + what + " (" + strings.Join(append([]string{stage}, arch...), ", ") + ")"
}

// baseStageJobNames are the names of a stage's jobs, in the order they run.
func baseStageJobNames(stage BaseStage) []string {
	names := []string{BaseJobName(BaseJobPlan, stage.Name())}
	if stage.Parent != "" {
		names = append(names, BaseJobName(BaseJobParent, stage.Name()))
	}

	for _, arch := range baseBuildArchs {
		names = append(names, baseBuildJobName(arch, stage))
	}

	return append(names, BaseJobName(BaseJobPublish, stage.Name()), BaseJobName(BaseJobPromote, stage.Name()))
}

// baseBuildArchs are the architectures of a stage's native build jobs, the
// image stage's: the arm64 job exists only with an arm64 runner, and a job
// of an architecture the plan does not build has nothing to do.
var baseBuildArchs = []string{"amd64", "arm64"}

func baseBuildJobName(arch string, stage BaseStage) string {
	return BaseJobName(BaseJobBuild, stage.Name(), arch)
}

// baseJobNames are the generated base jobs: each stage's, then the gate.
func baseJobNames(stages []BaseStage) []string {
	var names []string

	for _, stage := range stages {
		names = append(names, baseStageJobNames(stage)...)
	}

	if len(stages) > 0 {
		names = append(names, jobBaseGate)
	}

	return names
}

func need(job string, artifacts bool) map[string]any {
	return map[string]any{"job": job, "artifacts": artifacts}
}

// optionalNeed is a need on a job its rules may leave out.
func optionalNeed(job string) map[string]any {
	return map[string]any{"job": job, "artifacts": true, "optional": true}
}

// addBaseJobs renders the stages' jobs. Each extends its hidden job of
// templates/release-jobs.yml, which holds its role, image, runner and
// secrets, and adds what only the graph knows: its needs, and one script
// line with the stage and its parent as literals. A child's plan needs the
// promotion of the stage that built its parent, and its builds the parent
// job, so no child builds before its parent is promoted and verified. The
// publication needs both architectures' builds, the arm64 one optionally,
// as "Images: publish" needs the image builds. The
// gate needs every promotion and hands their projections on; Build: release
// files waits for it.
func addBaseJobs(jobs map[string]any, stages []BaseStage) {
	builtBy := map[string]string{}
	gate := make([]any, 0, len(stages))

	for _, stage := range stages {
		name := stage.Name()
		arguments := " '" + name + "' '" + stage.Parent + "'"
		plan, parent := need(BaseJobName(BaseJobPlan, name), true), need(BaseJobName(BaseJobParent, name), true)

		planNeeds := []any{need(jobPrepare, false)}
		buildNeeds := []any{plan}
		publishNeeds := []any{plan, need(baseBuildJobName("amd64", stage), true), optionalNeed(baseBuildJobName("arm64", stage))}

		if stage.Parent != "" {
			promoted := need(BaseJobName(BaseJobPromote, builtBy[stage.Parent]), true)
			planNeeds = append(planNeeds, promoted)
			buildNeeds = append(buildNeeds, parent)
			publishNeeds = append(publishNeeds, parent)
			jobs[BaseJobName(BaseJobParent, name)] = map[string]any{
				keyExtends: ".forge-ci-release-base-parent", keyNeeds: []any{plan, promoted},
				keyScript: []string{"rc_base_parent" + arguments},
			}
		}

		jobs[BaseJobName(BaseJobPlan, name)] = map[string]any{keyExtends: ".forge-ci-release-base-plan", keyNeeds: planNeeds, keyScript: []string{"rc_base_plan" + arguments}}

		for _, arch := range baseBuildArchs {
			extends := []any{".forge-ci-release-base-build-" + arch}
			if stage.Parent != "" {
				extends = append(extends, ".forge-ci-release-base-child-build")
			}

			jobs[baseBuildJobName(arch, stage)] = map[string]any{
				keyExtends: extends, keyNeeds: buildNeeds, keyScript: []string{"rc_base_build" + arguments + " " + arch},
			}
		}

		jobs[BaseJobName(BaseJobPublish, name)] = map[string]any{keyExtends: ".forge-ci-release-base-publish", keyNeeds: publishNeeds, keyScript: []string{"rc_base_publish" + arguments}}
		jobs[BaseJobName(BaseJobPromote, name)] = map[string]any{
			keyExtends: ".forge-ci-release-base-promote", keyNeeds: []any{plan, need(BaseJobName(BaseJobPublish, name), true)},
			keyScript: []string{"rc_base_promote" + arguments},
		}

		for _, flavor := range stage.Flavors {
			builtBy[flavor] = name
		}

		gate = append(gate, need(BaseJobName(BaseJobPromote, name), true))
	}

	if len(stages) > 0 {
		jobs[jobBaseGate] = map[string]any{keyExtends: ".forge-ci-release-base-gate", keyNeeds: gate}
	}
}
