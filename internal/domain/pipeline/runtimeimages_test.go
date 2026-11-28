// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline_test

import (
	"encoding/json"
	"strings"
	"testing"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/stretchr/testify/require"
)

func runtimePolicy() pipeline.RuntimeImagesInput {
	return pipeline.RuntimeImagesInput{
		Images:        []domaincontainer.RuntimeImage{{Target: "base", Name: "runtime-base", Archs: []string{"amd64", "arm64"}}, {Target: "android", Name: "runtime-android", Archs: []string{"amd64"}}},
		Architectures: []string{"amd64", "arm64"}, Namespace: "registry.example/acme",
		SourceSHA: strings.Repeat("a", 40), CheckedOutSHA: strings.Repeat("a", 40), RunID: "123-2", Ref: "refs/heads/main",
	}
}

func TestRuntimePlansUseSharedNativeContractWithoutWeakeningReleaseTags(t *testing.T) {
	in := runtimePolicy()
	plan, err := pipeline.PlanRuntimeImages(in)
	require.NoError(t, err)
	require.Len(t, plan.Publications, 2)
	require.Len(t, plan.Publications[0].Plan.Builds, 2)
	require.Len(t, plan.Publications[1].Plan.Builds, 1)
	require.Equal(t, "registry.example/acme/runtime-base", plan.Publications[0].Repository)
	require.Equal(t, "123-2-aaaaaaaaaaaa", plan.Publications[0].Tag)
	require.Equal(t, "staging-123-2-aaaaaaaaaaaa", plan.Publications[0].Plan.Images[0].CandidateTag)
	body, err := json.Marshal(plan)
	require.NoError(t, err)
	projected, err := pipeline.ReadRuntimeImagesPlan(body, "base", plan.Publications[0].Repository, plan.Publications[0].Tag, in.SourceSHA)
	require.NoError(t, err)
	require.Equal(t, plan.Publications[0].Plan, projected)
	_, err = pipeline.PlanReleaseImages([]pipeline.PlannedContainer{{Name: "app"}}, pipeline.ReleaseImagesInput{ReleaseTag: plan.Publications[0].Tag})
	require.ErrorContains(t, err, "must be vMAJOR.MINOR.PATCH")
	// Rerunning one source produces new candidates, not mutable staging bytes
	// that an earlier successful native smoke job could accidentally qualify.
	in.RunID = "123-3"
	rebuilt, err := pipeline.PlanRuntimeImages(in)
	require.NoError(t, err)
	require.NotEqual(t, plan.Publications[0].Tag, rebuilt.Publications[0].Tag)
}

func TestRuntimePlanAdmissionBindsFullPolicyAndIndependentExpectations(t *testing.T) {
	for name, change := range map[string]func(*pipeline.RuntimeImagesInput){
		"checkout":  func(in *pipeline.RuntimeImagesInput) { in.CheckedOutSHA = strings.Repeat("b", 40) },
		"branch":    func(in *pipeline.RuntimeImagesInput) { in.Ref = "refs/heads/other" },
		"run":       func(in *pipeline.RuntimeImagesInput) { in.RunID = "123" },
		"namespace": func(in *pipeline.RuntimeImagesInput) { in.Namespace = "registry.example/acme:tag" },
		"unselected target": func(in *pipeline.RuntimeImagesInput) {
			in.Architectures = []string{"arm64"}
			in.Images[1].Archs = []string{"s390x"}
		},
		"channel":     func(in *pipeline.RuntimeImagesInput) { in.Channel = "bad/channel"; in.BuildStamp = "20261126-000000" },
		"release-ref": func(in *pipeline.RuntimeImagesInput) { in.ReleaseTag = "v1.2.3" },
	} {
		t.Run(name, func(t *testing.T) {
			in := runtimePolicy()
			change(&in)
			_, err := pipeline.PlanRuntimeImages(in)
			require.Error(t, err)
		})
	}

	in := runtimePolicy()
	plan, err := pipeline.PlanRuntimeImages(in)
	require.NoError(t, err)

	for _, mutate := range []func(*pipeline.RuntimeImagesPlan){
		func(p *pipeline.RuntimeImagesPlan) { p.Publications[0].Plan.Builds[0].Context = "../foreign" },
		func(p *pipeline.RuntimeImagesPlan) { p.Publications[1].Plan.Images[0].Scan = false },
		func(p *pipeline.RuntimeImagesPlan) {
			p.Publications[0].PromotionTags = append(p.Publications[0].PromotionTags, "unreviewed")
		},
	} {
		copyPlan, err := pipeline.PlanRuntimeImages(in)
		require.NoError(t, err)
		mutate(&copyPlan)
		body, err := json.Marshal(copyPlan)
		require.NoError(t, err)
		_, err = pipeline.ReadRuntimeImagesPlan(body, "base", plan.Publications[0].Repository, plan.Publications[0].Tag, in.SourceSHA)
		require.Error(t, err)
	}

	body, err := json.Marshal(plan)
	require.NoError(t, err)

	for _, expected := range []struct{ target, repo, tag, sha string }{
		{"android", plan.Publications[0].Repository, plan.Publications[0].Tag, in.SourceSHA},
		{"base", "registry.example/foreign/runtime", plan.Publications[0].Tag, in.SourceSHA},
		{"base", plan.Publications[0].Repository, "123-1-aaaaaaaaaaaa", in.SourceSHA},
		{"base", plan.Publications[0].Repository, plan.Publications[0].Tag, strings.Repeat("b", 40)},
	} {
		_, err := pipeline.ReadRuntimeImagesPlan(body, expected.target, expected.repo, expected.tag, expected.sha)
		require.Error(t, err)
	}
}

