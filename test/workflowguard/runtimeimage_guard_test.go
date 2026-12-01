// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/diggsweden/forge-ci/internal/runtimetags"
	"gopkg.in/yaml.v3"
)

// TestNoShippedSurface_NamesARuntimeRelease keeps every forge-ci-runtime-*
// image out of the workflows and components as a literal. A literal names one
// registry and one release: forks ran upstream's images, and a release cut
// that missed a site shipped the previous release's runtime. GitHub workflows
// resolve the image from the serving repository and the selected release;
// GitLab components take it as a required input.
func TestNoShippedSurface_NamesARuntimeRelease(t *testing.T) {
	t.Parallel()

	// self-runtime-container.yml builds the runtime images themselves
	// and smoke-tests candidates under a local-only ":verify" tag that
	// never leaves the job. That tag is deliberate, not a pin.
	verifyTagAllowedFiles := map[string]bool{
		".github/workflows/self-runtime-container.yml": true,
	}

	root := reporoot.Path(t)
	files, err := runtimetags.Files(root)
	require.NoError(t, err)

	// tag → sorted, unique "file:line" sites referencing it.
	sites := map[string][]string{}

	for _, rel := range files {
		content := reporoot.ReadFile(t, rel)
		collectRuntimeTagSites(filepath.ToSlash(rel), string(content), verifyTagAllowedFiles, sites)
	}

	if len(sites) == 0 {
		return
	}

	tags := make([]string, 0, len(sites))
	for tag := range sites {
		tags = append(tags, tag)
	}

	slices.Sort(tags)

	var report strings.Builder
	for _, tag := range tags {
		report.WriteString("\n  " + tag + ":\n    " + strings.Join(sites[tag], "\n    "))
	}

	require.Fail(t, "a workflow or component names a runtime image release",
		"resolve the image (needs.resolve-bootstrap.outputs) or take it as a required input:%s", report.String())
}

// collectRuntimeTagSites records every runtime-image tag in content as
// "rel:line" under its tag, skipping the local-only ":verify" tag in
// allowlisted files.
func collectRuntimeTagSites(rel, content string, verifyTagAllowedFiles map[string]bool, sites map[string][]string) {
	for index, line := range strings.Split(content, "\n") {
		for _, tag := range runtimetags.Tags(line) {
			// The resolver's printf template is executed by the bootstrap contract
			// tests; its format placeholder is not a literal OCI version pin.
			if rel == ".github/workflows/resolve-forge-ci-bootstrap.yml" && tag == `%s\n` {
				continue
			}

			if tag == "verify" && verifyTagAllowedFiles[rel] {
				continue
			}

			if selfGraphImageTag(rel, tag) {
				continue
			}

			sites[tag] = append(sites[tag], rel+":"+strconv.Itoa(index+1))
		}
	}
}

// selfGraphImageTag reports whether tag is one of the images this repository's
// own PR and release gates consume instead of a released version: the rolling
// v0.90.0-pre line Self Runtime Container publishes, used by Self Pull Request, and
// the release commit's own sha-<short> tag, which Self Release builds with an
// expression. Neither is a released image.
func selfGraphImageTag(rel, tag string) bool {
	switch rel {
	case ".github/workflows/self-pullrequest.yml":
		// TestSelfPullRequest_UsesThePublishedRollingImageTag pins the exact value.
		return rollingImageTag.MatchString(tag)
	case ".github/workflows/self-release.yml":
		return tag == "$"
	default:
		return false
	}
}

