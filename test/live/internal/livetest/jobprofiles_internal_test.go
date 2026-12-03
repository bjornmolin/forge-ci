// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// profilePool is a pool of profile on the Kubernetes backend, tagged with the
// profile's name as Forge Lab publishes it.
func profilePool(profile labcontract.JobProfile) labcontract.RunnerPool {
	return labcontract.RunnerPool{
		Role: profileRole(profile), Platform: labcontract.LinuxAMD64, JobBackend: labcontract.JobBackendKubernetes,
		JobProfile: profile, Tags: []string{string(profile)}, Exclusive: true,
	}
}

func TestForgejoNativeTrialPool_SelectsTheK3sProfileWithoutDinDFallback(t *testing.T) {
	t.Parallel()

	legacy := labcontract.RunnerPool{Role: labcontract.RoleRestricted, Platform: labcontract.LinuxAMD64, JobBackend: labcontract.JobBackendDinD, Tags: []string{"ubuntu-latest"}}
	pod := profilePool(labcontract.JobProfileRestrictedV2)

	endpoint := labcontract.Endpoint{Name: "arbinel", APIBaseURL: "https://arbinel.k3s.forgelab:8443/api/v1"}
	for _, pools := range []labcontract.Runners{{legacy, pod}, {pod}} {
		endpoint.Runners = pools

		got, err := forgejoNativeTrialPool(endpoint)
		if err != nil || got.Key() != pod.Key() || !slices.Equal(got.Tags, pod.Tags) {
			t.Fatalf("pool = %+v, %v; want %+v", got, err, pod)
		}
	}

	endpoint.Runners = labcontract.Runners{legacy}
	if _, err := forgejoNativeTrialPool(endpoint); !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("DinD-only k3s = %v", err)
	}

	endpoint.APIBaseURL = "https://arbinel.compose.forgelab/api/v1"

	endpoint.Runners[0].JobBackend = labcontract.JobBackendPodman
	if got, err := forgejoNativeTrialPool(endpoint); err != nil || got.JobBackend != labcontract.JobBackendPodman || !slices.Equal(got.Tags, legacy.Tags) {
		t.Fatalf("Compose = %+v, %v", got, err)
	}
}

