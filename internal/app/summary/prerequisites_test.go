// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	appsummary "github.com/diggsweden/forge-ci/internal/app/summary"
	"github.com/diggsweden/forge-ci/internal/domain/git"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	domainsummary "github.com/diggsweden/forge-ci/internal/domain/summary"
)

// fakeGitInfo is an in-memory gitInfoOps for prerequisites-summary tests.
type fakeGitInfo struct {
	calls      []string
	contexts   []context.Context
	taggerName string
	taggerDate string
	tagMessage string
	tagBody    string
	tagErr     error
	commit     git.CommitInfo
}

func (f *fakeGitInfo) TaggerInfo(ctx context.Context, tag string) (git.TaggerInfo, error) {
	f.calls = append(f.calls, "tagger "+tag)
	f.contexts = append(f.contexts, ctx)

	return git.TaggerInfo{Tagger: f.taggerName, Date: f.taggerDate}, nil
}
func (f *fakeGitInfo) TagMessage(ctx context.Context, tag string) (string, error) {
	f.calls = append(f.calls, "message "+tag)
	f.contexts = append(f.contexts, ctx)

	return f.tagMessage, nil
}
func (f *fakeGitInfo) CatFileTag(ctx context.Context, tag string) (string, error) {
	f.calls = append(f.calls, "body "+tag)
	f.contexts = append(f.contexts, ctx)

	return f.tagBody, f.tagErr
}
func (f *fakeGitInfo) CommitInfo(ctx context.Context, sha string) (git.CommitInfo, error) {
	f.calls = append(f.calls, "commit "+sha)
	f.contexts = append(f.contexts, ctx)

	return f.commit, nil
}

func TestPrerequisites_TagSection(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}
	gitr := &fakeGitInfo{
		taggerName: "Bot <bot@example.invalid>",
		taggerDate: "2026-05-10",
		tagMessage: "Release v1.0.0\nTAG-BODY-CANARY",
		tagBody:    "-----BEGIN PGP SIGNATURE-----\n…\n",
		commit: git.CommitInfo{
			Author:  "Author <author@example.invalid>",
			Date:    "2026-05-09",
			Message: "fix: bug",
			Body:    "tree abc\nparent def\nauthor Author\n",
		},
	}

	ctx := context.WithValue(t.Context(), metadataContextKey{}, "tag-metadata-context")

	err := appsummary.Prerequisites(ctx, sink, gitr, appsummary.PrerequisitesSummaryInput{
		TagName:         "v1.0.0",
		CommitSHA:       "abcdef0123",
		RefType:         provider.RefTypeTag,
		HasReleaseToken: true,
		JobStatus:       domainsummary.ResultSuccess,
		Now:             fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	for _, want := range []string{
		"<summary>Checks, tag, commit, configuration and secrets</summary>",
		"## 🏷️ Release Tag",
		"- **Tag:** `v1.0.0`",
		"- **Type:** tag",
		"- **Tagger:** Bot &#60;bot&#64;example.invalid&#62;", // literal text, displayed unchanged
		"- **Tag Date:** 2026-05-10",
		"- **Tag Signature:** GPG signed",
		"- **Tag Message:** Release v1.0.0", // first line only
		"## 📦 Tagged Commit",
		"- **SHA:** `abcdef0123`",
		"- **Author:** Author &#60;author&#64;example.invalid&#62;",
		"- **Message:** fix&#58; bug\n",
		"- **Date:** 2026-05-09",
		"# ✓ Release request checks passed",
		"| Release Type | 🎯 Stable | Production release |",
		"| Release Token | ✓ Pass | Valid GitHub token |",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q\nfull:\n%s", want, body)
		}
	}

	if strings.Contains(body, "TAG-BODY-CANARY") || !strings.Contains(body, "- **Tag Message:** Release v1.0.0\n") || !strings.Contains(body, "- **Signature:** Not signed\n") {
		t.Fatalf("incorrect metadata lines:\n%s", body)
	}

	if !slices.Equal(gitr.calls, []string{"tagger v1.0.0", "message v1.0.0", "body v1.0.0", "commit abcdef0123"}) {
		t.Fatalf("metadata calls=%v", gitr.calls)
	}

	for _, got := range gitr.contexts {
		if got != ctx {
			t.Fatal("metadata context not forwarded")
		}
	}
}