// rollingImageTag is the shape of the rolling image line, for example v0.90.0-pre.
var rollingImageTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+-pre$`)

// TestSelfPullRequest_UsesThePublishedRollingImageTag keeps the rolling tag in
// one place: Self Pull Request must consume exactly the tag Self Runtime
// Container publishes, so moving the release baseline moves both.
func TestSelfPullRequest_UsesThePublishedRollingImageTag(t *testing.T) {
	t.Parallel()

	published := regexp.MustCompile(`RUNTIME_CHANNEL:.*'(v[0-9]+\.[0-9]+\.[0-9]+-pre)'`).FindStringSubmatch(
		string(reporoot.ReadFile(t, ".github/workflows/self-runtime-container.yml")))
	require.Len(t, published, 2, "self-runtime-container.yml publishes no rolling vX.Y.Z-pre tag")

	// The route admits digests only, so Self Pull Request resolves the rolling
	// tag's base and Go builder images to the digests the registry serves.
	consumed := regexp.MustCompile(`forge-ci-runtime-[a-z0-9.-]+:(v[0-9]+\.[0-9]+\.[0-9]+-pre)\b`).FindAllStringSubmatch(
		string(reporoot.ReadFile(t, ".github/workflows/self-pullrequest.yml")), -1)
	require.Len(t, consumed, 2, "self-pullrequest.yml resolves the rolling base and Go builder images")

	for _, match := range consumed {
		require.Equal(t, published[1], match[1], "Self Pull Request must use the rolling tag Self Runtime Container publishes")
	}
}

// TestRuntimeImageTagGuard_FindsPins proves the guard's scanner flags a pinned
// release and honours the :verify and self-graph allowances, so a future
// regex or allowlist change cannot quietly blind the guard.
func TestRuntimeImageTagGuard_FindsPins(t *testing.T) {
	t.Parallel()

	allowed := map[string]bool{".github/workflows/self-runtime-container.yml": true}
	sites := map[string][]string{}

	collectRuntimeTagSites(".github/workflows/build-x.yml",
		`default: "ghcr.io/diggsweden/forge-ci-runtime-base:v3.0.0"`, allowed, sites)
	collectRuntimeTagSites(".github/workflows/build-y.yml",
		`default: "ghcr.io/diggsweden/forge-ci-runtime-java-25:v3.1.0"`, allowed, sites)
	// A dotted line such as go-1.27 is one name segment, not the tag.
	collectRuntimeTagSites(".github/workflows/build-v.yml",
		`default: "ghcr.io/diggsweden/forge-ci-runtime-go-1.27:v3.1.0"`, allowed, sites)
	collectRuntimeTagSites(".github/workflows/self-runtime-container.yml",
		`local-tag: forge-ci-runtime-base:verify`, allowed, sites)
	collectRuntimeTagSites(".github/workflows/build-z.yml",
		`image: forge-ci-runtime-node-24:verify`, allowed, sites)

	collectRuntimeTagSites(".github/workflows/self-pullrequest.yml",
		`runtime-image: ghcr.io/diggsweden/forge-ci-runtime-base:v0.90.0-pre`, allowed, sites)
	collectRuntimeTagSites(".github/workflows/self-release.yml",
		`runtime-image: ghcr.io/diggsweden/forge-ci-runtime-base:${{ needs.resolve-branch.outputs.image-tag }}`, allowed, sites)
	collectRuntimeTagSites(".github/workflows/build-w.yml",
		`runtime-image: ghcr.io/diggsweden/forge-ci-runtime-base:v0.90.0-pre`, allowed, sites)

	require.Len(t, sites, 4, "expected the two versions, the non-allowlisted verify tag, and v0.90.0-pre outside the self graph")
	require.Equal(t, []string{".github/workflows/build-w.yml:1"}, sites["v0.90.0-pre"],
		"the rolling image line is only modeled for Self Pull Request")
	require.Equal(t, []string{".github/workflows/build-x.yml:1"}, sites["v3.0.0"])
	require.ElementsMatch(t, []string{".github/workflows/build-v.yml:1", ".github/workflows/build-y.yml:1"}, sites["v3.1.0"])
	require.Equal(t, []string{".github/workflows/build-z.yml:1"}, sites["verify"],
		"a :verify tag outside the allowlisted file must be flagged")
}

// binaryRefInput is the workflow input that names the full engine commit a
// workflow belongs to: canonical delivery builds the CLI from it, and the
// macOS lanes build it from a checkout of it.
const binaryRefInput = "forge-ci-sha"

// TestReleaseRevision_IsOneModeledVersion keeps one graph on one revision.
// forge-ci-sha is the full engine commit the caller's workflow ref
// names, required everywhere and admitted by the resolver; a default would
// name a revision the caller did not ask for. A runtime image default is
// refused too: the caller passes the digest of the release it calls.
//
// The self graph builds and consumes the CLI of the release being cut before
// that release exists, through one rolling pre-release tag; every literal of
// it must be the channel the self-runtime publisher owns.
func TestReleaseRevision_IsOneModeledVersion(t *testing.T) {
	t.Parallel()

	root := reporoot.Path(t)
	files, err := runtimetags.Files(root)
	require.NoError(t, err)

	binaryRefs := map[string][]string{}

	var digests []string

	for _, rel := range files {
		collectReleaseRevisions(t, filepath.ToSlash(rel), reporoot.ReadFile(t, rel), binaryRefs, &digests)
	}

	require.Empty(t, digests,
		"a runtime image default pinned by digest names one release for every caller")
	require.Empty(t, binaryRefs, "%s is a required full commit and has no default", binaryRefInput)

	for site, value := range rollingPreReleaseSites(t, files) {
		require.Equalf(t, release.SelfRuntimeChannelTag, value,
			"%s pins another rolling pre-release than the channel the self-runtime publisher owns", site)
	}
}

// rollingPreReleaseSuffix is the tag the self graph publishes and consumes for
// the release it is currently building.
const rollingPreReleaseSuffix = "-pre"

// rollingPreReleaseSites finds every functional rolling pre-release literal in
// the runtime surface: input defaults, expression fallbacks and concurrency
// keys alike. Comment lines and input descriptions are prose, not revisions the
// run resolves, and are deliberately left alone.
func rollingPreReleaseSites(t *testing.T, files []string) map[string]string {
	t.Helper()

	found := map[string]string{}
	for _, rel := range files {
		collectRollingPreReleaseSites(filepath.ToSlash(rel), string(reporoot.ReadFile(t, rel)), found)
	}

	return found
}

func collectRollingPreReleaseSites(rel, content string, found map[string]string) {
	pattern := regexp.MustCompile(`v[0-9]+\.[0-9]+\.[0-9]+` + rollingPreReleaseSuffix)

	for index, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "description:") {
			continue
		}

		if match := pattern.FindString(line); match != "" {
			found[rel+":"+strconv.Itoa(index+1)] = match
		}
	}
}

// TestReleaseRevisionGuard_CatchesDrift proves each half of the coupling fails
// when it should: a plain-runner job left on the previous CLI, a runtime image
// pinned by a digest that carries no version, and a rolling pre-release naming
// a release other than the one being cut. A guard that only ever passes against
// the current tree cannot show it would catch the next cut's missed site.
func TestReleaseRevisionGuard_CatchesDrift(t *testing.T) {
	t.Parallel()

	refs, digests := map[string][]string{}, []string(nil)
	collectReleaseRevisions(t, ".github/workflows/stale.yml", []byte(`