// A case without a profile runs where it always has: the ordinary pool, and
// Buildah's builds on the privileged pool. A case with one runs its jobs on
// the pool of its profile and, when it builds images, its builds on the
// builder's build pool; a pull request builds none. A pool the endpoint does
// not publish is a reason to leave the case out that names the profile, the
// endpoint and the Forge Lab setting that publishes it.
func TestCellPools_RunACaseOnThePoolsOfItsProfile(t *testing.T) {
	t.Parallel()

	ordinary := labcontract.RunnerPool{Role: labcontract.RoleRestricted, Platform: labcontract.LinuxAMD64, JobBackend: labcontract.JobBackendDinD, Tags: []string{"ubuntu-latest"}}
	privileged := labcontract.RunnerPool{Role: labcontract.RolePrivileged, Platform: labcontract.LinuxAMD64, JobBackend: labcontract.JobBackendDinD, Tags: []string{"privileged"}, Exclusive: true}
	endpoint := labcontract.Endpoint{Name: labcontract.ArbinelEndpoint, Runners: labcontract.Runners{
		ordinary, privileged, profilePool(labcontract.JobProfileRestrictedV2), profilePool(labcontract.JobProfileKanikoUserns),
	}}

	tests := []struct {
		name                string
		profile             labcontract.JobProfile
		builder             string
		buildsImages        bool
		wantJobs, wantBuild string
		wantGap             []string
	}{
		{name: "ordinary kaniko", builder: ImageBuilderKaniko, buildsImages: true, wantJobs: "ubuntu-latest"},
		{name: "ordinary Buildah", builder: ImageBuilderBuildah, wantJobs: "ubuntu-latest", wantBuild: "privileged"},
		{name: "a profile's pull request", profile: labcontract.JobProfileRestrictedV2, builder: ImageBuilderKaniko, wantJobs: "restricted-v2"},
		{name: "a profile's kaniko release", profile: labcontract.JobProfileRestrictedV2, builder: ImageBuilderKaniko, buildsImages: true, wantJobs: "restricted-v2", wantBuild: "kaniko-userns"},
		{
			name: "an unpublished profile", profile: labcontract.JobProfileRestrictedV3, builder: ImageBuilderKaniko,
			wantGap: []string{
				"endpoint arbinel publishes no restricted runner pool with job profile restricted-v3 on linux/amd64", "this row runs its jobs",
				"set K3S_ARBINEL_JOB_BACKENDS=kubernetes and apply the runner overlay with `K3S_PRIVILEGED_DIND_ACK=trusted-local-fixtures forge-labctl k3s apply arbinel`",
				"include restricted-v2 and restricted-v3 in K3S_ARBINEL_JOB_PROFILES, run `K3S_PRIVILEGED_DIND_ACK=trusted-local-fixtures forge-labctl runners reconcile-k3s arbinel`, then `forge-labctl targets emit arbinel`",
			},
		},
		{
			name: "an unpublished build pool", profile: labcontract.JobProfileRestrictedV2, builder: ImageBuilderBuildah, buildsImages: true,
			wantGap: []string{
				"privileged runner pool with job profile nested-container", "its buildah image builds",
				"run `K3S_PRIVILEGED_DIND_ACK=trusted-local-fixtures K3S_ARBINEL_FULL_RELEASE_ACK=trusted-local-full-release forge-labctl runners reconcile-k3s arbinel`, which starts its lane, then `forge-labctl targets emit arbinel`",
			},
		},
	}

	for _, test := range tests {
		pools, gap, err := cellPools(endpoint, test.profile, test.builder, test.buildsImages)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}

		if test.wantGap != nil {
			for _, want := range test.wantGap {
				if !strings.Contains(gap, want) {
					t.Errorf("%s: the reason %q does not say %q", test.name, gap, want)
				}
			}

			continue
		}

		if gap != "" || pools.Label() != test.wantJobs || pools.BuildLabel() != test.wantBuild {
			t.Errorf("%s: jobs %q, builds %q, gap %q; want %q and %q", test.name, pools.Label(), pools.BuildLabel(), gap, test.wantJobs, test.wantBuild)
		}
	}

	twoTags := profilePool(labcontract.JobProfileRestrictedV2)
	twoTags.Tags = append(twoTags.Tags, "ubuntu-latest")

	if _, _, err := cellPools(labcontract.Endpoint{Name: "forgejo", Forge: labcontract.Forgejo, Runners: labcontract.Runners{twoTags}}, labcontract.JobProfileRestrictedV2, ImageBuilderKaniko, false); !errors.Is(err, errs.ErrValidation) {
		t.Errorf("an exclusive pool of two tags: %v, want it refused", err)
	}
}