func TestRuntimePromotionTagPolicies(t *testing.T) {
	in := runtimePolicy()
	in.Weekly, in.Channel, in.BuildStamp = true, "v0.90.0-pre", "20261126-120000"
	plan, err := pipeline.PlanRuntimeImages(in)
	require.NoError(t, err)
	require.Equal(t, []string{"sha-" + in.SourceSHA, "weekly", "v0.90.0-pre", "v0.90.0-pre-20261126-120000"}, plan.Publications[0].PromotionTags)
	in = runtimePolicy()
	in.ReleaseTag, in.Ref = "v1.2.3", "refs/tags/v1.2.3"
	plan, err = pipeline.PlanRuntimeImages(in)
	require.NoError(t, err)
	require.Equal(t, []string{"sha-" + in.SourceSHA, "v1.2.3", "v1.2", "v1"}, plan.Publications[0].PromotionTags)
	in.ReleaseTag, in.Ref = "v1.2.3-rc.1", "refs/tags/v1.2.3-rc.1"
	plan, err = pipeline.PlanRuntimeImages(in)
	require.NoError(t, err)
	require.Equal(t, []string{"sha-" + in.SourceSHA, "v1.2.3-rc.1"}, plan.Publications[0].PromotionTags)
}

func TestGitHubRuntimeAliasCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, branch, release, channel string
		weekly                         bool
		want                           []string
	}{
		{name: "branch", branch: "release/runtime", want: []string{"release-runtime", "sha-aaaaaaa"}},
		{name: "weekly", branch: "main", weekly: true, want: []string{"weekly", "main"}},
		{name: "duplicate", branch: "weekly", weekly: true, want: []string{"weekly"}},
		{name: "channel", branch: "main", channel: "v0.90.0-pre", want: []string{"v0.90.0-pre", "v0.90.0-pre-20261126-120000", "main", "sha-aaaaaaa"}},
		{name: "stable", release: "v1.2.3", want: []string{"v1.2.3", "v1.2", "v1"}},
		{name: "prerelease", release: "v1.2.3-rc.1", want: []string{"v1.2.3-rc.1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := runtimePolicy()
			in.AliasPolicy = "github"

			in.Weekly = tc.weekly
			if tc.branch != "" {
				in.PublicationBranch = tc.branch
				in.Ref = "refs/heads/" + tc.branch
			}

			if tc.release != "" {
				in.ReleaseTag = tc.release
				in.Ref = "refs/tags/" + tc.release
			}

			if tc.channel != "" {
				in.Channel = tc.channel
				in.BuildStamp = "20261126-120000"
			}

			plan, err := pipeline.PlanRuntimeImages(in)
			require.NoError(t, err)
			require.Equal(t, tc.want, plan.Publications[0].PromotionTags)
		})
	}
}
