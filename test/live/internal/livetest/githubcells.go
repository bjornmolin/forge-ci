// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// GitHubCell is one hosted GitHub trial of a shipped demo, as `just
// test-live-consumer github <prepared>/demos/<demo> <event> <setting>...`
// runs it. Hosted GitHub has no prepared lane; this list is its table.
type GitHubCell struct {
	Demo, Event string
	// Settings are the words the cell needs beside the organization and the
	// lint image, which are the run's: a version, a variant's fixture root
	// and workflow, a released image to verify.
	Settings []string
	// Set and Half are a PreparedCase's: the smallest run set the cell is
	// in, SetFull for a cell of the full one alone, and the one visibility
	// it runs with below the full set, empty for both.
	Set, Half string
	// Only is the one visibility the cell can run with, in every set: a
	// fork's pull request runs on a public repository alone.
	Only string
}

// githubBump asks a release for another version than the 0.1.0 the demo
// declares. A hosted release requests 0.1.0 unless told, which bumps nothing
// in such a demo and so proves no version bump.
const githubBump = "version=0.2.0"

// githubKaniko builds a cell's images with kaniko, in the job image the run
// names (kaniko-job-image=), as a runner pool without user namespaces does.
const githubKaniko = imageBuilderVariable + "=" + ImageBuilderKaniko