// Where the ordinary pool is a Kubernetes pool with a job profile, a case of
// that profile runs its jobs there, an ordinary kaniko release builds on
// kaniko-userns as a profiled case does, and the reason a missing restricted
// pool gives sets no job backends, which already include Kubernetes.
func TestCellPools_AnOrdinaryPoolWithAProfile(t *testing.T) {
	t.Parallel()

	ordinary := profilePool(labcontract.JobProfileRestrictedV2)
	ordinary.Exclusive = false
	ordinary.Tags = append(ordinary.Tags, "ubuntu-latest")
	endpoint := labcontract.Endpoint{Name: labcontract.ArbinelEndpoint, Forge: labcontract.Forgejo, Runners: labcontract.Runners{ordinary, profilePool(labcontract.JobProfileKanikoUserns)}}
	workflows := map[string]string{"release.yml": "jobs:\n  release:\n    container:\n      options: --user 65532\n      credentials:\n        username: u\n"}

	for name, profile := range map[string]labcontract.JobProfile{"its profile": labcontract.JobProfileRestrictedV2, "no profile": ""} {
		pools, gap, err := cellPools(endpoint, profile, ImageBuilderKaniko, true)
		if err != nil || gap != "" || pools.Label() != "ubuntu-latest" || pools.BuildLabel() != "kaniko-userns" {
			t.Errorf("%s: jobs %q, builds %q, gap %q, %v; want ubuntu-latest and kaniko-userns", name, pools.Label(), pools.BuildLabel(), gap, err)
		}

		if err := pools.ValidateWorkflows(workflows); !errors.Is(err, errs.ErrValidation) ||
			!strings.Contains(err.Error(), "job profile restricted-v2") ||
			!strings.Contains(err.Error(), "release.yml:4 sets --user") ||
			!strings.Contains(err.Error(), "release.yml:5 gives a job container credentials:") {
			t.Errorf("%s: %v; want both workflow findings under the resolved profile", name, err)
		}

		if err := pools.ValidateWorkflows(map[string]string{"release.yml": "jobs:\n  release:\n    container:\n      image: x\n"}); err != nil {
			t.Errorf("%s: a compatible workflow: %v", name, err)
		}
	}

	legacy := ordinary
	legacy.JobBackend, legacy.JobProfile, legacy.Tags = labcontract.JobBackendDinD, "", []string{"ubuntu-latest"}
	legacyEndpoint := endpoint
	legacyEndpoint.Runners = labcontract.Runners{legacy}

	pools, _, err := cellPools(legacyEndpoint, "", ImageBuilderKaniko, true)
	if err != nil {
		t.Fatal(err)
	}

	if err := pools.ValidateWorkflows(workflows); err != nil {
		t.Errorf("unprofiled ordinary pool: %v; want its existing workflow options accepted", err)
	}

	_, gap, err := cellPools(endpoint, labcontract.JobProfileRestrictedV3, ImageBuilderKaniko, false)
	if err != nil || !strings.Contains(gap, "to run it, on Forge Lab's k3s road include restricted-v2 and restricted-v3 in K3S_ARBINEL_JOB_PROFILES, run `K3S_PRIVILEGED_DIND_ACK=trusted-local-fixtures") {
		t.Errorf("a restricted-v3 case: %q, %v", gap, err)
	}

	endpoint.Runners = append(endpoint.Runners, profilePool(labcontract.JobProfileNestedContainer))

	_, gap, err = cellPools(endpoint, labcontract.JobProfileRestrictedV3, ImageBuilderKaniko, false)
	if err != nil || !strings.Contains(gap, "K3S_ARBINEL_FULL_RELEASE_ACK=trusted-local-full-release forge-labctl runners reconcile-k3s arbinel") {
		t.Errorf("a missing profile with an active builder lane: %q, %v", gap, err)
	}
}

func TestCellPools_AnAliasedOrdinaryPoolNeedsAnUnsharedDefaultLabel(t *testing.T) {
	t.Parallel()

	ordinary := profilePool(labcontract.JobProfileRestrictedV2)
	ordinary.Exclusive = false
	other := profilePool(labcontract.JobProfileRestrictedV3)
	other.Tags = append(other.Tags, "ubuntu-latest")

	for name, tags := range map[string][]string{
		"no default label":     {"restricted-v2", "another"},
		"shared default label": {"restricted-v2", "ubuntu-latest"},
	} {
		ordinary.Tags = tags

		endpoint := labcontract.Endpoint{Name: labcontract.ArbinelEndpoint, Forge: labcontract.Forgejo, Runners: labcontract.Runners{ordinary, other}}

		if _, _, err := cellPools(endpoint, "", ImageBuilderKaniko, false); !errors.Is(err, errs.ErrValidation) {
			t.Errorf("%s: %v; want it refused", name, err)
		}
	}
}

