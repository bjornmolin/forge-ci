// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

const preparedRowsFixtureEnv = "FORGE_CI_TEST_PREPARED_ROWS_FIXTURE"

// The patterns a focused run is split into, by what its pattern selects.
var preparedRowRunCases = []struct {
	name, forge, run string
	want             []string
}{
	{"a lane", forgeGitLab, "^TestGitLabRelease_ConsumerTrial$/^release-variants$", []string{
		"^TestGitLabRelease_ConsumerTrial$/^release-variants$/^hello-go-cli$/^release$/^buildah$/^prerelease$/^(public|private)$",
		"^TestGitLabRelease_ConsumerTrial$/^release-variants$/^hello-go-cli$/^release$/^buildah$/^retention$/^(public|private)$",
		"^TestGitLabRelease_ConsumerTrial$/^release-variants$/^hello-npm-service$/^release$/^buildah$/^(public|private)$",
	}},
	{"a lane of many rows", forgeForgejo, "^TestForgejoLayer_ConsumerTrial$/^release-variants$", nil},
	{"one row", forgeGitLab, "TestGitLabLayer_Snapshot/snapshot/hello-monorepo/snapshot/buildah", []string{
		"^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^(public|private)$",
	}},
	{"one visibility of a row", forgeGitLab, "^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^public$", []string{
		"^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^(public)$",
	}},
	{"one visibility of an option row", forgeGitLab, "^TestGitLabRelease_ConsumerTrial$/^release-variants$/^hello-go-cli$/^release$/^buildah$/^retention$/^private$", []string{
		"^TestGitLabRelease_ConsumerTrial$/^release-variants$/^hello-go-cli$/^release$/^buildah$/^retention$/^(private)$",
	}},
	{"below a visibility", forgeGitLab, "^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^private$/^gate$", []string{
		"^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^(private)$/^gate$",
	}},
	{"tests in one group", forgeGitLab, "^(TestGitLabLayer_Snapshot|TestGitLabRelease_ConsumerTrial)$/^release-variants$/hello-go-cli/release/buildah/^prerelease$", []string{
		"^TestGitLabRelease_ConsumerTrial$/^release-variants$/^hello-go-cli$/^release$/^buildah$/^prerelease$/^(public|private)$",
	}},
	{"two visibilities of a row, each an alternative", forgeGitLab, "^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^public$|^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^private$", []string{
		"^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^(public)$|^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^(private)$",
	}},
	{"alternatives that select one row alike", forgeGitLab, "^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$|TestGitLabLayer_Snapshot/snapshot/hello-monorepo/snapshot/buildah", []string{
		"^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^(public|private)$",
	}},
	{"a row and a lane, each an alternative", forgeGitLab, "^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^public$|^TestGitLabRelease_ConsumerTrial$/^release-variants$", []string{
		"^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^(public)$",
		"^TestGitLabRelease_ConsumerTrial$/^release-variants$/^hello-go-cli$/^release$/^buildah$/^prerelease$/^(public|private)$",
		"^TestGitLabRelease_ConsumerTrial$/^release-variants$/^hello-go-cli$/^release$/^buildah$/^retention$/^(public|private)$",
		"^TestGitLabRelease_ConsumerTrial$/^release-variants$/^hello-npm-service$/^release$/^buildah$/^(public|private)$",
	}},
	{"a scenario", forgeGitLab, "^TestGitLabRelease_MinimalSignedArtifacts$", nil},
	{"no lane of the table", forgeGitLab, "^TestGitLabLayer_Snapshot$/^lifecycle$", nil},
	{"another forge's test", forgeForgejo, "^TestGitLabLayer_Snapshot$/^snapshot$", nil},
}

func TestPreparedRowRuns_SelectTheRowsOfTheTables(t *testing.T) {
	t.Parallel()

	for _, tc := range preparedRowRunCases {
		rows, err := preparedRowRuns(tc.forge, tc.run, SetFull, "")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}

		if tc.name == "a lane of many rows" {
			lane := slices.DeleteFunc(slices.Clone(PreparedCases(tc.forge)), func(c PreparedCase) bool { return c.Lane != LaneReleaseVariants })
			if len(rows) != len(lane) || len(rows) < 3 {
				t.Errorf("%s: %d rows of %d cases", tc.name, len(rows), len(lane))
			}

			continue
		}

		if !slices.Equal(rows, tc.want) {
			t.Errorf("%s: rows\n%s\nwant\n%s", tc.name, strings.Join(rows, "\n"), strings.Join(tc.want, "\n"))
		}
	}

	if _, err := preparedRowRuns(forgeGitLab, "^Test(GitLab$", SetFull, ""); !errors.Is(err, errs.ErrValidation) {
		t.Errorf("a pattern that is no regular expression: %v", err)
	}
}