func TestPrerequisites_PrereleaseTags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		tag    string
		policy string
		want   string
	}{
		{name: "rc", tag: "v1.0.0-rc.2", want: "| Release Type | 🚧 Pre-release | `rc` version |"},
		{name: "alpha", tag: "v1.0.0-alpha", want: "| Release Type | 🚧 Pre-release | `alpha` version |"},
		{name: "fork_build", tag: "v1.0.0-acme.1", policy: "fork:acme", want: "| Release Type | 🎯 Stable | Production release |"},
		{name: "fork_build_without_its_policy", tag: "v1.0.0-acme.1", policy: "stable-prerelease", want: "| Release Type | 🚧 Pre-release | `acme` version |"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			sink := &fakeSummarySink{}

			err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
				TagName:       testCase.tag,
				ReleasePolicy: testCase.policy,
				RefType:       provider.RefTypeTag,
				Now:           fixedNow(),
			})
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(sink.buf.String(), testCase.want) {
				t.Errorf("expected prerelease row %q:\n%s", testCase.want, sink.buf.String())
			}
		})
	}
}

func TestPrerequisites_SnapshotSkipsSignerAllowlist(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
		TagName:                  "v1.0.0-SNAPSHOT",
		RefType:                  provider.RefTypeTag,
		RequireAllowlistedSigner: true,
		Now:                      fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(sink.buf.String(), "| Signer Allowlist | − Skip | SNAPSHOT release (bypasses gate) |") {
		t.Errorf("expected SNAPSHOT skip row:\n%s", sink.buf.String())
	}
}

func TestPrerequisites_GPGSecretsGatedByFlag(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
		TagName:                 "v1.0.0",
		RefType:                 provider.RefTypeTag,
		SignArtifacts:           true,
		HasReleaseGPGPrivateKey: true,
		HasReleaseGPGPassphrase: false,
		HasReleaseGPGPublicKey:  true,
		Now:                     fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	for _, want := range []string{
		"| RELEASE_GPG_PRIVATE_KEY | Sign commits/artifacts | ✓ Available |",
		"| RELEASE_GPG_PASSPHRASE | GPG passphrase | ✗ Missing |",
		"| RELEASE_GPG_PUBLIC_KEY | GPG verification | ✓ Available |",
		"| **GPG Signing** | Enabled |",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q\nfull:\n%s", want, body)
		}
	}
}

func TestPrerequisites_SignArtifactsFalseHidesGPG(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
		TagName:       "v1.0.0",
		RefType:       provider.RefTypeTag,
		SignArtifacts: false,
		Now:           fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(sink.buf.String(), "RELEASE_GPG_PRIVATE_KEY") {
		t.Errorf("GPG secrets should be hidden when SignArtifacts=false: %s", sink.buf.String())
	}
}

func TestPrerequisites_PublishToTargets(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
		TagName:                 "v1.0.0",
		RefType:                 provider.RefTypeTag,
		PublishTo:               "maven-central,forge-packages",
		HasMavenCentralUsername: true,
		HasMavenCentralPassword: true,
		Now:                     fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	for _, want := range []string{
		"| MAVEN_CENTRAL_USERNAME | Maven Central auth | ✓ Available |",
		"| MAVEN_CENTRAL_PASSWORD | Maven Central auth | ✓ Available |",
		"| Maven Central | ✓ Pass | Credentials configured |",
		"| Forge Packages | ✓ Pass | Using forge token |",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q\nfull:\n%s", want, body)
		}
	}
	// NPM not in PublishTo → no NPM rows.
	if strings.Contains(body, "NPM_TOKEN") {
		t.Errorf("NPM_TOKEN should not appear when PublishTo doesn't include npmjs: %s", body)
	}
}

func TestPrerequisites_ConfigPlanDerivesConfiguration(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
		TagName:                 "v1.0.0",
		RefType:                 provider.RefTypeTag,
		ConfigPlanJSON:          prerequisitesPlanJSON(t, prerequisitesConfigPlan(t)),
		HasMavenCentralUsername: true,
		HasMavenCentralPassword: true,
		Now:                     fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	for _, want := range []string{
		"| **Project Types** | maven,npm |",
		"| **Build Types** | application,library |",
		"| MAVEN_CENTRAL_USERNAME | Maven Central auth | ✓ Available |",
		"| Forge Packages | ✓ Pass | Using forge token |",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q\nfull:\n%s", want, body)
		}
	}
}