// Only GitLab runs a job on an untagged pool, its ordinary one, where a job
// with no tags lands; the Actions forges reach a runner by its runs-on label
// alone, so there an untagged pool is refused with what to publish, and so
// is an untagged GitLab pool other than the ordinary one.
func TestCellPools_AnUntaggedPoolOnlyOnGitLab(t *testing.T) {
	t.Parallel()

	ordinary := labcontract.RunnerPool{Role: labcontract.RoleRestricted, Platform: labcontract.LinuxAMD64, JobBackend: labcontract.JobBackendKubernetes, JobProfile: labcontract.JobProfileRestrictedV2}

	for forge, accepted := range map[labcontract.Forge]bool{labcontract.GitLab: true, labcontract.Forgejo: false, labcontract.Gitea: false, labcontract.GitHub: false} {
		endpoint := labcontract.Endpoint{Name: labcontract.EndpointName(forge), Forge: forge, Runners: labcontract.Runners{ordinary}}

		pools, _, err := cellPools(endpoint, labcontract.JobProfileRestrictedV2, ImageBuilderKaniko, false)
		switch {
		case accepted && (err != nil || pools.Label() != ""):
			t.Errorf("%s: label %q, %v; want the job untagged", forge, pools.Label(), err)
		case !accepted && (!errors.Is(err, errs.ErrValidation) || !strings.Contains(err.Error(), "with no tag, and a "+string(forge)+" job reaches a runner only by its runs-on label") ||
			!strings.Contains(err.Error(), "publish the pool with one tag, then emit the contract again")):
			t.Errorf("%s: %v; want the untagged pool refused with the remedy", forge, err)
		}
	}

	tagged := ordinary
	tagged.Tags = []string{"restricted-v2"}
	tagless := profilePool(labcontract.JobProfileKanikoUserns)
	tagless.Tags = nil

	if _, _, err := cellPools(labcontract.Endpoint{Name: labcontract.GitLabEndpoint, Forge: labcontract.GitLab, Runners: labcontract.Runners{tagged, tagless}}, "", ImageBuilderKaniko, true); !errors.Is(err, errs.ErrValidation) {
		t.Errorf("an untagged GitLab build pool: %v, want it refused", err)
	}
}

func TestTrialPoolSelectionRunsDuringPreflight(t *testing.T) {
	t.Setenv(livePreflightEnv, "1")

	v2 := labcontract.JobProfileRestrictedV2
	ordinary := profilePool(v2)
	ordinary.Tags, ordinary.Exclusive = nil, false
	gitlab := Target{accepted: true, endpoint: labcontract.Endpoint{
		Name: labcontract.GitLabEndpoint, Forge: labcontract.GitLab,
		Runners: labcontract.Runners{ordinary, profilePool(labcontract.JobProfileKanikoUserns)},
	}}
	GitLabMRPool(t, gitlab, v2)

	if got := GitLabReleasePools(t, gitlab, true, GitLabReleaseSettings{JobProfile: v2}).BuildLabel(); got != "kaniko-userns" {
		t.Fatalf("release build label = %q, want kaniko-userns", got)
	}

	forgejo := Target{accepted: true, endpoint: labcontract.Endpoint{
		Name: labcontract.ForgejoEndpoint, Forge: labcontract.Forgejo,
		Runners: labcontract.Runners{profilePool(v2)},
	}}
	if got := TrialCellPools(t, forgejo, TrialSettings{Event: TrialPullRequest, JobProfile: v2}, ImageBuilderKaniko).Label(); got != "restricted-v2" {
		t.Fatalf("Forgejo PR label = %q, want restricted-v2", got)
	}
}

func TestGitLabMRPool_NeedsTheRequestedProfileOnTheUntaggedOrdinaryPool(t *testing.T) {
	t.Parallel()

	v2 := labcontract.JobProfileRestrictedV2
	ordinary := profilePool(v2)
	ordinary.Tags, ordinary.Exclusive = nil, false
	endpoint := labcontract.Endpoint{Name: labcontract.GitLabEndpoint, Forge: labcontract.GitLab,
		Runners: labcontract.Runners{ordinary, profilePool(labcontract.JobProfileRestrictedV3)}}

	pools, gap, err := gitLabMRPool(endpoint, v2)
	if err != nil || gap != "" || pools.Label() != "" || pools.Jobs.JobProfile != v2 || pools.HasBuilds {
		t.Fatalf("untagged v2: %+v, %q, %v", pools, gap, err)
	}

	if _, gap, err := gitLabMRPool(endpoint, labcontract.JobProfileRestrictedV3); err != nil || !strings.Contains(gap, "not restricted-v3") {
		t.Fatalf("tagged v3 is not reachable by the gate: %q, %v", gap, err)
	}

	endpoint.Runners[0].Tags = []string{"restricted-v2"}
	if _, gap, err := gitLabMRPool(endpoint, v2); err != nil || !strings.Contains(gap, "untagged ordinary pool") {
		t.Fatalf("tagged v2 is not reachable by the gate: %q, %v", gap, err)
	}
}

