// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"fmt"
	"slices"
	"strings"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// A case of a table runs on the endpoint's ordinary pool unless it names a
// job profile (PreparedCase.Profile): then its jobs run on the pool of that
// profile, whichever job backend runs it, as a job on OpenShift runs in the
// shape its SCC gives it. Its image builds run on a build pool of their own,
// as builds on OpenShift do: kaniko as root in a user namespace
// (kaniko-userns, the custom SCC a kaniko build needs), Buildah nested in one
// (nested-container). A profile governs the job's user, so such a case's
// workflows pass no `--user` and no `credentials:` (ProfiledPoolFindings).

// buildJobProfiles are the job profiles a profiled case's image builds run
// under, by builder.
var buildJobProfiles = map[string]labcontract.JobProfile{
	ImageBuilderKaniko:  labcontract.JobProfileKanikoUserns,
	ImageBuilderBuildah: labcontract.JobProfileNestedContainer,
}

// profileRole is the role whose pools have profile: the privileged role for
// a profile that lets a job nest containers, which the contract refuses on
// the restricted role, and the restricted role for any other.
func profileRole(profile labcontract.JobProfile) labcontract.Role {
	if facts, _ := profile.Facts(); facts.NestedContainers {
		return labcontract.RolePrivileged
	}

	return labcontract.RoleRestricted
}

// CellPools are the runner pools a consumer trial's jobs run on: Jobs, which
// every job reaches through CI_RUNNER_LABEL, and Builds, which the jobs a
// workflow routes to CI_RUNNER_LABEL_CONTAINER reach when HasBuilds; without
// it they fall back to Jobs.
type CellPools struct {
	Jobs, Builds labcontract.RunnerPool
	HasBuilds    bool
}

const ordinaryActionsLabel = "ubuntu-latest"

// Label is the scheduled tag of the resolved Jobs pool: its sole tag, the
// default label of an aliased ordinary Actions pool, or "" for GitLab's
// untagged ordinary pool (oneTagEach).
func (pools CellPools) Label() string {
	if len(pools.Jobs.Tags) > 1 {
		return ordinaryActionsLabel
	}

	return poolLabel(pools.Jobs)
}

// BuildLabel is the one tag of the Builds pool, or "" when there is none.
func (pools CellPools) BuildLabel() string {
	if !pools.HasBuilds {
		return ""
	}

	return poolLabel(pools.Builds)
}

// ValidateWorkflows checks the restrictions of the resolved Jobs pool,
// including when the trial did not explicitly select its profile.
func (pools CellPools) ValidateWorkflows(workflows map[string]string) error {
	if pools.Jobs.JobProfile == "" {
		return nil
	}

	if findings := ProfiledPoolFindings(workflows); len(findings) != 0 {
		return fmt.Errorf("the consumer's jobs run under job profile %s, and its workflows ask for what that pool cannot apply: %w\n%s",
			pools.Jobs.JobProfile, errs.ErrValidation, strings.Join(findings, "\n"))
	}

	return nil
}

func poolLabel(pool labcontract.RunnerPool) string {
	if len(pool.Tags) == 0 {
		return ""
	}

	return pool.Tags[0]
}

// evidence is the cell's pools as its FORGE_CI_LIVE_RUNNER_POOLS line spells
// them, key=value words with "none" for no job profile.
func (pools CellPools) evidence() string {
	words := []string{"job_backend=" + string(pools.Jobs.JobBackend), "job_profile=" + profileWord(pools.Jobs.JobProfile)}
	if pools.HasBuilds {
		words = append(words, "build_job_backend="+string(pools.Builds.JobBackend), "build_job_profile="+profileWord(pools.Builds.JobProfile))
	}

	return strings.Join(words, " ")
}

func profileWord(profile labcontract.JobProfile) string {
	if profile == "" {
		return "none"
	}

	return string(profile)
}