// GitHubCells are the hosted GitHub cells, kept by hand: each demo's fixture
// workflows under test/live/github/workflows by event, the lifecycle of each
// demo that ships all three, and the variants, each a fixture root of its
// own. A test holds the list to the fixtures the demos ship.
//
// The small set is one pull request of each ecosystem, one release that
// bumps, the Maven service's, and one development build alone. The medium set has each service
// demo as one lifecycle, which runs its pull request, development build and
// release, with one visibility; every other demo's pull request and
// release; the container demo's release with kaniko; and the variants.
// Each set covers the demos' events the lab forges' sets do
// (PreparedCase.Set), but for the named exceptions a test keeps.
var GitHubCells = []GitHubCell{
	{Demo: "hello-maven-service", Event: TrialLifecycle, Settings: []string{githubBump}, Set: SetMedium, Half: visibilityPrivate},
	{Demo: "hello-cargo-container", Event: TrialLifecycle, Settings: []string{githubBump}, Set: SetMedium, Half: visibilityPrivate},
	{Demo: "hello-gradle-service", Event: TrialLifecycle, Settings: []string{githubBump}, Set: SetMedium, Half: visibilityPublic},
	{Demo: "hello-npm-service", Event: TrialLifecycle, Settings: []string{githubBump}, Set: SetMedium, Half: visibilityPublic},
	// The Go demos and hello-meta declare no version, so any version serves.
	{Demo: "hello-go-service", Event: TrialLifecycle, Set: SetMedium, Half: visibilityPublic},

	{Demo: "hello-maven", Event: TrialPullRequest, Set: SetSmall},
	{Demo: "hello-gradle", Event: TrialPullRequest, Set: SetSmall},
	{Demo: "hello-npm-package", Event: TrialPullRequest, Set: SetSmall},
	{Demo: "hello-cargo-cli", Event: TrialPullRequest, Set: SetSmall},
	{Demo: "hello-go-cli", Event: TrialPullRequest, Set: SetSmall},
	{Demo: "hello-meta", Event: TrialPullRequest, Set: SetSmall},
	{Demo: "hello-maven-reactor", Event: TrialPullRequest, Set: SetMedium},
	{Demo: "hello-cargo-workspace", Event: TrialPullRequest, Set: SetMedium},
	{Demo: "hello-monorepo", Event: TrialPullRequest, Set: SetMedium},
	{Demo: "hello-android", Event: TrialPullRequest, Set: SetMedium},
	{Demo: "hello-android-library", Event: TrialPullRequest, Set: SetMedium},
	{Demo: "hello-ios", Event: TrialPullRequest, Set: SetMedium},
	// Native unsigned branch archive through the shared Xcode builder;
	// the standard development oracle verifies transport and no stable release.
	{Demo: "hello-ios", Event: TrialDevRelease, Settings: []string{"workflow=build-workflow.yml"}, Set: SetMedium, Half: visibilityPublic},

	{Demo: "hello-maven", Event: TrialRelease, Settings: []string{githubBump}, Set: SetMedium},
	{Demo: "hello-gradle", Event: TrialRelease, Settings: []string{githubBump}, Set: SetMedium},
	{Demo: "hello-npm-package", Event: TrialRelease, Settings: []string{githubBump}, Set: SetMedium},
	{Demo: "hello-cargo-cli", Event: TrialRelease, Settings: []string{githubBump}, Set: SetMedium},
	{Demo: "hello-go-cli", Event: TrialRelease, Set: SetMedium},
	// hello-meta's release stands on a history of some hundreds of commits,
	// the push GitHub answers with no run unless it arrives in portions.
	{Demo: "hello-meta", Event: TrialRelease, Settings: []string{"history=600"}, Set: SetMedium},
	{Demo: "hello-maven-reactor", Event: TrialRelease, Settings: []string{githubBump}, Set: SetMedium},
	{Demo: "hello-cargo-workspace", Event: TrialRelease, Settings: []string{githubBump}, Set: SetMedium},
	{Demo: "hello-monorepo", Event: TrialRelease, Settings: []string{githubBump}, Set: SetMedium},
	{Demo: "hello-android-library", Event: TrialRelease, Settings: []string{githubBump}, Set: SetMedium},
	// The unsigned archive, with the Xcode version the workflow passes.
	{Demo: "hello-ios", Event: TrialRelease, Settings: []string{githubBump}, Set: SetMedium},

	// The variants: a release with no SBOM bundle, one that prepares no
	// commit, one signed with GPG, one whose files GPG signs and whose image
	// Cosign does, one that stays a draft, and a pull request from a fork.
	{Demo: "hello-go-cli", Event: TrialRelease, Settings: []string{"fixtures=test/live/github-no-sboms", "workflow=release-no-sboms.yml"}, Set: SetMedium},
	{Demo: "hello-go-cli", Event: TrialRelease, Settings: []string{"fixtures=test/live/github-no-changelog", "workflow=release-no-changelog.yml"}, Set: SetMedium},
	{Demo: "hello-go-cli", Event: TrialRelease, Settings: []string{"fixtures=test/live/github-gpg", "workflow=release-gpg.yml"}, Set: SetMedium},
	{Demo: "hello-go-service", Event: TrialRelease, Settings: []string{"fixtures=test/live/github-gpg-files", "workflow=release-gpg-files.yml"}, Set: SetMedium},
	{Demo: "hello-meta", Event: TrialRelease, Settings: []string{"fixtures=test/live/github-draft", "workflow=release-draft.yml"}, Set: SetMedium},
	{Demo: "hello-npm-package", Event: TrialPullRequest, Settings: []string{"fixtures=test/live/github-fork", "head=fork"}, Set: SetMedium, Only: visibilityPublic},

	// The second builder: the container demo's release with kaniko, as the
	// lab forges' kaniko rows build. GitHub's hosted runners permit user
	// namespaces, so Buildah is every other cell's builder; kaniko is for a
	// self-hosted pool without them, and this cell runs its code path.
	{Demo: "hello-cargo-container", Event: TrialRelease, Settings: []string{githubBump, githubKaniko}, Set: SetMedium, Half: visibilityPublic},

	// The small set's development build, the one below the full set.
	{Demo: "hello-go-service", Event: TrialDevRelease, Set: SetSmall},

	// The service demos' events alone: their lifecycles run each in the
	// medium set. The Maven service's release is the small set's release.
	{Demo: "hello-maven-service", Event: TrialPullRequest, Set: SetFull},
	{Demo: "hello-maven-service", Event: TrialDevRelease, Set: SetFull},
	{Demo: "hello-maven-service", Event: TrialRelease, Settings: []string{githubBump}, Set: SetSmall},
	{Demo: "hello-cargo-container", Event: TrialPullRequest, Set: SetFull},
	{Demo: "hello-cargo-container", Event: TrialDevRelease, Set: SetFull},
	{Demo: "hello-cargo-container", Event: TrialRelease, Settings: []string{githubBump}, Set: SetFull},
	{Demo: "hello-gradle-service", Event: TrialPullRequest, Set: SetFull},
	{Demo: "hello-gradle-service", Event: TrialDevRelease, Set: SetFull},
	{Demo: "hello-gradle-service", Event: TrialRelease, Settings: []string{githubBump}, Set: SetFull},
	{Demo: "hello-npm-service", Event: TrialPullRequest, Set: SetFull},
	{Demo: "hello-npm-service", Event: TrialDevRelease, Set: SetFull},
	{Demo: "hello-npm-service", Event: TrialRelease, Settings: []string{githubBump}, Set: SetFull},
	{Demo: "hello-go-service", Event: TrialPullRequest, Set: SetFull},
	{Demo: "hello-go-service", Event: TrialRelease, Set: SetFull},
}

