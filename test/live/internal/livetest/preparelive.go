// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// localImageRef is a job-image= image, which reaches command lines.
var localImageRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]*$`)

// runtimeTarget is a target of containers/runtime/images.json.
var runtimeTarget = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

// PrepareLive is a prepared directory to make: the inputs of this checkout's
// HEAD, prepared once, which the cases of the Go tables then run on (`just
// test-live-prepare`; docs/live-runs.md, Prepare and run).
//
// It builds and publishes the signer image, the Buildah and kaniko job image
// archives and the archive of each runtime image the named lanes' cases need
// (PreparedRuntimeTargets). A forge names every lane of it, a lane of
// PreparedLanes that one. Each job-image= nanolinter image is published and
// saved as an archive too. Every demo is exported as a one-commit checkout
// under <dir>/demos/<name>, and <dir>/prepared.env gets KEY=value lines of
// image references and archive paths, no secrets. A job-image= pulled from a
// registry is also recorded by its public digest, PUBLIC_JOB_IMAGE_<FLAVOR>,
// which the hosted GitHub cells lint with; a local build is not.
type PrepareLive struct {
	Repo, ForgeLab, Dir string
	Lanes               []string
	Flavors             []string          // the job-image= flavors, in the order given
	JobImages           map[string]string // each flavor's local image
	Resources           []string          // build-*= and compiler-jobs= options
}

// preparedFacts are what a prepare reads before its first effect.
type preparedFacts struct {
	env       []string          // the children's environment, with the build limits
	buildArgs []string          // the podman build limits
	public    map[string]string // each flavor's public digest reference, if any
	targets   []string
	published []string // the targets a Forgejo case runs in, which are published
	account   string
	road      string
	arch      string
	commit    string
}

// ParsePrepareLive reads `preflight prepare <forge lab checkout> <dir>
// <forgejo|gitlab|lane>... [job-image=<flavor>:<local image>...]
// [build-budget=... build-cpus=... build-memory-mib=... compiler-jobs=...]`.
// A flavor and an image reach command lines, so they are checked here; a
// lane is a name PreparedRuntimeTargets knows or refuses.
func ParsePrepareLive(repo string, args []string) (PrepareLive, error) {
	usage := fmt.Errorf("want <absolute Forge Lab checkout> <absolute dir> <forgejo|gitlab|lane>... [job-image=<flavor>:<local image>...]: %w", errs.ErrUsage)
	if len(args) < 2 || !filepath.IsAbs(args[0]) || !filepath.IsAbs(args[1]) {
		return PrepareLive{}, usage
	}

	if info, err := os.Stat(filepath.Join(args[0], "justfile")); err != nil || !info.Mode().IsRegular() {
		return PrepareLive{}, usage
	}

	prepare, err := ParsePreparedReuse(repo, args[1:])
	prepare.ForgeLab = args[0]

	return prepare, err
}

// ParsePreparedReuse takes the preparation directory and the same lane and
// job-image arguments as prepare, without a Forge Lab checkout to execute.
func ParsePreparedReuse(repo string, args []string) (PrepareLive, error) {
	if len(args) < 2 || !filepath.IsAbs(args[0]) {
		return PrepareLive{}, fmt.Errorf("want <absolute prepared dir> <forgejo|gitlab|lane>... [job-image=<flavor>:<local image>...]: %w", errs.ErrUsage)
	}

	prepare := PrepareLive{Repo: repo, Dir: filepath.Clean(args[0]), JobImages: map[string]string{}}

	for _, argument := range args[1:] {
		if key, _, assignment := strings.Cut(argument, "="); assignment && (strings.HasPrefix(key, "build-") || key == "compiler-jobs") {
			prepare.Resources = append(prepare.Resources, argument)

			continue
		}

		if demoName.MatchString(argument) {
			prepare.Lanes = append(prepare.Lanes, argument)

			continue
		}

		flavor, image, err := parseJobImage(argument, prepare.JobImages)
		if err != nil {
			return PrepareLive{}, err
		}

		prepare.Flavors = append(prepare.Flavors, flavor)
		prepare.JobImages[flavor] = image
	}

	if len(prepare.Lanes) == 0 {
		return PrepareLive{}, fmt.Errorf("name what to prepare for: forgejo, gitlab or a lane: %w", errs.ErrUsage)
	}

	return prepare, nil
}