// cellPools are the pools a Forgejo case with profile and builder runs on at
// endpoint: its jobs on the pool of profile, or without one on the ordinary
// pool. Where that pool has a job profile of its own, the case's image builds
// run on the pool of its builder's build profile when it builds images, as a
// profiled case's do; otherwise Buildah's run on the privileged pool when the
// endpoint publishes one, and kaniko's on the ordinary pool, which needs no
// user namespaces for it. The string is why the case cannot run there, naming
// the pool the endpoint does not publish and how to publish it; it is "" when
// every pool is published. An error is a contract this tier cannot schedule
// on.
func cellPools(endpoint labcontract.Endpoint, profile labcontract.JobProfile, builder string, buildsImages bool) (CellPools, string, error) {
	platform, err := runnerPlatform(endpoint)
	if err != nil {
		return CellPools{}, "", err
	}

	var pools CellPools

	if profile == "" {
		if pools.Jobs, err = ordinaryPool(endpoint); err != nil {
			return CellPools{}, "", err
		}
	} else {
		jobs, found := endpoint.Runners.Profile(profileRole(profile), platform, profile)
		if !found {
			return CellPools{}, unpublishedProfile(endpoint, platform, profile, "this row runs its jobs"), nil
		}

		pools.Jobs = jobs
	}

	switch {
	case pools.Jobs.JobProfile != "" && buildsImages:
		build, known := buildJobProfiles[builder]
		if !known {
			return CellPools{}, "", fmt.Errorf("a case whose jobs run under job profile %s builds images with %q, which has no build profile; build with %s or %s: %w",
				pools.Jobs.JobProfile, builder, ImageBuilderKaniko, ImageBuilderBuildah, errs.ErrValidation)
		}

		builds, found := endpoint.Runners.Profile(profileRole(build), platform, build)
		if !found {
			return CellPools{}, unpublishedProfile(endpoint, platform, build, "this row runs its "+builder+" image builds"), nil
		}

		pools.Builds, pools.HasBuilds = builds, true
	case pools.Jobs.JobProfile == "" && builder != ImageBuilderKaniko:
		if pools.Builds, pools.HasBuilds, err = privilegedPool(endpoint); err != nil {
			return CellPools{}, "", err
		}
	}

	return pools, "", pools.oneTagEach(endpoint)
}

// forgejoNativeTrialPool selects restricted-v2 explicitly, even on a mixed
// Forge Lab k3s installation whose ordinary pool is still DinD.
func forgejoNativeTrialPool(endpoint labcontract.Endpoint) (labcontract.RunnerPool, error) {
	road, err := endpointsRoad(map[labcontract.EndpointName]labcontract.Endpoint{endpoint.Name: endpoint})
	if err != nil {
		return labcontract.RunnerPool{}, err
	}

	if road != "k3s" {
		return ordinaryPool(endpoint)
	}

	platform, err := runnerPlatform(endpoint)
	if err != nil {
		return labcontract.RunnerPool{}, err
	}

	profile := labcontract.JobProfileRestrictedV2

	pool, found := endpoint.Runners.Profile(labcontract.RoleRestricted, platform, profile)
	if !found || pool.JobBackend != labcontract.JobBackendKubernetes || !slices.Equal(pool.Tags, []string{string(profile)}) {
		return labcontract.RunnerPool{}, fmt.Errorf("endpoint %q must publish a Kubernetes pool with the explicit label %s: %w", endpoint.Name, profile, errs.ErrValidation)
	}

	return pool, nil
}

// oneTagEach ensures a workflow of the layer can schedule a job on one tag.
// The ordinary Actions pool may publish aliases alongside its default
// label, as long as that label alone reaches only that pool. Exclusive pools
// still need their exact published tags. GitLab's ordinary pool may have none.
func (pools CellPools) oneTagEach(endpoint labcontract.Endpoint) error {
	scheduled := []labcontract.RunnerPool{pools.Jobs}
	if pools.HasBuilds {
		scheduled = append(scheduled, pools.Builds)
	}

	for i, pool := range scheduled {
		switch {
		case len(pool.Tags) == 1:
		case i == 0 && len(pool.Tags) > 1 && hasOrdinaryActionsLabel(endpoint, pool):
		case len(pool.Tags) == 0 && endpoint.Forge == labcontract.GitLab && isOrdinary(endpoint, pool):
		case len(pool.Tags) == 0:
			return fmt.Errorf("endpoint %q publishes the %s runner pool %s/%s with no tag, and a %s job reaches a runner only by its runs-on label, so no job of the row could run there; "+
				"publish the pool with one tag, then emit the contract again: %w",
				endpoint.Name, pool.Role, pool.JobBackend, profileWord(pool.JobProfile), endpoint.Forge, errs.ErrValidation)
		default:
			return fmt.Errorf("endpoint %q publishes the tags %q for the %s runner pool %s/%s, and a workflow of the layer schedules a job on one tag; "+
				"publish the pool with one tag, then emit the contract again: %w",
				endpoint.Name, pool.Tags, pool.Role, pool.JobBackend, profileWord(pool.JobProfile), errs.ErrValidation)
		}
	}

	return nil
}