// InSet reports whether the cell runs in set.
func (cell GitHubCell) InSet(set string) bool {
	return PreparedCase{Set: cell.Set}.InSet(set)
}

// Visibilities are the visibilities the cell runs with in set, less those it
// ran with in the run set after, as PreparedCase.Visibilities gives them,
// and of those the one it can run with when it has one (Only).
func (cell GitHubCell) Visibilities(set, after string) []string {
	return setDelta(func(set string) []string {
		return slices.DeleteFunc(visibilitiesIn(PreparedCase{Set: cell.Set, Half: cell.Half}, set), func(visibility string) bool {
			return cell.Only != "" && visibility != cell.Only
		})
	}, set, after)
}

// builder is the image builder the cell's consumer builds with, and whether
// its settings name it: Buildah, the layer's default, unless they do.
func (cell GitHubCell) builder() (string, bool) {
	for _, setting := range cell.Settings {
		if builder, named := strings.CutPrefix(setting, imageBuilderVariable+"="); named {
			return builder, true
		}
	}

	return ImageBuilderBuildah, false
}

// variant reports whether the cell runs a fixture root of its own.
func (cell GitHubCell) variant() bool {
	return slices.ContainsFunc(cell.Settings, func(setting string) bool { return strings.HasPrefix(setting, "fixtures=") })
}

// GitHubCellRuns are the cells of a run set as `just test-live-github-cells`
// runs them, one a line: the visibility ("both", the cell's one in a set
// below the full one, or the only one it can run with), the demo, the event and the cell's settings with the
// run's own (extra), tab-separated, the settings space-separated. The run
// names its lint images per flavor, nanolinter-image=<flavor>:<reference> as
// the prepare's job-image= does; a flavor it does not name takes the public
// image the prepared directory (FORGE_CI_LIVE_PREPARED) recorded for it,
// PUBLIC_JOB_IMAGE_<FLAVOR>, when it has one. A cell gets the image of the
// flavor its demo's pull-request fixture pins (githubFixtureLintFlavor). A variant takes
// its own settings alone. A cell that builds with kaniko gets the run's
// kaniko-job-image=<reference> as its CI_IMAGE_BUILDER_JOB_IMAGE. A delta run
// (FORGE_CI_LIVE_AFTER) has what set runs and its set after did not
// (GitHubCell.Visibilities): the cells outside the set after, and of a cell
// the set after ran with one visibility, the other one. A run's
// visibility=<public|private> keeps that visibility of each cell alone, and
// leaves out a cell without it, for an organization that cannot run the
// other: one whose plan has no Actions minutes for private repositories.
// exclude-demo=<demo> leaves out all hosted cells of one named demo.
//
// Everything a cell would be refused for later is refused here, before
// anything runs: a setting its event does not take, a lint flavor the run
// names no image for, a kaniko cell with no kaniko job image named, and a
// release or a lifecycle with no release credential named. The credential's
// file is the trial's to read; only its variable is looked at.
func GitHubCellRuns(root, set string, extra []string, getenv func(string) string) ([]string, error) {
	set, err := ParseLiveSet(set)
	if err != nil {
		return nil, err
	}

	lintImages, extra, err := githubCellLintImages(extra)
	if err != nil {
		return nil, err
	}

	kanikoJobImage, extra, err := githubCellKanikoJobImage(extra)
	if err != nil {
		return nil, err
	}

	only, excluded, extra, err := githubCellSelection(extra)
	if err != nil {
		return nil, err
	}

	after, err := ParseLiveAfter(set, getenv(liveAfterEnv))
	if err != nil {
		return nil, err
	}

	// Read once the run's own words are admitted, so a usage error comes first.
	if err := preparedLintImages(getenv(PreparedEnv), lintImages); err != nil {
		return nil, err
	}

	var runs []string

	cells := slices.DeleteFunc(slices.Clone(GitHubCells), func(cell GitHubCell) bool { return cell.Demo == excluded })

	for _, cell := range cells {
		visibilities := githubSelectedVisibilities(cell, set, after, only)
		if len(visibilities) == 0 {
			continue
		}

		words, err := githubCellWords(root, cell, extra, lintImages, kanikoJobImage)
		if err != nil {
			return nil, err
		}

		if (cell.Event == TrialRelease || cell.Event == TrialLifecycle) && getenv(GitHubReleaseTokenFileEnv) == "" {
			return nil, fmt.Errorf("%s %s releases: set %s to the release credential's file, as a release of `just test-live-consumer github` needs: %w",
				cell.Demo, cell.Event, GitHubReleaseTokenFileEnv, errs.ErrUsage)
		}

		half := visibilityBoth
		if len(visibilities) == 1 {
			half = visibilities[0]
		}

		runs = append(runs, strings.Join([]string{half, cell.Demo, cell.Event, strings.Join(words, " ")}, "\t"))
	}

	return runs, nil
}