// parseJobImage reads a job-image=<flavor>:<local image> argument, refusing
// a flavor already in named.
func parseJobImage(argument string, named map[string]string) (string, string, error) {
	flavor, image, ok := strings.Cut(strings.TrimPrefix(argument, "job-image="), ":")

	switch {
	case !strings.HasPrefix(argument, "job-image=") || !ok:
		return "", "", fmt.Errorf("want forgejo, gitlab, a lane or job-image=<flavor>:<local image>, got %q: %w", argument, errs.ErrUsage)
	case !jobImageFlavor.MatchString(flavor):
		return "", "", fmt.Errorf("a job image flavor is lowercase letters, digits and hyphens, got %q: %w", flavor, errs.ErrUsage)
	case !localImageRef.MatchString(image):
		return "", "", fmt.Errorf("not a local image reference: %q: %w", image, errs.ErrUsage)
	case named[flavor] != "":
		return "", "", fmt.Errorf("job image flavor %s is named twice: %w", flavor, errs.ErrUsage)
	}

	return flavor, image, nil
}

// Run reads every fact the prepare needs, refusing before any effect, then
// prepares the directory: a prepare that fails leaves no prepared.env.
func (p PrepareLive) Run(ctx context.Context, getenv func(string) string, stderr io.Writer) error {
	facts, err := p.facts(ctx, getenv, stderr)
	if err != nil {
		return err
	}

	inputs, receiptErr := p.reuseInputs(ctx)
	if receiptErr == nil && inputs.Commit != facts.commit {
		receiptErr = fmt.Errorf("checkout changed while reading preparation inputs: %w", errs.ErrValidation)
	}

	if err := p.prepare(ctx, facts, stderr); err != nil {
		return err
	}

	if receiptErr == nil {
		var after reuseInputs
		if after, receiptErr = p.reuseInputs(ctx); receiptErr == nil {
			if !inputs.equal(after) {
				receiptErr = fmt.Errorf("inputs changed during preparation: %w", errs.ErrValidation)
			} else {
				receiptErr = p.writeReuseReceipt(ctx, inputs)
			}
		}
	}

	if receiptErr != nil {
		_, _ = fmt.Fprintf(stderr, "prepare-live: prepared for dispatch, but not eligible for verified reuse: %v\n", receiptErr)
	}

	return nil
}

