// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"errors"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

// TestOCIReleaseIdentityMatches_ToleratesCaseOnlyInTheSource pins how much
// drift this predicate forgives. The source is compared case-insensitively,
// because forge owner names drift in case; revision, version and ref.name are
// exact.
//
// The second half of that rule was never tested. Three cases covered a match,
// a wrong revision and a wrong repository path, so a predicate that folded
// case everywhere -- accepting an image whose version differs only in case --
// would have passed.
func TestOCIReleaseIdentityMatches_ToleratesCaseOnlyInTheSource(t *testing.T) {
	t.Parallel()

	commit := strings.Repeat("b", 40)
	labels := `{"org.opencontainers.image.revision":"` + commit +
		`","org.opencontainers.image.version":"v0.7.9","org.opencontainers.image.ref.name":"v0.7.9-alpine",` +
		`"org.opencontainers.image.source":"https://forge.example/Examplescope/myapp"}`

	expected := appcontainer.OCIReleaseIdentityInput{
		Revision: commit,
		Version:  "v0.7.9",
		RefName:  "v0.7.9-alpine",
		Source:   "https://forge.example/Examplescope/myapp",
	}

	// Each row changes one field of an otherwise matching identity.
	for name, testCase := range map[string]struct {
		mutate func(*appcontainer.OCIReleaseIdentityInput)
		want   bool
	}{
		"identical": {mutate: func(*appcontainer.OCIReleaseIdentityInput) {}, want: true},
		"source owner case drift": {mutate: func(in *appcontainer.OCIReleaseIdentityInput) {
			in.Source = "https://forge.example/examplescope/myapp"
		}, want: true},
		"source host case drift": {mutate: func(in *appcontainer.OCIReleaseIdentityInput) {
			in.Source = "https://FORGE.EXAMPLE/Examplescope/myapp"
		}, want: true},

		"different repository path": {mutate: func(in *appcontainer.OCIReleaseIdentityInput) { in.Source = "https://forge.example/other/myapp" }, want: false},
		"different revision":        {mutate: func(in *appcontainer.OCIReleaseIdentityInput) { in.Revision = strings.Repeat("c", 40) }, want: false},
		"different version":         {mutate: func(in *appcontainer.OCIReleaseIdentityInput) { in.Version = "v0.7.10" }, want: false},
		"different ref name":        {mutate: func(in *appcontainer.OCIReleaseIdentityInput) { in.RefName = "v0.7.9-debian" }, want: false},

		// The tolerance is the source's alone. A digest, a version or a tag
		// differing only in case is a different identity, not drift.
		"revision case drift": {mutate: func(in *appcontainer.OCIReleaseIdentityInput) { in.Revision = strings.ToUpper(commit) }, want: false},
		"version case drift":  {mutate: func(in *appcontainer.OCIReleaseIdentityInput) { in.Version = "V0.7.9" }, want: false},
		"ref name case drift": {mutate: func(in *appcontainer.OCIReleaseIdentityInput) { in.RefName = "V0.7.9-Alpine" }, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			in := expected
			testCase.mutate(&in)

			match, err := appcontainer.OCIReleaseIdentityMatches(labels, in)
			if err != nil {
				t.Fatal(err)
			}

			if match != testCase.want {
				t.Errorf("match = %v, want %v for %+v", match, testCase.want, in)
			}
		})
	}
}

func TestOCIReleaseIdentityMatches_RejectsMalformedLabelsJSON(t *testing.T) {
	t.Parallel()

	_, err := appcontainer.OCIReleaseIdentityMatches(`{`, appcontainer.OCIReleaseIdentityInput{})
	if !errors.Is(err, errs.ErrMalformedInput) {
		t.Fatalf("err = %v, want ErrMalformedInput", err)
	}
}

func TestOCIReleaseIdentityMatches_RejectsIncompleteExpectedIdentity(t *testing.T) {
	t.Parallel()

	complete := appcontainer.OCIReleaseIdentityInput{
		Revision: "abc123",
		Version:  "v1.2.3",
		RefName:  "v1.2.3",
		Source:   "https://example.org/org/app",
	}

	for name, mutate := range map[string]func(*appcontainer.OCIReleaseIdentityInput){
		"missing revision": func(in *appcontainer.OCIReleaseIdentityInput) { in.Revision = "" },
		"missing version":  func(in *appcontainer.OCIReleaseIdentityInput) { in.Version = "" },
		"missing ref name": func(in *appcontainer.OCIReleaseIdentityInput) { in.RefName = "" },
		"missing source":   func(in *appcontainer.OCIReleaseIdentityInput) { in.Source = " " },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			in := complete
			mutate(&in)

			matched, err := appcontainer.OCIReleaseIdentityMatches(`{}`, in)

			if matched || !errors.Is(err, errs.ErrUsage) {
				t.Fatalf("matched, err = %v, %v; want false, ErrUsage", matched, err)
			}
		})
	}
}

// Every label a release image is built with from its source is one the
// release's own labels may not replace.
func TestReleaseLabels_MayNotReplaceTheStandardOnes(t *testing.T) {
	t.Parallel()

	for _, label := range []string{
		"org.opencontainers.image.created", "org.opencontainers.image.documentation",
		"org.opencontainers.image.ref.name", "org.opencontainers.image.revision",
		"org.opencontainers.image.source", "org.opencontainers.image.title",
		"org.opencontainers.image.url", "org.opencontainers.image.version",
	} {
		if _, err := pipeline.ReleaseImageLabels([]string{label + "=another-source"}); !errors.Is(err, errs.ErrUsage) {
			t.Errorf("release label %s admitted: %v", label, err)
		}
	}
}