func githubSelectedVisibilities(cell GitHubCell, set, after, only string) []string {
	return slices.DeleteFunc(cell.Visibilities(set, after), func(visibility string) bool {
		return only != "" && visibility != only
	})
}

func githubCellSelection(extra []string) (string, string, []string, error) {
	only, extra, err := githubCellRunVisibility(extra)
	if err != nil {
		return "", "", nil, err
	}

	excluded, rest, err := githubCellExcludedDemo(extra)

	return only, excluded, rest, err
}

func githubCellExcludedDemo(extra []string) (string, []string, error) {
	var (
		excluded string
		rest     []string
	)

	for _, word := range extra {
		demo, named := strings.CutPrefix(word, "exclude-demo=")
		if !named {
			rest = append(rest, word)

			continue
		}

		if excluded != "" || !slices.ContainsFunc(GitHubCells, func(cell GitHubCell) bool { return cell.Demo == demo }) {
			return "", nil, fmt.Errorf("setting %q: want one exclude-demo=<known hosted demo>: %w", word, errs.ErrUsage)
		}

		excluded = demo
	}

	return excluded, rest, nil
}

// githubCellWords are the settings one cell's trial is given, refused here
// as the trial would refuse them.
func githubCellWords(root string, cell GitHubCell, extra []string, lintImages map[string]string, kanikoJobImage string) ([]string, error) {
	// A variant's fixture root has workflows of its own, and none takes the
	// run's settings: the trial refuses a setting no fixture passes.
	words := slices.Clone(cell.Settings)
	if !cell.variant() {
		lint, err := githubCellLintImage(root, cell.Demo, lintImages)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", cell.Demo, cell.Event, err)
		}

		words = append(append(words, extra...), lint...)
	}

	words, err := githubCellKanikoWords(cell, words, kanikoJobImage)
	if err != nil {
		return nil, err
	}

	if _, err := ParseGitHubTrialSettings(cell.Event, words); err != nil {
		return nil, fmt.Errorf("%s %s: %w", cell.Demo, cell.Event, err)
	}

	return words, nil
}

// githubCellRunVisibility takes the run's one visibility=<public|private>
// word out of extra, and returns it with the other words; none is both.
func githubCellRunVisibility(extra []string) (string, []string, error) {
	var (
		only string
		rest []string
	)

	for _, word := range extra {
		value, named := strings.CutPrefix(word, "visibility=")
		if !named {
			rest = append(rest, word)

			continue
		}

		if only != "" || value != visibilityPublic && value != visibilityPrivate {
			return "", nil, fmt.Errorf("setting %q: want one visibility=public or visibility=private: %w", word, errs.ErrUsage)
		}

		only = value
	}

	return only, rest, nil
}

// githubFixtureLintFlavor is the Nanolinter flavor a demo's pull-request
// fixture pins its placeholder lint image of, nanolinter:<flavor>@sha256:0...,
// until a run names a real image. It reads the pin githubPlaceholderLintImage
// refuses in a trial; keep the two in step.
var githubFixtureLintFlavor = regexp.MustCompile(`(?m)^[ \t]*nanolinter-image:[ \t]*\S+/nanolinter:([a-z][a-z0-9-]*)@sha256:0{64}\b`)