func (p PrepareLive) facts(ctx context.Context, getenv func(string) string, stderr io.Writer) (preparedFacts, error) {
	// Each job image is published from local storage, after the builds: one
	// missing there would fail only then, so it is refused before them.
	for _, flavor := range p.Flavors {
		if runTool(ctx, nil, nil, io.Discard, io.Discard, "podman", "image", "exists", p.JobImages[flavor]) != nil {
			return preparedFacts{}, fmt.Errorf("the %s job image %s is not in local storage; pull it first: podman pull %s: %w",
				flavor, p.JobImages[flavor], p.JobImages[flavor], errs.ErrValidation)
		}
	}

	// Its public reference must be the image in local storage, which the lab
	// gets. Only the hosted GitHub cells take it, so one that cannot be read
	// is left out with the reason.
	facts := preparedFacts{public: map[string]string{}}

	for _, flavor := range p.Flavors {
		held, err := toolOutput(ctx, nil, stderr, "podman", "image", "inspect", "--format", "{{range .RepoDigests}}{{println .}}{{end}}", p.JobImages[flavor])
		if err != nil {
			return preparedFacts{}, err
		}

		if facts.public[flavor], err = PublicJobImage(ctx, p.JobImages[flavor], strings.Fields(held)); err != nil {
			_, _ = fmt.Fprintf(stderr, "prepare-live: no public %s job image recorded (%v); the hosted GitHub cells need nanolinter-image=%s:<reference>\n", flavor, err, flavor)
		}
	}

	settings, err := ResolveImageBuildOptions(p.Resources, getenv)
	if err != nil {
		return preparedFacts{}, err
	}

	facts.env, facts.buildArgs = imageBuildEnv(settings, getenv), settings[4:]

	// What is prepared is HEAD's, so a difference from it would be published
	// under HEAD's name and tested by nobody.
	changed, err := toolOutput(ctx, nil, stderr, "git", "-C", p.Repo, "status", "--short", "--untracked-files=all")
	if err != nil {
		return preparedFacts{}, err
	}

	if changed != "" {
		return preparedFacts{}, fmt.Errorf("the checkout has uncommitted changes, and what is prepared is HEAD without them; commit or stash them first:\n%s: %w", changed, errs.ErrValidation)
	}

	// The runtime targets are read before anything is built, so a lane whose
	// case takes a nanolinter flavor not given costs no build. Every image is
	// published under the contract's one account.
	if facts.targets, facts.published, err = PreparedRuntimeTargets(p.Repo, p.Lanes, p.Flavors); err != nil {
		return preparedFacts{}, err
	}

	endpoint, err := labForgejoEndpoint()
	if err != nil {
		return preparedFacts{}, err
	}
	if facts.account, err = labAccountOf(endpoint); err != nil {
		return preparedFacts{}, err
	}
	if facts.road, err = endpointRoad(endpoint); err != nil {
		return preparedFacts{}, err
	}

	if facts.arch, err = LabRunnerArch(); err != nil {
		return preparedFacts{}, err
	}

	facts.commit, err = toolOutput(ctx, nil, stderr, "git", "-C", p.Repo, "rev-parse", "--verify", "HEAD")

	return facts, err
}

func (p PrepareLive) prepare(ctx context.Context, facts preparedFacts, stderr io.Writer) (err error) {
	// Even small runs prepare the images up front. Check the publication
	// road before building archives that could push the forge into eviction.
	if _, err := verifyLabHeadroom(ctx, facts.road, "live image preparation", ""); err != nil {
		return err
	}

	if err := runTool(ctx, facts.env, nil, stderr, stderr, "bash", filepath.Join(p.Repo, "scripts/ci/engine-binary.sh"), "check"); err != nil {
		return err
	}

	if err := p.resetDir(); err != nil {
		return err
	}

	images := filepath.Join(p.Dir, preparedImagesDir)
	// An incomplete prepare has no usable image inventory. Keep the demo
	// checkouts for diagnosis, but don't leave gigabytes of failed exports
	// competing with the next attempt. This does not touch registry packages.
	defer func() {
		if err != nil {
			if cleanupErr := os.RemoveAll(images); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("remove incomplete image archives: %w", cleanupErr))
			}
		}
	}()

	if err := p.checkOutDemos(ctx, facts.env, stderr); err != nil {
		return err
	}

	recipe := func(args ...string) (string, error) {
		return toolOutput(ctx, facts.env, stderr, "just", append([]string{"--justfile", filepath.Join(p.Repo, "justfile")}, args...)...)
	}
	publish := func(name, image string) (string, error) {
		return toolOutput(ctx, facts.env, stderr, "just", "--justfile", filepath.Join(p.ForgeLab, "justfile"), "--working-directory", p.ForgeLab,
			"publish-image", "--account", facts.account, name, image)
	}

	entries := []string{"PREPARED_COMMIT=" + facts.commit}

	// A run pushes the kaniko job image from its archive, labelled for the
	// layer of its own account.
	value, err := recipe("kaniko-job-image-archive", images)
	if err != nil {
		return err
	}

	entries = append(entries, "FORGE_CI_LIVE_KANIKO_JOB_IMAGE_ARCHIVE="+value)

	signer := LiveImage{
		Repo: p.Repo, Kind: "signer", Arch: facts.arch, BuildArgs: facts.buildArgs,
		Archive: filepath.Join(images, "forge-ci-live-signer.tar"), ForgeLab: p.ForgeLab, Account: facts.account,
	}

	var reference bytes.Buffer
	if err := signer.Publish(ctx, &reference, stderr); err != nil {
		return err
	}

	entries = append(entries, "FORGE_CI_LIVE_SIGNER_IMAGE="+strings.TrimSpace(reference.String()), "FORGE_CI_LIVE_SIGNER_IMAGE_ARCHIVE="+signer.Archive)

	if value, err = recipe("buildah-job-image-archive", images); err != nil {
		return err
	}

	entries = append(entries, "FORGE_CI_LIVE_BUILDAH_JOB_IMAGE_ARCHIVE="+value)

	runtimes, err := runtimeImageEntries(facts, images, recipe, publish)
	if err != nil {
		return err
	}

	jobImages, err := p.jobImageEntries(ctx, facts, images, publish, stderr)
	if err != nil {
		return err
	}

	return p.writePreparedEnv(slices.Concat(entries, runtimes, jobImages), facts.commit, stderr)
}