func TestGitLabReleasePools_RoutesKanikoWithoutPrivilegedFallback(t *testing.T) {
	t.Parallel()

	ordinary := profilePool(labcontract.JobProfileRestrictedV2)
	ordinary.Tags, ordinary.Exclusive = nil, false
	kaniko := profilePool(labcontract.JobProfileKanikoUserns)
	privileged := profilePool(labcontract.JobProfilePrivileged)
	sharedTag := privileged
	sharedTag.Tags = kaniko.Tags
	endpoint := labcontract.Endpoint{Name: labcontract.GitLabEndpoint, Forge: labcontract.GitLab}

	for _, test := range []struct {
		name, user, tag, gap string
		pools                labcontract.Runners
		kaniko, invalid      bool
	}{
		{name: "profiled Kaniko", pools: labcontract.Runners{ordinary, kaniko}, kaniko: true, tag: "kaniko-userns"},
		{name: "no privileged fallback", pools: labcontract.Runners{ordinary, privileged}, kaniko: true, gap: "job profile kaniko-userns"},
		{name: "Buildah", pools: labcontract.Runners{ordinary, kaniko, privileged}, tag: "privileged"},
		{name: "profile governs UID", pools: labcontract.Runners{ordinary, kaniko}, kaniko: true, user: "65532:0", invalid: true},
		{name: "ambiguous build tag", pools: labcontract.Runners{ordinary, kaniko, sharedTag}, kaniko: true, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			endpoint := endpoint
			endpoint.Runners = test.pools

			pools, gap, err := gitLabReleasePools(endpoint, test.kaniko, test.user, "")
			if pools.BuildLabel() != test.tag || (test.gap == "" && gap != "") || !strings.Contains(gap, test.gap) ||
				(test.invalid && !errors.Is(err, errs.ErrValidation)) || (!test.invalid && err != nil) {
				t.Fatalf("tag %q, gap %q, error %v", pools.BuildLabel(), gap, err)
			}
		})
	}

	ordinary.JobBackend, ordinary.JobProfile = labcontract.JobBackendPodman, ""
	privileged.JobBackend, privileged.JobProfile = labcontract.JobBackendPodman, ""
	endpoint.Runners = labcontract.Runners{ordinary, privileged}

	pools, gap, err := gitLabReleasePools(endpoint, true, "65532:0", "")
	if err != nil || gap != "" || pools.BuildLabel() != "privileged" {
		t.Fatalf("legacy Kaniko: tag %q, gap %q, error %v", pools.BuildLabel(), gap, err)
	}
}

// The evidence line names each pool's backend and profile, "none" for a
// pool without one, and the build pool only where the builds have one.
func TestCellPools_Evidence(t *testing.T) {
	t.Parallel()

	ordinary := CellPools{Jobs: labcontract.RunnerPool{JobBackend: labcontract.JobBackendDinD}}
	if got := ordinary.evidence(); got != "job_backend=dind job_profile=none" {
		t.Errorf("ordinary: %q", got)
	}

	profiled := CellPools{Jobs: profilePool(labcontract.JobProfileRestrictedV2), Builds: profilePool(labcontract.JobProfileKanikoUserns), HasBuilds: true}
	if got := profiled.evidence(); got != "job_backend=kubernetes job_profile=restricted-v2 build_job_backend=kubernetes build_job_profile=kaniko-userns" {
		t.Errorf("profiled: %q", got)
	}
}

// A job container's --user and credentials: are found, by file and line,
// --user also on a line of a block or folded options: value; other options,
// an image and the keys after options: are not.
func TestProfiledPoolFindings_NameWhatAProfiledPoolCannotApply(t *testing.T) {
	t.Parallel()

	findings := ProfiledPoolFindings(map[string]string{
		"b.yml": "jobs:\n  a:\n    container:\n      image: x\n      options: --user 65532:65532\n",
		"a.yml": "jobs:\n  a:\n    container:\n      image: x\n      credentials:\n        username: u\n      options: --cpus 2\n    env:\n      X: --user\n",
		"c.yml": "jobs:\n  a:\n    container:\n      options: >-\n        --cpus 2\n\n        --user 65532\n  b:\n    container:\n      options:\n        --user 65532\n",
	})

	want := []string{"a.yml:5 gives a job container credentials:", "b.yml:5 sets --user", "c.yml:7 sets --user", "c.yml:11 sets --user"}
	if len(findings) != len(want) {
		t.Fatalf("findings %q", findings)
	}

	for i, finding := range findings {
		if !strings.HasPrefix(finding, want[i]) {
			t.Errorf("finding %q, want %q", finding, want[i])
		}
	}
}