func hasOrdinaryActionsLabel(endpoint labcontract.Endpoint, pool labcontract.RunnerPool) bool {
	if endpoint.Forge == labcontract.GitLab || pool.Exclusive || !isOrdinary(endpoint, pool) || !slices.Contains(pool.Tags, ordinaryActionsLabel) {
		return false
	}

	return !slices.ContainsFunc(endpoint.Runners, func(other labcontract.RunnerPool) bool {
		return other.Platform == pool.Platform && other.Key() != pool.Key() && slices.Contains(other.Tags, ordinaryActionsLabel)
	})
}

// isOrdinary reports whether pool is endpoint's ordinary pool on its
// platform.
func isOrdinary(endpoint labcontract.Endpoint, pool labcontract.RunnerPool) bool {
	ordinary, found := endpoint.Runners.Ordinary(pool.Platform)

	return found && ordinary.Key() == pool.Key()
}

// unpublishedProfile says that endpoint publishes no pool of profile on
// platform, which use needs, and how Forge Lab's k3s road publishes one: a
// profile that lets a job nest containers runs on a privileged lane beside
// the Kubernetes pool, which the full-release acknowledgement starts; any
// other is one the pool offers once K3S_<P>_JOB_PROFILES names it.
func unpublishedProfile(endpoint labcontract.Endpoint, platform labcontract.Platform, profile labcontract.JobProfile, use string) string {
	role := profileRole(profile)
	provider := strings.ToUpper(string(endpoint.Name))

	shape := "a plain Kubernetes pod under Pod Security baseline"
	if facts, _ := profile.Facts(); facts.MirrorsSCC != "" {
		shape = "a pod as the OpenShift SCC " + facts.MirrorsSCC + " shapes it"
	}

	var setup string
	if ordinary, found := endpoint.Runners.Ordinary(platform); !found || ordinary.JobBackend != labcontract.JobBackendKubernetes {
		setup = fmt.Sprintf("set K3S_%s_JOB_BACKENDS=kubernetes and apply the runner overlay with `K3S_PRIVILEGED_DIND_ACK=trusted-local-fixtures forge-labctl k3s apply %s`, then ", provider, endpoint.Name)
	}

	profiles := string(profile)
	if profile != labcontract.JobProfileRestrictedV2 {
		profiles = "restricted-v2 and " + profiles
	}

	var releaseAck string
	if _, active := endpoint.Runners.Profile(labcontract.RolePrivileged, platform, labcontract.JobProfileNestedContainer); active {
		releaseAck = fmt.Sprintf("K3S_%s_FULL_RELEASE_ACK=trusted-local-full-release ", provider)
	}

	reconcile := fmt.Sprintf("include %s in K3S_%s_JOB_PROFILES, run `K3S_PRIVILEGED_DIND_ACK=trusted-local-fixtures %sforge-labctl runners reconcile-k3s %s`",
		profiles, provider, releaseAck, endpoint.Name)
	if role == labcontract.RolePrivileged {
		reconcile = fmt.Sprintf("run `K3S_PRIVILEGED_DIND_ACK=trusted-local-fixtures K3S_%s_FULL_RELEASE_ACK=trusted-local-full-release forge-labctl runners reconcile-k3s %s`, which starts its lane",
			provider, endpoint.Name)
	}

	return fmt.Sprintf("endpoint %s publishes no %s runner pool with job profile %s on %s, where %s in %s; to run it, on Forge Lab's k3s road %s, then `forge-labctl targets emit %s`",
		endpoint.Name, role, profile, platform, use, shape, setup+reconcile, endpoint.Name)
}