// resetDir makes the directory the prepare's alone: new, empty or an earlier
// prepared directory, whose prepared.env goes first; it is left owner-only,
// with empty demos and images.
func (p PrepareLive) resetDir() error {
	present, err := os.ReadDir(p.Dir)

	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fmt.Errorf("%s is not a directory to prepare: %w", p.Dir, errors.Join(err, errs.ErrValidation))
	case len(present) > 0 && !isDir(filepath.Join(p.Dir, "demos")):
		return fmt.Errorf("%s is neither empty nor an earlier prepared directory: %w", p.Dir, errs.ErrValidation)
	}

	for _, path := range []string{reuseReceiptFile, PreparedEnvFile, "demos", preparedImagesDir} {
		if err := os.RemoveAll(filepath.Join(p.Dir, path)); err != nil {
			return err
		}
	}

	for _, path := range []string{p.Dir, filepath.Join(p.Dir, "demos"), filepath.Join(p.Dir, preparedImagesDir)} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return err
		}
	}

	return os.Chmod(p.Dir, 0o700) //nolint:gosec // 0o700: a directory needs the owner execute bit; it stays owner-only.
}

// checkOutDemos exports each consumer fixture's demo into demos.
func (p PrepareLive) checkOutDemos(ctx context.Context, env []string, stderr io.Writer) error {
	consumers, err := filepath.Glob(filepath.Join(p.Repo, "test/live/fixtures/consumers/*/consumer"))
	if err != nil {
		return err
	}

	for _, consumer := range consumers {
		name := filepath.Base(filepath.Dir(consumer))
		if err := runTool(ctx, env, nil, stderr, stderr, "bash", filepath.Join(p.Repo, "scripts/ci/demo-checkout.sh"), name, filepath.Join(p.Dir, "demos", name)); err != nil {
			return err
		}
	}

	return nil
}

// runtimeImageEntries saves each runtime target's image, as
// FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE_<TARGET>; the scenarios' go image is also
// FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE. A target a Forgejo case of the prepared
// lanes runs in beside its lint image, its Runtime, is published too, as
// RUNTIME_IMAGE_<TARGET>.
func runtimeImageEntries(facts preparedFacts, images string, recipe func(...string) (string, error), publish func(string, string) (string, error)) ([]string, error) {
	var entries []string

	for _, target := range facts.targets {
		if !runtimeTarget.MatchString(target) {
			return nil, fmt.Errorf("not a runtime target: %q: %w", target, errs.ErrValidation)
		}

		value, err := recipe("runtime-image-archive", target, images)
		if err != nil {
			return nil, err
		}

		entries = append(entries, "FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE_"+strings.ToUpper(target)+"="+value)
		if target == "go" {
			entries = append(entries, "FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE="+value)
		}

		if slices.Contains(facts.published, target) {
			published, err := publish("forge-ci-runtime-"+target, "localhost/forge-ci-runtime-"+target+":"+facts.commit)
			if err != nil {
				return nil, err
			}

			entries = append(entries, preparedRuntimeImagePrefix+strings.ToUpper(target)+"="+published)
		}
	}

	return entries, nil
}

