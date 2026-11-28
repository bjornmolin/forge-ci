// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger

import (
	"errors"
	"slices"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// TestStageDestinations_ResolvesTagsPerStage locks in the build-once / promote-many tag scheme:
// every stage (dev, staging, release) promotes to a single <base>:<stage>
// moving pointer on the same digest; the immutable :<version> is build-only.
func TestStageDestinations_ResolvesTagsPerStage(t *testing.T) {
	t.Parallel()

	base := "ghcr.io/owner/repo"
	entry := Entry{
		FinalTag:   base + ":v1.2.3",
		MovingTags: []string{base + ":rust"},
	}

	for _, tc := range []struct {
		name  string
		stage Stage
		entry Entry
		want  []stageDest
	}{
		{"release zero-value", Stage{}, entry, []stageDest{{Ref: base + ":stage-release"}}},
		{"release explicit", Stage{Name: "release"}, entry, []stageDest{{Ref: base + ":stage-release"}}},
		{"dev", Stage{Name: "dev"}, entry, []stageDest{{Ref: base + ":v1.2.3", Immutable: true}, {Ref: base + ":stage-dev"}}},
		{"stage", Stage{Name: "stage"}, entry, []stageDest{{Ref: base + ":v1.2.3", Immutable: true}, {Ref: base + ":stage-stage"}}},
		{
			"release with ledger tags → immutable final_tag + moving_tags",
			Stage{Name: "release", UseEntryReleaseTags: true},
			entry,
			[]stageDest{{Ref: base + ":v1.2.3", Immutable: true}, {Ref: base + ":rust"}},
		},
		{
			"cross-registry release with ledger tags preserves final and moving names",
			Stage{Name: "release", TargetRepo: "forge.example", UseEntryReleaseTags: true},
			entry,
			[]stageDest{{Ref: "forge.example/owner/repo:v1.2.3", Immutable: true}, {Ref: "forge.example/owner/repo:rust"}},
		},
		{
			"named stage with TargetRepo → <prefix>/<source-path> pointer",
			Stage{Name: "prod", TargetRepo: "forge.example/sovereign"},
			entry,
			[]stageDest{{Ref: "forge.example/sovereign/owner/repo:v1.2.3", Immutable: true}, {Ref: "forge.example/sovereign/owner/repo:stage-prod"}},
		},
		{
			"cross-registry release → immutable :<version> + :release, source path preserved",
			Stage{Name: "release", TargetRepo: "forge.example"},
			entry,
			[]stageDest{{Ref: "forge.example/owner/repo:v1.2.3", Immutable: true}, {Ref: "forge.example/owner/repo:stage-release"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.stage.destinations(tc.entry, "v1.2.3"); !slices.Equal(got, tc.want) {
				t.Errorf("destinations() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestStageDestinations_MultiContainerSovereigntyNoCollision locks in the fix
// for the monorepo case: two images promoted cross-registry under one target
// prefix must land on distinct <prefix>/<leaf> paths, never collapse onto one.
func TestStageDestinations_MultiContainerSovereigntyNoCollision(t *testing.T) {
	t.Parallel()

	stage := Stage{Name: "release", TargetRepo: "forge.example/sovereign"}
	apiEntry := Entry{FinalTag: "ghcr.io/org/api:v1.2.3"}
	webEntry := Entry{FinalTag: "ghcr.io/org/web:v1.2.3"}

	api := destRefs(stage.destinations(apiEntry, "v1.2.3"))
	web := destRefs(stage.destinations(webEntry, "v1.2.3"))

	wantAPI := []string{"forge.example/sovereign/org/api:v1.2.3", "forge.example/sovereign/org/api:stage-release"}
	wantWeb := []string{"forge.example/sovereign/org/web:v1.2.3", "forge.example/sovereign/org/web:stage-release"}

	if !slices.Equal(api, wantAPI) || !slices.Equal(web, wantWeb) {
		t.Fatalf("collision-free mapping broken:\n api = %v (want %v)\n web = %v (want %v)", api, wantAPI, web, wantWeb)
	}

	for _, a := range api {
		if slices.Contains(web, a) {
			t.Errorf("api and web share destination %q — images would overwrite each other", a)
		}
	}
}

func destRefs(dests []stageDest) []string {
	refs := make([]string, len(dests))
	for i, d := range dests {
		refs[i] = d.Ref
	}

	return refs
}

func TestStageIsRelease_TreatsAnEmptyStageAsRelease(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		want bool
	}{
		{"", true},
		{"release", true},
		{"dev", false},
		{"stage", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := (Stage{Name: tc.name}).IsRelease(); got != tc.want {
				t.Errorf("Stage{%q}.IsRelease() = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestStageValidate_RejectsEntryReleaseTagsOnNamedStage(t *testing.T) {
	t.Parallel()

	// UseEntryReleaseTags only has meaning on the release stage; on a named
	// stage it is a caller error rather than a silently ignored field.
	if err := (Stage{Name: "dev", UseEntryReleaseTags: true}).Validate(); err == nil {
		t.Error("named stage with UseEntryReleaseTags should be rejected")
	}

	if err := (Stage{Name: "release", UseEntryReleaseTags: true}).Validate(); err != nil {
		t.Errorf("release stage with UseEntryReleaseTags rejected: %v", err)
	}
}

// TestStageValidate_TargetRepoIsAPrefixWithoutTagOrDigest pins the shape of
// --stage-repo: a registry or registry/namespace prefix. A tag or digest on it
// would be spliced into every destination ref.
func TestStageValidate_TargetRepoIsAPrefixWithoutTagOrDigest(t *testing.T) {
	t.Parallel()

	for _, repo := range []string{"forgejo.example.com", "forgejo.example.com/owner", "localhost:5000/ns", "harbor.example.com:8443", "localhost:5000", "[::1]:5000/ns", "harbor.example.com:8443/team/sub"} {
		if err := (Stage{TargetRepo: repo}).Validate(); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", repo, err)
		}
	}

	for _, repo := range []string{"forgejo.example.com/owner:v1", "forgejo.example.com/owner@sha256:abc", "forgejo.example.com/owner/", "forgejo.example.com/ow ner", "https://harbor.example.com", "harbor.example.com//team", "Harbor.Example.com/Team", "harbor.example.com/team:8443"} {
		if err := (Stage{TargetRepo: repo}).Validate(); !errors.Is(err, errs.ErrUsage) {
			t.Errorf("Validate(%q) = %v, want ErrUsage", repo, err)
		}
	}
}