func TestPrerequisites_BranchRefSkipsTagSections(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
		TagName: "main",
		RefType: provider.RefTypeBranch,
		Now:     fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	if strings.Contains(body, "Tagger:") {
		t.Errorf("branch ref should not show tagger line: %s", body)
	}

	if strings.Contains(body, "Semantic Version") {
		t.Errorf("branch ref should not validate semver: %s", body)
	}
}

func TestPrerequisites_FailedJobStatus(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
		TagName:   "v1.0.0",
		RefType:   provider.RefTypeTag,
		JobStatus: domainsummary.ResultFailure,
		Now:       fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(sink.buf.String(), "# ✗ Release request checks failed") {
		t.Errorf("expected failure header: %s", sink.buf.String())
	}
}

// A failed job on a forge with a guide points at that guide's Troubleshooting
// table; a local run has no guide and keeps the plain sentence.
func TestPrerequisites_FailedJobStatusNamesTheGuide(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		forge provider.ForgeAPI
		want  string
		avoid string
	}{
		{
			name:  "github",
			forge: provider.ForgeGitHub,
			want:  "https://github.com/diggsweden/forge-ci/blob/main/docs/github.md#troubleshooting",
			avoid: "Review the failed checks",
		},
		{
			name:  "forgejo",
			forge: provider.ForgeForgejo,
			want:  "https://github.com/diggsweden/forge-ci/blob/main/docs/forgejo.md#troubleshooting",
			avoid: "Review the failed checks",
		},
		{
			name:  "local",
			forge: provider.ForgeLocal,
			want:  "Review the failed checks before attempting release.",
			avoid: "#troubleshooting",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sink := &fakeSummarySink{}

			err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
				TagName:   "v1.0.0",
				RefType:   provider.RefTypeTag,
				JobStatus: domainsummary.ResultFailure,
				Forge:     tc.forge,
				Now:       fixedNow(),
			})
			if err != nil {
				t.Fatal(err)
			}

			body := sink.buf.String()
			if !strings.Contains(body, tc.want) {
				t.Errorf("expected %q in: %s", tc.want, body)
			}

			if strings.Contains(body, tc.avoid) {
				t.Errorf("did not expect %q in: %s", tc.avoid, body)
			}
		})
	}
}

func TestPrerequisites_MissingReleaseTokenShown(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
		TagName:         "v1.0.0",
		RefType:         provider.RefTypeTag,
		HasReleaseToken: false,
		Now:             fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	if !strings.Contains(body, "| Release Token | ✗ Fail | Missing RELEASE_TOKEN |") {
		t.Errorf("missing release token row: %s", body)
	}
}

// The checks' outcomes and the request report are one report: the failed
// checks and their reasons come first, every check is listed under them.
func TestPrerequisites_ChecksOpenTheReport(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.Prerequisites(context.Background(), sink, &fakeGitInfo{}, appsummary.PrerequisitesSummaryInput{
		TagName:   "v1.0.0",
		RefType:   provider.RefTypeTag,
		JobStatus: domainsummary.ResultFailure,
		Forge:     provider.ForgeGitHub,
		Checks: &domainsummary.PrerequisiteChecks{
			Version: domainsummary.PrerequisiteChecksVersion,
			Checks: []domainsummary.PrerequisiteCheck{
				{Name: "release token", Result: domainsummary.ResultSuccess},
				{Name: "signer allowlist", Result: domainsummary.ResultFailure, Reason: "expected an allowlisted signer, got none"},
				{Name: "maven central", Result: domainsummary.ResultSkipped, Reason: "not a publish target"},
			},
			Warnings: []string{"the GPG public key is not published"},
		},
		Now: fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	for _, want := range []string{
		"# ✗ Release request checks failed\n",
		"- **Failed at:** `Check: signer allowlist`: expected an allowlisted signer, got none\n",
		"- **Next step:** Nothing was written.",
		"- **Warning:** the GPG public key is not published\n",
		"| release token | ✓ |  |\n",
		"| maven central | − | not a publish target |\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q:\n%s", want, body)
		}
	}

	if strings.Index(body, "Failed at") > strings.Index(body, "<details>") {
		t.Errorf("the verdict must come before the details:\n%s", body)
	}
}
