// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// imageKindKanikoJob is the kaniko job image, the one kind a hosted GitHub
// run also publishes.
const imageKindKanikoJob = "kaniko-job"

// liveImageInputs are what each live job image is built from, relative to
// the repository: its build context first, then every path the image is
// keyed on. The image is tagged with the commit, so these must be that
// commit's.
var liveImageInputs = map[string][]string{
	// The signer's Containerfile, its ignore file and the one script it copies.
	"signer":           {".", "containers/signer", ".forgejo/scripts/verify-signer-toolchain.sh"},
	imageKindKanikoJob: {"containers/kaniko-job", "containers/kaniko-job"},
	"buildah-job":      {"containers/buildah-job", "containers/buildah-job"},
}

// LiveImage is one job image of this checkout's HEAD, built natively for the
// runners it is for and published to the lab registry through Forge Lab, or,
// for the hosted GitHub cells' kaniko job image, to the organization's GHCR.
type LiveImage struct {
	Repo      string   // the repository root
	Kind      string   // signer, kaniko-job or buildah-job
	Arch      string   // the target runners' architecture
	Source    string   // its org.opencontainers.image.source label; empty for none
	BuildArgs []string // the requested podman build resource limits
	Archive   string   // where it is also saved as a docker-archive; empty for nowhere

	ForgeLab string // the Forge Lab checkout publishing it, with Account
	Account  string

	GHCR      string // the GHCR repository it is pushed to instead, with TokenFile and User
	TokenFile string
	User      string
}

// ResolveLiveImage reads what `preflight publish-image <kind> <forge lab
// checkout|github> [<archive>]` publishes, before anything is built: the
// build limits, the target runners' architecture and, for the lab, the
// contract account, which Forge Lab checks the contract it reads against.
func ResolveLiveImage(repo string, args []string, getenv func(string) string) (LiveImage, error) {
	usage := fmt.Errorf("want <signer|kaniko-job|buildah-job> <absolute Forge Lab checkout> [<absolute archive>], or kaniko-job github [<absolute archive>]: %w", errs.ErrUsage)
	if len(args) < 2 || len(args) > 3 || liveImageInputs[args[0]] == nil {
		return LiveImage{}, usage
	}

	image := LiveImage{Repo: repo, Kind: args[0]}
	if len(args) == 3 {
		image.Archive = args[2]
		if !filepath.IsAbs(image.Archive) {
			return LiveImage{}, usage
		}
	}

	settings, err := ResolveImageBuildInvocation("", "", "", "", getenv)
	if err != nil {
		return LiveImage{}, err
	}

	image.BuildArgs = settings[4:]

	if image.Kind == imageKindKanikoJob && args[1] == provider.ForgeGitHub.String() {
		return image.forGitHub(getenv)
	}

	image.ForgeLab = args[1]
	if info, err := os.Stat(filepath.Join(image.ForgeLab, "justfile")); !filepath.IsAbs(image.ForgeLab) || err != nil || !info.Mode().IsRegular() {
		return LiveImage{}, usage
	}

	return image.forLab()
}

// Publish builds the image, unless a local build of the commit with the same
// source is there, publishes it, prints the digest-pinned reference, and
// only that, on stdout, then saves the archive. Every tool's own output goes
// to stderr.
func (image LiveImage) Publish(ctx context.Context, stdout, stderr io.Writer) error {
	run := func(stdin io.Reader, out io.Writer, name string, args ...string) error {
		return runTool(ctx, nil, stdin, out, stderr, name, args...)
	}
	output := func(name string, args ...string) (string, error) {
		return toolOutput(ctx, nil, stderr, name, args...)
	}

	if err := image.requireTools(); err != nil {
		return err
	}

	if err := image.requireNativeEngine(output); err != nil {
		return err
	}

	if err := image.requireCommittedInputs(output); err != nil {
		return err
	}

	commit, err := output("git", "-C", image.Repo, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}

	local := "localhost/forge-ci-live-" + image.Kind + ":" + commit
	if err := image.buildOrReuse(run, output, local, commit, stderr); err != nil {
		return err
	}

	if image.GHCR != "" {
		if err := image.pushToGHCR(run, local, commit, stdout, stderr); err != nil {
			return err
		}
	} else {
		// Forge Lab publishes under the account's own owner, on the road and
		// registry of the account's contract, and prints the digest reference
		// as its one line of stdout. The package name is outside the fci-
		// prefix, so a prefix reset on the lab does not delete it.
		if err := run(nil, stdout, "just", "--justfile", filepath.Join(image.ForgeLab, "justfile"), "--working-directory", image.ForgeLab,
			"publish-image", "--account", image.Account, "forge-ci-live-"+image.Kind, local); err != nil {
			return err
		}
	}

	if image.Archive == "" {
		return nil
	}

	if err := os.Remove(image.Archive); err != nil && !os.IsNotExist(err) {
		return err
	}

	return run(nil, stderr, "podman", "save", "--quiet", "--format", "docker-archive", "--output", image.Archive, local)
}

// forGitHub is image for the hosted cells: the source label
// publish-container.yml admits it by, the GHCR repository and the hosted
// runners' architecture, from the session.
func (image LiveImage) forGitHub(getenv func(string) string) (LiveImage, error) {
	target, err := GitHubKanikoJobTarget(getenv)
	if err != nil {
		return LiveImage{}, err
	}

	fields := strings.Split(target, "\t")
	image.Source, image.GHCR, image.Arch = fields[0], fields[1], fields[2]
	image.TokenFile, image.User = getenv(externalRegistryTokenFileEnv), getenv(externalRegistryUserEnv)

	return image, nil
}