// jobImageEntries publishes each nanolinter job image as JOB_IMAGE_<FLAVOR>,
// the reference a Forgejo case's CI_JOB_IMAGE takes, and saves it as
// LINT_IMAGE_ARCHIVE_<FLAVOR>, the archive a GitLab case's gate lints in.
func (p PrepareLive) jobImageEntries(ctx context.Context, facts preparedFacts, images string, publish func(string, string) (string, error), stderr io.Writer) ([]string, error) {
	var entries []string

	for _, flavor := range p.Flavors {
		published, err := publish("nanolinter-"+flavor, p.JobImages[flavor])
		if err != nil {
			return nil, err
		}

		archive := filepath.Join(images, "nanolinter-"+flavor+".tar")
		if err := runTool(ctx, facts.env, nil, stderr, stderr, "podman", "save", "--quiet", "--format", "docker-archive", "--output", archive, p.JobImages[flavor]); err != nil {
			return nil, err
		}

		key := flavorEnvKey(flavor)
		entries = append(entries, preparedJobImagePrefix+key+"="+published, preparedLintArchivePrefix+key+"="+archive)

		if facts.public[flavor] != "" {
			entries = append(entries, preparedPublicJobImagePrefix+key+"="+facts.public[flavor])
		}
	}

	return entries, nil
}

// writePreparedEnv writes prepared.env beside its place, checks it as a run
// will read it, then moves it in.
func (p PrepareLive) writePreparedEnv(entries []string, commit string, stderr io.Writer) error {
	staged, err := os.CreateTemp(p.Dir, ".prepared.env.")
	if err != nil {
		return err
	}

	_, err = staged.WriteString(strings.Join(entries, "\n") + "\n")
	if err = errors.Join(err, staged.Close()); err == nil {
		_, err = ReadPreparedEnvFile(staged.Name())
	}

	if err == nil {
		err = os.Rename(staged.Name(), filepath.Join(p.Dir, "prepared.env"))
	}

	if err != nil {
		return errors.Join(err, os.Remove(staged.Name()))
	}

	_, _ = fmt.Fprintf(stderr, "prepare-live: prepared %s for %s\n", filepath.Join(p.Dir, "prepared.env"), commit)

	return nil
}

// imageBuildEnv is this process's environment with the resolved build
// settings exported, as every child of a prepare inherits them: the limits
// and, for required limits, the Go compiler's own.
func imageBuildEnv(settings []string, getenv func(string) string) []string {
	env := append(os.Environ(), "FORGE_CI_IMAGE_BUILD_BUDGET="+settings[0])
	if settings[0] != resourceRequiredMode {
		return env
	}

	cpus, memory, jobs := settings[1], settings[2], settings[3]

	return append(env, "FORGE_CI_IMAGE_BUILD_CPUS="+cpus, "FORGE_CI_IMAGE_BUILD_MEMORY_MIB="+memory, "FORGE_CI_IMAGE_BUILD_COMPILER_JOBS="+jobs,
		"GOMAXPROCS="+jobs, "GOMEMLIMIT="+memory+"MiB", "GOFLAGS="+strings.TrimSpace(getenv("GOFLAGS")+" -p="+jobs))
}

// runTool runs name; a nil env is this process's.
func runTool(ctx context.Context, env []string, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
	command := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: runs the tools prepare names, without a shell.
	command.Env, command.Stdin, command.Stdout, command.Stderr = env, stdin, stdout, stderr

	return command.Run()
}

// toolOutput is runTool's stdout, trimmed.
func toolOutput(ctx context.Context, env []string, stderr io.Writer, name string, args ...string) (string, error) {
	var out bytes.Buffer

	err := runTool(ctx, env, nil, &out, stderr, name, args...)

	return strings.TrimSpace(out.String()), err
}