// githubCellLintImages takes the run's nanolinter-image=<flavor>:<reference>
// words out of extra, one image a flavor, and returns them by flavor with the
// other words.
func githubCellLintImages(extra []string) (map[string]string, []string, error) {
	images := map[string]string{}

	var rest []string

	for _, word := range extra {
		value, lint := strings.CutPrefix(word, "nanolinter-image=")
		if !lint {
			rest = append(rest, word)

			continue
		}

		flavor, image, found := strings.Cut(value, ":")
		if !found || !jobImageFlavor.MatchString(flavor) || !pinnedImage.MatchString(image) {
			return nil, nil, fmt.Errorf("setting %q: want nanolinter-image=<flavor>:<repository>@sha256:<digest>, one a flavor: %w", word, errs.ErrUsage)
		}

		if _, twice := images[flavor]; twice {
			return nil, nil, fmt.Errorf("setting %q: the %s flavor is named twice: %w", word, flavor, errs.ErrUsage)
		}

		images[flavor] = image
	}

	return images, rest, nil
}

// preparedLintImages adds to images, for each flavor it has none of, the
// public image the prepared directory dir recorded, if dir is named.
func preparedLintImages(dir string, images map[string]string) error {
	if dir == "" {
		return nil
	}

	env, err := ReadPreparedEnvFile(filepath.Join(dir, PreparedEnvFile))
	if err != nil {
		return err
	}

	for key, image := range env {
		flavorKey, public := strings.CutPrefix(key, preparedPublicJobImagePrefix)
		if !public {
			continue
		}

		flavor := strings.ReplaceAll(strings.ToLower(flavorKey), "_", "-")
		if !jobImageFlavor.MatchString(flavor) || !pinnedImage.MatchString(image) {
			return fmt.Errorf("%s: %s=%s: want a digest-pinned reference: %w", dir, key, image, errs.ErrValidation)
		}

		if _, named := images[flavor]; !named {
			images[flavor] = image
		}
	}

	return nil
}

// githubCellKanikoJobImage takes the run's one kaniko-job-image=<reference>
// word out of extra and returns the reference, empty for none, with the other
// words.
func githubCellKanikoJobImage(extra []string) (string, []string, error) {
	var (
		image string
		rest  []string
	)

	for _, word := range extra {
		value, named := strings.CutPrefix(word, "kaniko-job-image=")
		if !named {
			rest = append(rest, word)

			continue
		}

		if image != "" || !pinnedImage.MatchString(value) {
			return "", nil, fmt.Errorf("setting %q: want one kaniko-job-image=<repository>@sha256:<digest>: %w", word, errs.ErrUsage)
		}

		image = value
	}

	return image, rest, nil
}

// githubCellKanikoWords are a cell's words with the run's kaniko job image
// as its CI_IMAGE_BUILDER_JOB_IMAGE when the cell builds with kaniko, which
// it cannot without one.
func githubCellKanikoWords(cell GitHubCell, words []string, image string) ([]string, error) {
	if !slices.Contains(cell.Settings, githubKaniko) {
		return words, nil
	}

	if image == "" {
		return nil, fmt.Errorf("%s %s builds with kaniko: pass kaniko-job-image=<repository>@sha256:<digest> of a kaniko job image GitHub's runners can pull, "+
			"as `just test-live-image kaniko-job github` prints it: %w", cell.Demo, cell.Event, errs.ErrUsage)
	}

	return append(words, imageBuilderJobImageVariable+"="+image), nil
}

// githubCellLintImage is the nanolinter-image= setting of a demo's cell: the
// run's image of the flavor its pull-request fixture pins, or none when the
// fixture lints with no Nanolinter image. Every demo with a cell ships that
// fixture, so a missing one is an error.
func githubCellLintImage(root, demo string, images map[string]string) ([]string, error) {
	fixture := filepath.Join(demoConsumerDir(root, demo), "test", "live", "github", "workflows", "pullrequest-workflow.yml")

	body, err := os.ReadFile(fixture) //nolint:gosec // G304: a shipped demo's fixture, under the repository root.
	if err != nil {
		return nil, err
	}

	pinned := githubFixtureLintFlavor.FindSubmatch(body)
	if pinned == nil {
		return nil, nil
	}

	flavor := string(pinned[1])

	image, named := images[flavor]
	if !named {
		return nil, fmt.Errorf("its fixture lints with the %s flavor: pass nanolinter-image=%s:<repository>@sha256:<digest> of an image GitHub's runners can pull, or prepare the directory with job-image=%[2]s:<registry image>: %w",
			flavor, flavor, errs.ErrUsage)
	}

	return []string{"nanolinter-image=" + image}, nil
}