// Every case with a job profile is a Forgejo pull request or release whose
// builder has a build profile, named for its profile and handed to its
// trial as job-profile=; its demo's Forgejo workflows ask for nothing a
// profiled pool cannot apply. restricted-v2, the lab's default, has a case
// in the small set. GitLab's first profiled row exercises its untagged gate.
func TestPreparedCases_OfAJobProfile(t *testing.T) {
	t.Parallel()

	if !slices.ContainsFunc(GitLabPreparedCases, func(c PreparedCase) bool {
		return c.Event == TrialPullRequest && c.Profile == labcontract.JobProfileRestrictedV2 && c.InSet(SetSmall)
	}) {
		t.Error("the small set has no GitLab restricted-v2 merge request")
	}

	small := false

	for _, trialCase := range ForgejoPreparedCases {
		if trialCase.Profile == "" {
			continue
		}

		small = small || (trialCase.Profile == labcontract.JobProfileRestrictedV2 && trialCase.InSet(SetSmall))

		if _, known := buildJobProfiles[trialCase.Builder]; !trialCase.Profile.Valid() || !known || (trialCase.Event != TrialPullRequest && trialCase.Event != TrialRelease) || !strings.HasSuffix(trialCase.Name(), "/"+string(trialCase.Profile)) {
			t.Errorf("%s: a profile case is a pull request or release of a known profile and builder, named for its profile", trialCase.Name())
		}

		settings, err := trialCase.Settings(map[string]string{preparedJobImagePrefix + flavorEnvKey(trialCase.JobImage): "job@sha256:1", KanikoJobImageArchiveEnv: "/k.tar"})
		if err != nil || !slices.Contains(settings, "job-profile="+string(trialCase.Profile)) {
			t.Errorf("%s: settings %q, %v", trialCase.Name(), settings, err)
		}

		if _, err := ParseTrialSettings(trialCase.Event, settings); err != nil {
			t.Errorf("%s: its trial refuses its settings: %v", trialCase.Name(), err)
		}

		workflows := map[string]string{}
		dir := filepath.Join(demoConsumerDir(reporoot.Path(t), trialCase.Demo), ".forgejo", "workflows")

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}

		for _, entry := range entries {
			body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}

			workflows[entry.Name()] = string(body)
		}

		for _, finding := range ProfiledPoolFindings(workflows) {
			t.Errorf("%s: %s", trialCase.Name(), finding)
		}
	}

	if !small {
		t.Error("the small set has no restricted-v2 case")
	}
}

// job-profile= is a pull request's or a release's, once, and names a
// published profile.
func TestParseTrialSettings_JobProfile(t *testing.T) {
	t.Parallel()

	settings, err := ParseTrialSettings(TrialRelease, []string{"job-profile=restricted-v2"})
	if err != nil || settings.JobProfile != labcontract.JobProfileRestrictedV2 {
		t.Fatalf("a release: %q, %v", settings.JobProfile, err)
	}

	for name, refused := range map[string]struct {
		event string
		words []string
	}{
		"unknown profile":      {TrialPullRequest, []string{"job-profile=anyuid"}},
		"twice":                {TrialPullRequest, []string{"job-profile=restricted-v2", "job-profile=restricted-v3"}},
		"a lifecycle's":        {TrialLifecycle, []string{"job-profile=restricted-v2", "CI_JOB_IMAGE=r/j@sha256:" + strings.Repeat("1", 64)}},
		"a snapshot's":         {TrialSnapshot, []string{"job-profile=restricted-v2"}},
		"no profile is a name": {TrialRelease, []string{"job-profile="}},
	} {
		if _, err := ParseTrialSettings(refused.event, refused.words); !errors.Is(err, errs.ErrValidation) {
			t.Errorf("%s: %v, want it refused", name, err)
		}
	}
}