// liveRunnerPoolsPrefix opens the line a consumer trial prints with the pools
// its jobs run on, for verdict.json (LiveRunnerPools).
const liveRunnerPoolsPrefix = "FORGE_CI_LIVE_RUNNER_POOLS "

// gitLabMRPool resolves the pool an untagged merge-request gate can reach.
// A profile request is an assertion about that pool, not a tag override.
func gitLabMRPool(endpoint labcontract.Endpoint, profile labcontract.JobProfile) (CellPools, string, error) {
	pool, err := ordinaryPool(endpoint)
	if err != nil {
		return CellPools{}, "", err
	}

	if len(pool.Tags) != 0 {
		return CellPools{}, "the GitLab merge-request gate needs an untagged ordinary pool", nil
	}

	if profile != "" && pool.JobProfile != profile {
		return CellPools{}, fmt.Sprintf("endpoint %s publishes ordinary GitLab job profile %s, not %s; reconcile the k3s GitLab runner and re-emit its targets", endpoint.Name, profileWord(pool.JobProfile), profile), nil
	}

	return CellPools{Jobs: pool}, "", nil
}

// gitLabReleasePools resolves the mandatory release build tag. A profiled
// Kubernetes Kaniko release needs the Kaniko pool, not a privileged fallback.
func gitLabReleasePools(endpoint labcontract.Endpoint, kanikoImages bool, jobUser string, profile labcontract.JobProfile) (CellPools, string, error) {
	pools, gap, err := gitLabMRPool(endpoint, profile)
	if err != nil || gap != "" {
		return CellPools{}, gap, err
	}

	if pools.Jobs.JobProfile != "" && jobUser != "" {
		return CellPools{}, "", fmt.Errorf("GitLab's ordinary pool uses job profile %s, which governs the job UID; omit job-user: %w", pools.Jobs.JobProfile, errs.ErrValidation)
	}

	if profile != "" && (!kanikoImages || pools.Jobs.JobBackend != labcontract.JobBackendKubernetes) {
		return CellPools{}, "", fmt.Errorf("a profiled GitLab release requires Kubernetes and a Kaniko image build: %w", errs.ErrValidation)
	}

	if usesGitLabKanikoPool(pools.Jobs, kanikoImages) {
		pools, gap, err = cellPools(endpoint, "", ImageBuilderKaniko, true)
		if err != nil || gap != "" {
			return CellPools{}, gap, err
		}
	} else {
		if gap, err := selectGitLabPrivilegedBuild(endpoint, &pools); err != nil || gap != "" {
			return CellPools{}, gap, err
		}
	}

	if err := validateGitLabBuildTag(endpoint, pools); err != nil {
		return CellPools{}, "", err
	}

	return pools, "", nil
}

func usesGitLabKanikoPool(jobs labcontract.RunnerPool, kanikoImages bool) bool {
	return kanikoImages && jobs.JobBackend == labcontract.JobBackendKubernetes && jobs.JobProfile != ""
}

func selectGitLabPrivilegedBuild(endpoint labcontract.Endpoint, pools *CellPools) (string, error) {
	build, found, err := privilegedPool(endpoint)
	if err != nil {
		return "", err
	}

	if !found {
		return "GitLab release requires the contract's tagged privileged build pool", nil
	}

	pools.Builds, pools.HasBuilds = build, true

	return "", nil
}

func validateGitLabBuildTag(endpoint labcontract.Endpoint, pools CellPools) error {
	if len(pools.Builds.Tags) != 1 || pools.Builds.Tags[0] == "" {
		return fmt.Errorf("GitLab release needs one non-empty tag on its build pool: %w", errs.ErrValidation)
	}

	if slices.ContainsFunc(endpoint.Runners, func(pool labcontract.RunnerPool) bool {
		return pool.Platform == pools.Builds.Platform && pool.Key() != pools.Builds.Key() && slices.Contains(pool.Tags, pools.BuildLabel())
	}) {
		return fmt.Errorf("GitLab release build tag %q is shared by multiple pools: %w", pools.BuildLabel(), errs.ErrValidation)
	}

	return nil
}