// A pattern that names a table's test and goes on to select no row of it is
// a usage error that names the pattern: Go would pass the test with no case
// in it. A test of no table, a table's test alone and a test of another
// forge are left to the run, as is every pattern that selects a row.
func TestNoRowOfATable_RefusesAPatternThatSelectsNone(t *testing.T) {
	t.Parallel()

	for _, run := range []string{
		"^TestGitLabLayer_Snapshot$/^lifecycle$",
		"^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^internal$",
		"^TestGitLabLayer_Snapshot$/^snapshot$/^hello-monorepo$/^snapshot$/^buildah$/^public$|^TestGitLabLayer_Snapshot$/^snapshot$/^no-such-demo$",
	} {
		if err := noRowOfATable(forgeGitLab, run); !errors.Is(err, errs.ErrUsage) || !strings.Contains(err.Error(), fmt.Sprintf("%q", run)) {
			t.Errorf("%s: %v, want a usage error naming the pattern", run, err)
		}
	}

	for _, run := range []string{"^TestGitLabRelease_MinimalSignedArtifacts$/^private$", "^TestGitLabLayer_Snapshot$", "TestGitLabLayer_Snap/^lifecycle$"} {
		if err := noRowOfATable(forgeGitLab, run); err != nil {
			t.Errorf("%s: %v", run, err)
		}
	}

	for _, tc := range preparedRowRunCases {
		if err := noRowOfATable(tc.forge, tc.run); (err == nil) != (tc.name != "no lane of the table") {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// Go's own -run decides what a pattern runs. The rows of a pattern, each run
// as a process, run the leaves the pattern runs in one process: every one of
// them once, and each process the leaves of one case.
func TestPreparedRowRuns_RunWhatThePatternRuns(t *testing.T) {
	t.Parallel()

	for _, tc := range preparedRowRunCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rows, err := preparedRowRuns(tc.forge, tc.run, SetFull, "")
			if err != nil {
				t.Fatal(err)
			}

			var ran []string

			for _, row := range rows {
				leaves := preparedRowsFixtureLeaves(t, tc.forge, row)
				if len(leaves) == 0 {
					t.Errorf("%s runs nothing", row)
				}

				for _, leaf := range leaves {
					if leaf[:strings.LastIndex(leaf, "/")] != leaves[0][:strings.LastIndex(leaves[0], "/")] {
						t.Errorf("%s runs %s beside %s", row, leaf, leaves[0])
					}
				}

				ran = append(ran, leaves...)
			}

			slices.Sort(ran)

			if want := preparedRowsFixtureLeaves(t, tc.forge, tc.run); !slices.Equal(ran, want) {
				t.Errorf("the rows run\n%s\nthe pattern runs\n%s", strings.Join(ran, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// preparedRowsFixtureLeaves are the leaves of forge's table that this test
// binary runs for a -run pattern, sorted. The fixture's own name is one more
// level, at the head of each alternative of the pattern.
func preparedRowsFixtureLeaves(t *testing.T, forge, run string) []string {
	t.Helper()

	filters, err := runFilters(run)
	if err != nil {
		t.Fatal(err)
	}

	alternatives := make([]string, 0, len(filters))

	for _, filter := range filters {
		levels := []string{"^TestLiveTest_PreparedRowsFixture$"}
		for _, level := range filter {
			levels = append(levels, level.String())
		}

		alternatives = append(alternatives, strings.Join(levels, "/"))
	}

	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run", strings.Join(alternatives, "|"))

	command.Env = append(os.Environ(), preparedRowsFixtureEnv+"="+forge)

	output, err := command.Output()
	if err != nil {
		t.Fatalf("%s: %v\n%s", run, err, output)
	}

	var leaves []string

	for line := range strings.SplitSeq(string(output), "\n") {
		if leaf, isLeaf := strings.CutPrefix(line, "leaf TestLiveTest_PreparedRowsFixture/"); isLeaf {
			leaves = append(leaves, leaf)
		}
	}

	slices.Sort(leaves)

	return leaves
}

// TestLiveTest_PreparedRowsFixture has the subtests the live tests of a forge's table
// have, <test>/<case name>/<visibility>, and nothing in them: each leaf
// prints its name.
func TestLiveTest_PreparedRowsFixture(t *testing.T) {
	forge := os.Getenv(preparedRowsFixtureEnv)

	var tests []string

	for _, c := range PreparedCases(forge) {
		if test := PreparedCaseTest(forge, c.Event); !slices.Contains(tests, test) {
			tests = append(tests, test)
		}
	}

	for _, test := range tests {
		t.Run(test, func(t *testing.T) {
			for _, c := range PreparedCases(forge) {
				if PreparedCaseTest(forge, c.Event) != test {
					continue
				}

				t.Run(c.Name(), func(t *testing.T) {
					for _, visibility := range []string{visibilityPublic, visibilityPrivate} {
						t.Run(visibility, func(t *testing.T) { fmt.Println("leaf " + t.Name()) })
					}
				})
			}
		})
	}
}

// A row whose runner pool the endpoint the run drives does not publish is
// left out with the reason, and the rest of what the pattern selects runs;
// a pattern of left-out rows alone is refused with the reasons. A delta run
// leaves out only rows of its own delta. Once the endpoint publishes the
// pool, the row runs.
func TestPoolGap_GitLabMediumReleaseNeedsBothProfiles(t *testing.T) {
	t.Parallel()

	i := slices.IndexFunc(GitLabPreparedCases, func(c PreparedCase) bool {
		return c.Event == TrialRelease && c.Set == SetMedium && c.Profile == labcontract.JobProfileRestrictedV2
	})
	if i < 0 {
		t.Fatal("no profiled GitLab release in the medium set")
	}

	row := GitLabPreparedCases[i]
	ordinary := profilePool(labcontract.JobProfileRestrictedV2)
	ordinary.Tags, ordinary.Exclusive = nil, false
	baseline := ordinary
	baseline.JobProfile = labcontract.JobProfileBaseline

	kaniko := profilePool(labcontract.JobProfileKanikoUserns)
	for _, test := range []struct {
		pools labcontract.Runners
		gap   string
	}{
		{labcontract.Runners{baseline, kaniko}, "not restricted-v2"},
		{labcontract.Runners{ordinary}, "job profile kaniko-userns"},
		{labcontract.Runners{ordinary, kaniko}, ""},
	} {
		endpoints := map[provider.ForgeAPI]labcontract.Endpoint{provider.ForgeGitLab: {
			Name: labcontract.GitLabEndpoint, Forge: labcontract.GitLab, Runners: test.pools,
		}}

		gap, err := poolGap(endpoints, forgeGitLab, row)
		if err != nil || !strings.Contains(gap, test.gap) || (test.gap == "" && gap != "") {
			t.Errorf("pool gap = %q, %v; want %q", gap, err, test.gap)
		}
	}
}

func TestFocusedRowRuns_LeaveOutRowsWhosePoolTheLabDoesNotPublish(t *testing.T) {
	const (
		pattern = "^TestForgejoLayer_ConsumerTrial$/^private$/^hello-go-cli$/^pull-request$/^kaniko$"
		row     = "TestForgejoLayer_ConsumerTrial/private/hello-go-cli/pull-request/kaniko/restricted-v2"
	)

	arrangeArbinelContract(t)
	t.Setenv(labcontract.EndpointsEnv, forgeForgejo)
	t.Setenv(liveSetEnv, SetSmall)
	t.Setenv(liveAfterEnv, "")

	rows, leftOut, err := FocusedRowRuns(pattern)
	if err != nil || len(rows) != 1 || strings.Contains(rows[0], "restricted-v2") {
		t.Fatalf("rows %q, %v; want the ordinary row alone", rows, err)
	}

	if len(leftOut) != 1 || leftOut[0].Row != row ||
		!strings.Contains(leftOut[0].Reason, "endpoint forgejo publishes no restricted runner pool with job profile restricted-v2") ||
		!strings.Contains(leftOut[0].Reason, "K3S_FORGEJO_JOB_PROFILES") {
		t.Fatalf("left out %+v", leftOut)
	}

	if got := leftOut[0].String(); !strings.HasPrefix(got, liveLeftOutPrefix+row+": endpoint forgejo") {
		t.Errorf("the log line %q", got)
	}

	if _, _, err := FocusedRowRuns(pattern + "/^restricted-v2$"); !errors.Is(err, errs.ErrUsage) || !strings.Contains(err.Error(), row+": endpoint forgejo") {
		t.Errorf("a pattern of the left-out row alone: %v, want it refused with the reason", err)
	}

	t.Setenv(liveSetEnv, SetMedium)
	t.Setenv(liveAfterEnv, SetSmall)

	if _, leftOut, err := FocusedRowRuns("^TestForgejoLayer_ConsumerTrial$/^private$/^hello-go-cli$"); err != nil || len(leftOut) != 0 {
		t.Errorf("medium after small leaves out %+v, %v; the small set's row is not its", leftOut, err)
	}

	published := replaceInFixture(t, composeFixtureBody(t),
		`{"role": "privileged", "platform": "linux/amd64", "job_backend": "podman", "tags": ["privileged"], "exclusive": true}`,
		`{"role": "privileged", "platform": "linux/amd64", "job_backend": "podman", "tags": ["privileged"], "exclusive": true},
        {"role": "restricted", "platform": "linux/amd64", "job_backend": "kubernetes", "job_profile": "restricted-v2", "tags": ["restricted-v2"], "exclusive": true}`)
	setCurrentContract(t, writeContract(t, withOwnedCA(t, published)))
	t.Setenv(liveSetEnv, SetSmall)
	t.Setenv(liveAfterEnv, "")

	if rows, _, err := FocusedRowRuns(pattern); err != nil || len(rows) != 2 || !strings.Contains(rows[1], "/^restricted-v2$/") {
		t.Errorf("published: rows %q, %v; want both", rows, err)
	}
}

// Where the endpoint's ordinary pool has a job profile, an ordinary row that
// builds images needs its builder's build pool as a profiled row does: a
// kaniko release is left out before the run with the remedy that publishes
// kaniko-userns, and a pull request, which builds none, runs.
func TestFocusedRowRuns_LeaveOutOrdinaryRowsWhoseBuildPoolIsMissing(t *testing.T) {
	profiled := replaceInFixture(t, composeFixtureBody(t),
		`{"role": "restricted", "platform": "linux/amd64", "job_backend": "podman", "tags": ["ubuntu-latest"], "exclusive": false}`,
		`{"role": "restricted", "platform": "linux/amd64", "job_backend": "kubernetes", "job_profile": "restricted-v2", "tags": ["ubuntu-latest", "restricted-v2"], "exclusive": false}`)
	setCurrentContract(t, writeContract(t, withOwnedCA(t, profiled)))
	t.Setenv(labcontract.EndpointsEnv, forgeForgejo)
	t.Setenv(liveSetEnv, SetFull)
	t.Setenv(liveAfterEnv, "")

	rows, leftOut, err := FocusedRowRuns("^TestForgejoLayer_ConsumerTrial$/^private$/^hello-go-cli$/^(pull-request|release)$/^kaniko$")
	if err != nil || len(rows) == 0 || slices.ContainsFunc(rows, func(row string) bool { return strings.Contains(row, "/^release$/") }) {
		t.Fatalf("rows %q, %v; want the pull requests alone", rows, err)
	}

	ordinary := slices.IndexFunc(leftOut, func(row LeftOutRow) bool {
		return row.Row == "TestForgejoLayer_ConsumerTrial/private/hello-go-cli/release/kaniko"
	})
	if ordinary < 0 || !strings.Contains(leftOut[ordinary].Reason, "no restricted runner pool with job profile kaniko-userns") ||
		!strings.Contains(leftOut[ordinary].Reason, "K3S_PRIVILEGED_DIND_ACK=trusted-local-fixtures forge-labctl runners reconcile-k3s forgejo") ||
		strings.Contains(leftOut[ordinary].Reason, "K3S_FORGEJO_JOB_BACKENDS") {
		t.Errorf("left out %+v", leftOut)
	}
}
func TestSelectsPreparedCaseRejectsShorterPrefix(t *testing.T) {
	const (
		scenario = "TestGitLabLayer_ConsumerTrial"
		pattern  = "^TestGitLabLayer_ConsumerTrial$/^private$/^hello-go-cli$/^pull-request$/^kaniko$/^restricted-v2$/^private$"
	)

	c := PreparedCase{Lane: LanePrivate, Demo: "hello-go-cli", Event: TrialPullRequest, Builder: ImageBuilderKaniko, Set: SetSmall}
	if got, err := SelectsPreparedCase(pattern, scenario, c); err != nil || got {
		t.Fatalf("unprofiled prefix selected: %t, %v", got, err)
	}

	c.Profile = "restricted-v2"
	if got, err := SelectsPreparedCase(pattern, scenario, c); err != nil || !got {
		t.Fatalf("profiled case not selected: %t, %v", got, err)
	}
}