on:
  workflow_call:
    inputs:
      forge-ci-sha:
        type: string
        default: "v2.9.0"
      base-image:
        type: string
        default: "ghcr.io/diggsweden/forge-ci-runtime-base@sha256:`+strings.Repeat("a", 64)+`"
      unrelated:
        type: string
        default: "v3.0.0"
`), refs, &digests)

	require.Equal(t, map[string][]string{"v2.9.0": {".github/workflows/stale.yml:7"}}, refs,
		"only the binary-ref input names a CLI revision")
	require.Equal(t, []string{".github/workflows/stale.yml:10"}, digests,
		"a digest-pinned runtime default must be reported, not silently skipped")

	sites := map[string]string{}
	collectRollingPreReleaseSites(".github/workflows/self.yml", strings.Join([]string{
		`      version-tag: ${{ github.ref_type == 'tag' && github.ref_name || 'v2.9.0-pre' }}`,
		`      group: self-runtime-cli-v3.0.0-pre`,
		`        description: "for example v1.0.0-pre"`,
		`      # a comment mentioning v0.1.0-pre`,
		`      unrelated: "v3.0.0"`,
	}, "\n"), sites)
	require.Equal(t, map[string]string{
		".github/workflows/self.yml:1": "v2.9.0-pre",
		".github/workflows/self.yml:2": "v3.0.0-pre",
	}, sites, "expression fallbacks and concurrency keys count; prose does not")
}

// collectReleaseRevisions records every forge-ci-sha default as
// "rel:line" under its value, and every digest-pinned runtime image default.
func collectReleaseRevisions(t *testing.T, rel string, content []byte, refs map[string][]string, digests *[]string) {
	t.Helper()

	// Parsed from the source rather than through effectiveWorkflow: that
	// round-trips the document, and a site is only actionable with the line the
	// author has to edit.
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil || len(doc.Content) == 0 {
		return // Not every runtime surface file is a workflow document.
	}

	inputs := mappingChild(mappingChild(mappingChild(doc.Content[0], "on"), "workflow_call"), "inputs")
	if inputs == nil || inputs.Kind != yaml.MappingNode {
		return
	}

	for index := 0; index+1 < len(inputs.Content); index += 2 {
		value := mappingChild(inputs.Content[index+1], "default")
		if value == nil || value.Kind != yaml.ScalarNode {
			continue
		}

		site := rel + ":" + strconv.Itoa(value.Line)
		if inputs.Content[index].Value == binaryRefInput {
			refs[value.Value] = append(refs[value.Value], site)

			continue
		}

		if strings.Contains(value.Value, "forge-ci-runtime") && strings.Contains(value.Value, "@sha256:") {
			*digests = append(*digests, site)
		}
	}
}