// GitLabReleasePools admits release routing before the trial writes to
// the provider, and records the selected pools in the run's evidence.
func GitLabReleasePools(tb interface {
	TB
	Name() string
}, target Target, kanikoImages bool, settings GitLabReleaseSettings,
) CellPools {
	tb.Helper()
	requireAcceptedTarget(tb, target)

	pools, gap, err := gitLabReleasePools(target.endpoint, kanikoImages, settings.JobUser, settings.JobProfile)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	if gap != "" {
		NotCoveredf(tb, "%s", gap)

		return CellPools{}
	}

	fmt.Printf("%s%s %s\n", liveRunnerPoolsPrefix, tb.Name(), pools.evidence())

	return pools
}

// GitLabReleaseBuildTag returns the advertised build tag for trials that
// need only the scheduling label, not the resolved profile.
func GitLabReleaseBuildTag(tb interface {
	TB
	Name() string
}, target Target, kanikoImages bool, jobUser string,
) string {
	return GitLabReleasePools(tb, target, kanikoImages, GitLabReleaseSettings{JobUser: jobUser}).BuildLabel()
}

// GitLabMRPool proves the requested profile before the untagged gate runs
// and records the selected pool in the run's evidence.
func GitLabMRPool(tb interface {
	TB
	Name() string
}, target Target, profile labcontract.JobProfile,
) {
	tb.Helper()
	requireAcceptedTarget(tb, target)

	pools, gap, err := gitLabMRPool(target.endpoint, profile)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	if gap != "" {
		tb.Skipf("left out: %s", gap)
	}

	fmt.Printf("%s%s %s\n", liveRunnerPoolsPrefix, tb.Name(), pools.evidence())
}

// TrialCellPools are the pools a Forgejo consumer trial with settings and
// builder runs on (cellPools), printed for the run's evidence. A trial whose
// pool the endpoint does not publish is skipped with the reason. A prepared
// run leaves such a row out before it starts (FocusedRowRuns), so the skip is
// reached only by a run that names the trial itself.
func TrialCellPools(tb interface {
	TB
	Name() string
}, target Target, settings TrialSettings, builder string,
) CellPools {
	tb.Helper()
	requireAcceptedTarget(tb, target)

	pools, gap, err := cellPools(target.endpoint, settings.JobProfile, builder, settings.Event != TrialPullRequest)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	if gap != "" {
		tb.Skipf("left out: %s", gap)
	}

	fmt.Printf("%s%s %s\n", liveRunnerPoolsPrefix, tb.Name(), pools.evidence())

	return pools
}

// ProfiledPoolFindings are the job options in workflows, by file name, that
// a pool a job profile governs cannot apply: a job container's `--user`,
// on the `options:` line or a line of its block or folded value, and its
// `credentials:`. The profile decides the job's user, as an OpenShift SCC
// does, and the pool pulls job images without using workflow credentials.
func ProfiledPoolFindings(workflows map[string]string) []string {
	var findings []string

	for _, name := range sortedKeys(workflows) {
		lines := strings.Split(workflows[name], "\n")

		for number, line := range lines {
			field := strings.TrimSpace(line)

			switch {
			case strings.HasPrefix(field, "options:"):
				if at := userOption(lines, number); at >= 0 {
					findings = append(findings, fmt.Sprintf("%s:%d sets --user in a job container's options, and on a pool a job profile governs the profile decides the user, as an OpenShift SCC does; drop the option, or run the case on a pool without a job profile", name, at+1))
				}
			case strings.HasPrefix(field, "credentials:"):
				findings = append(findings, fmt.Sprintf("%s:%d gives a job container credentials:, which this profiled pool cannot apply; use a job image the pool can pull without workflow credentials, or run the case on a pool that supports them", name, number+1))
			}
		}
	}

	return findings
}

// userOption is the index of the line that sets --user in the value of the
// options: key at lines[at], its own line or one of the lines indented below
// it that a block, folded or multi-line value goes on to; -1 for none.
func userOption(lines []string, at int) int {
	if strings.Contains(lines[at], "--user") {
		return at
	}

	indent := len(lines[at]) - len(strings.TrimLeft(lines[at], " "))

	for next := at + 1; next < len(lines); next++ {
		line := lines[next]
		if strings.TrimSpace(line) == "" {
			continue
		}

		if len(line)-len(strings.TrimLeft(line, " ")) <= indent {
			break
		}

		if strings.Contains(line, "--user") {
			return next
		}
	}

	return -1
}