// forLab is image for the lab: its runners' architecture, the contract
// account and, for the kaniko job image, the source label a run admits it by.
func (image LiveImage) forLab() (LiveImage, error) {
	var err error

	if image.Kind == imageKindKanikoJob {
		// A run admits it only when its source label names the repository
		// the layer runs from: the account's consumer trial scratch layer.
		if image.Source, err = ConsumerTrialLayerURL(); err != nil {
			return LiveImage{}, err
		}
	}

	if image.Arch, err = LabRunnerArch(); err != nil {
		return LiveImage{}, err
	}

	image.Account, err = LabForgejoAccount()

	return image, err
}

// requireTools says which tool a publish needs is not on PATH, before
// anything is built.
func (image LiveImage) requireTools() error {
	tools := []string{"podman", "git"}
	if image.GHCR == "" {
		tools = append(tools, "just")
	}

	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("%s is not on PATH: %w", tool, errs.ErrValidation)
		}
	}

	return nil
}

// requireNativeEngine refuses a podman engine of another architecture than
// the target runners': the build executes the image's own steps, so it must
// run natively, and the engine that builds it is asked (on macOS a VM, not
// this host).
func (image LiveImage) requireNativeEngine(output func(string, ...string) (string, error)) error {
	engineArch, err := output("podman", "info", "--format", "{{.Host.Arch}}")
	if err != nil {
		return fmt.Errorf("cannot ask podman for its host architecture: %w", err)
	}

	if engineArch != image.Arch {
		return fmt.Errorf("the target runners are linux/%s and the %s build runs the image; use a podman engine on a native %s host (this engine is %s): %w",
			image.Arch, image.Kind, image.Arch, engineArch, errs.ErrValidation)
	}

	return nil
}

// requireCommittedInputs refuses uncommitted changes to the paths the image
// is keyed on, as the image is tagged with the commit.
func (image LiveImage) requireCommittedInputs(output func(string, ...string) (string, error)) error {
	changed, err := output("git", append([]string{"-C", image.Repo, "status", "--short", "--untracked-files=all", "--"}, liveImageInputs[image.Kind][1:]...)...)
	if err != nil {
		return err
	}

	if changed != "" {
		return fmt.Errorf("the %s image inputs have uncommitted changes; commit or stash them first:\n%s: %w", image.Kind, changed, errs.ErrValidation)
	}

	return nil
}

// buildOrReuse builds the image as local, unless a local build of the commit
// is there. A local build is reused only when it names the same source, so a
// kaniko job image is never published for another lab.
func (image LiveImage) buildOrReuse(run func(io.Reader, io.Writer, string, ...string) error, output func(string, ...string) (string, error), local, commit string, stderr io.Writer) error {
	if run(nil, io.Discard, "podman", "image", "exists", local) == nil && (image.Source == "" || sourceLabel(output, local) == image.Source) {
		_, _ = fmt.Fprintf(stderr, "live: reusing the %s image built for %s\n", image.Kind, commit)

		return nil
	}

	if len(image.BuildArgs) > 0 {
		_, _ = fmt.Fprintln(stderr, "image build: native limits requested; enforcement unmeasured; reserve host/non-RUN/disk separately")
	}

	build := append([]string{"build"}, image.BuildArgs...)

	build = append(build, "--platform", "linux/"+image.Arch,
		"--file", filepath.Join(image.Repo, "containers", image.Kind, "Containerfile"),
		"--label", "org.opencontainers.image.revision="+commit)
	if image.Source != "" {
		build = append(build, "--label", "org.opencontainers.image.source="+image.Source)
	}

	return run(nil, stderr, "podman", append(build, "--tag", local, filepath.Join(image.Repo, liveImageInputs[image.Kind][0]))...)
}

// pushToGHCR pushes local to the organization's package. The token reaches
// podman on stdin alone, and its login lives in a private auth file removed
// after. The package is created private: make it public once in its
// settings, so the hosted runners can pull it.
func (image LiveImage) pushToGHCR(run func(io.Reader, io.Writer, string, ...string) error, local, commit string, stdout, stderr io.Writer) error {
	auth, err := os.MkdirTemp("", "forge-ci-live-ghcr-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(auth) }()

	token, err := os.Open(image.TokenFile)
	if err != nil {
		return err
	}
	defer func() { _ = token.Close() }() // Read-only descriptor.

	authFile, digestFile := filepath.Join(auth, "auth.json"), filepath.Join(auth, "digest")
	if err := run(token, stderr, "podman", "login", "--authfile", authFile, "--username", image.User, "--password-stdin", strings.Split(image.GHCR, "/")[0]); err != nil {
		return err
	}

	if err := run(nil, stderr, "podman", "push", "--authfile", authFile, "--digestfile", digestFile, local, "docker://"+image.GHCR+":"+commit); err != nil {
		return err
	}

	digest, err := os.ReadFile(digestFile) //nolint:gosec // G304: the file podman just wrote in our private directory.
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(stdout, "%s@%s\n", image.GHCR, strings.TrimSpace(string(digest)))

	return err
}

func sourceLabel(output func(string, ...string) (string, error), image string) string {
	label, _ := output("podman", "image", "inspect", "--format", `{{index .Labels "org.opencontainers.image.source"}}`, image)

	return label
}
