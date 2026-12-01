// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

// Package buildah shells out to the daemonless `buildah` binary to build
// container images, the forge-neutral, action-free replacement for
// docker/setup-buildx-action + docker/build-push-action. forge-ci builds
// one native platform per invocation (the multi-arch index is assembled later
// by the ggcr ociregistry adapter), which is exactly buildah's sweet
// spot — no QEMU, no BuildKit daemon, no GitHub-marketplace action.
//
// This adapter builds and exports local OCI layouts. Registry uploads belong to
// the ggcr ociregistry adapter: buildah cannot push without creating a tag,
// and a per-arch tag could not later be removed without deleting the manifest
// the multi-arch index references. Splitting build (buildah) from publish
// (ggcr) keeps each tool to what it does cleanly.
//
// buildah reads the same {"auths":…} credentials written by `container login`
// ($REGISTRY_AUTH_FILE / $DOCKER_CONFIG), so authentication is already
// forge-neutral and shared with cosign/skopeo/podman.
package buildah

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/retry"
	"github.com/diggsweden/forge-ci/internal/safeexec"
)

const imageCleanupTimeout = 30 * time.Second

// Adapter wraps the buildah binary. Bin is overridable for tests; Global holds
// buildah GLOBAL flags (placed before the subcommand) such as
// --storage-driver/--root, used by hermetic integration tests and by operators
// who need a non-default storage backend.
type Adapter struct {
	Bin    string   // empty → "buildah"
	Global []string // global flags before the subcommand (e.g. --storage-driver vfs)
	// RetryDelay is the wait before a build that could not reach a registry
	// runs again; zero is container.RegistryRetryDelay. Tests shorten it.
	RetryDelay time.Duration
}

// New returns an Adapter using the system buildah with default storage.
func New() *Adapter { return &Adapter{} }

// Build runs the load or local-export build described by req. Load builds into
// local container storage under req.ImageRef (smoke-test flows); local exports
// a stage's filesystem to req.OutputDir (binary extraction). Neither pushes;
// an OCI layout goes through BuildToLayout.
func (a *Adapter) Build(ctx context.Context, req container.BuildRequest, out io.Writer) error {
	if err := req.Validate(); err != nil {
		return err
	}

	switch req.Mode {
	case container.BuildModeLoad:
		return a.runBuild(ctx, out, registryAuthEnv(req.AuthFile), req.SourceDateEpoch, a.buildArgs(req, "-t", req.ImageRef)...)
	case container.BuildModeLocal:
		return a.runBuild(ctx, out, registryAuthEnv(req.AuthFile), req.SourceDateEpoch, a.buildArgs(req, "--output", "type=local,dest="+req.OutputDir)...)
	default:
		return fmt.Errorf("unknown build output mode %q: %w", req.Mode, errs.ErrUsage)
	}
}

// BuildToLayout builds the image and exports it to an OCI image layout in
// layoutDir, ready for the ggcr adapter to scan or publish. It builds to
// an image ID (no tag), exports it, and removes the staged image from storage.
func (a *Adapter) BuildToLayout(ctx context.Context, req container.BuildRequest, layoutDir string, out io.Writer) error {
	if err := req.Validate(); err != nil {
		return err
	}

	iidFile, err := os.CreateTemp("", "forge-ci-iid-*")
	if err != nil {
		return fmt.Errorf("create image-id file: %w", err)
	}

	iidPath := iidFile.Name()
	_ = iidFile.Close()

	defer func() { _ = os.Remove(iidPath) }()

	if err = a.runBuild(ctx, out, registryAuthEnv(req.AuthFile), req.SourceDateEpoch, a.buildArgs(req, "--iidfile", iidPath)...); err != nil {
		return err
	}

	idBytes, err := os.ReadFile(iidPath) //nolint:gosec // path is our own mktemp.
	if err != nil {
		return fmt.Errorf("read image id: %w", err)
	}

	imageID := strings.TrimSpace(string(idBytes))

	// Best-effort removal of the staged image from local storage once exported.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), imageCleanupTimeout)
		defer cancel()

		_ = a.run(cleanup, io.Discard, a.global("rmi", "--force", imageID)...)
	}()

	return a.run(ctx, out, a.global("push", imageID, "oci:"+layoutDir+":image")...)
}

// CommandExists also recognizes networking helpers in Buildah's standard
// helper directories, which Debian does not put on PATH.
func (a *Adapter) CommandExists(name string) bool {
	return commandExists(name, []string{"/usr/lib/podman", "/usr/libexec/podman"})
}

func commandExists(name string, helperDirs []string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}

	if name == "netavark" || name == "aardvark-dns" {
		for _, dir := range helperDirs {
			if _, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
				return true
			}
		}
	}

	return false
}

// InfoDriver returns buildah's selected graph driver for the supplied env.
func (a *Adapter) InfoDriver(ctx context.Context, env []string) (string, error) {
	out, err := a.outputWithEnv(ctx, env, "info", "--format", "{{.store.GraphDriverName}}")
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(out), nil
}

// InfoJSON returns buildah info for diagnostics.
func (a *Adapter) InfoJSON(ctx context.Context, env []string) ([]byte, error) {
	out, err := a.outputBytesWithEnv(ctx, env, "info")
	if err != nil {
		return nil, err
	}

	return out, nil
}

// ProbeBuild builds and removes a tiny scratch image to prove storage works.
func (a *Adapter) ProbeBuild(ctx context.Context, env []string, probeDir, image string, out io.Writer) error {
	args := append(a.global("bud"), chrootIsolation()...)
	args = append(args, "--pull=never", "--tag", image, probeDir)

	if err := a.runWithEnv(ctx, out, env, args...); err != nil {
		return err
	}

	return a.RemoveImage(ctx, env, image, out)
}

// RemoveImage removes an image from local Buildah storage.
func (a *Adapter) RemoveImage(ctx context.Context, env []string, image string, out io.Writer) error {
	return a.runWithEnv(ctx, out, env, a.global("rmi", image)...)
}

// chrootIsolation returns the flags of a build that runs inside the job's own
// container: chroot isolation, and the network stated as the host's.
//
// Under chroot isolation a RUN step shares the caller's network namespace;
// buildah creates none. With the network left to its default, buildah 1.28
// (Debian 12) nevertheless writes the step's /etc/resolv.conf as for a private
// namespace: loopback nameservers are dropped, and when none remain the file
// names public resolvers (8.8.8.8 and its siblings) instead. A job container
// whose only resolver is a loopback one (Docker's 127.0.0.11 on a user-defined
// network) then builds with resolvers the job itself never asks, and fails
// where only the job's resolver is reachable. Buildah 1.39 (Debian 13) keeps
// the job's file by default. --network host says what chroot isolation does,
// so both keep it. It grants nothing: the step was already in the job's
// network namespace.
func chrootIsolation() []string {
	return append([]string{"--isolation", "chroot"}, hostNetwork()...)
}

// hostNetwork runs RUN steps in the job's network namespace, so they resolve
// names the way the job does.
//
// A consumer build keeps buildah's isolation, and on a hosted GitHub runner
// that is rootless with a private slirp4netns or pasta namespace. Its
// resolv.conf keeps slirp's forwarder, which answers A but not AAAA, and the
// host's uplink resolver, which is unreachable from the namespace. glibc
// settles for the A answer; musl fails the lookup, so every apk step of an
// Alpine image failed with "DNS: transient error". On the host network a RUN
// step reaches what the job's own steps reach, which includes the host's
// loopback services and ports a slirp namespace would hide: the build is
// trusted like the job, as on every other build path here.
func hostNetwork() []string {
	return []string{"--network", "host"}
}

// registryRetry returns the flags that retry a build's registry pulls and
// pushes; see container.RegistryRetries.
func registryRetry() []string {
	return []string{"--retry", strconv.Itoa(container.RegistryRetries), "--retry-delay", container.RegistryRetryDelay.String()}
}

// buildArgs assembles `buildah build` argv from the request. modeArgs are the
// mode-specific flags (-t / --output / --iidfile); the build context is last.
func (a *Adapter) buildArgs(req container.BuildRequest, modeArgs ...string) []string {
	args := append(a.global("build"), hostNetwork()...)
	args = append(args, registryRetry()...)

	if req.AuthFile != "" {
		args = append(args, "--authfile", req.AuthFile)
	}

	if req.Containerfile != "" {
		args = append(args, "-f", req.Containerfile)
		args = append(args, ignoreFileArgs(req.Containerfile)...)
	}

	if req.Platform != "" {
		args = append(args, "--platform", req.Platform)
	}

	if req.Target != "" {
		args = append(args, "--target", req.Target)
	}

	for _, buildArg := range req.BuildArgs {
		args = append(args, "--build-arg", buildArg)
	}

	for _, s := range req.Secrets {
		args = append(args, "--secret", s)
	}

	for _, l := range req.Labels {
		args = append(args, "--label", l)
	}

	// Normalize image-config and layer timestamps. Matching digests also require
	// matching labels, base images and deterministic build output. --timestamp is
	// supported by older Buildah versions that lack --source-date-epoch.
	if req.SourceDateEpoch != "" {
		args = append(args, "--timestamp", req.SourceDateEpoch)
	}

	args = append(args, cacheArgs(req)...)
	args = append(args, modeArgs...)
	args = append(args, req.Context)

	return args
}

// cacheArgs returns the forge-neutral registry layer-cache flags (replacing the
// GitHub-specific type=gha). The cache repository is always imported
// (best-effort) with --layers; CachePush additionally exports it (trusted push
// only). No cache repository → nil.
func cacheArgs(req container.BuildRequest) []string {
	ref := req.CacheRepo
	if ref == "" {
		return nil
	}

	args := []string{"--layers", "--cache-from", ref}
	if req.CachePush {
		args = append(args, "--cache-to", ref)
	}

	return args
}

// global returns a fresh argv beginning with buildah's global flags followed by
// sub, so callers never alias the shared Global slice.
func (a *Adapter) global(sub ...string) []string {
	args := append([]string{}, a.Global...)

	return append(args, sub...)
}

// run invokes buildah, streaming combined output to w so the build log lands in
// CI as it happens. On failure the captured tail is folded into the classified
// error (redacted, defending against a build that echoes secret material).
func (a *Adapter) run(ctx context.Context, w io.Writer, args ...string) error {
	return a.runWithEnv(ctx, w, nil, args...)
}

func (a *Adapter) runWithEnv(ctx context.Context, w io.Writer, env []string, args ...string) error {
	return a.runWithCommandEnv(ctx, w, append(safeexec.ImageBuilderEnv(os.Environ()), env...), args...)
}

// runBuild runs a build, and runs it again while Buildah ends on a registry
// or host it could not reach; see retryUnreached.
func (a *Adapter) runBuild(ctx context.Context, out io.Writer, env []string, timestamp string, args ...string) error {
	return a.retryUnreached(ctx, out, func() error {
		return a.runBuildWithEnv(ctx, out, env, timestamp, args...)
	})
}

// retryUnreached runs build until it succeeds, fails for another reason
// than an unreachable dependency, or has had container.RegistryRetries more
// attempts container.RegistryRetryDelay apart.
//
// Buildah's own --retry does not cover this. It asks containers/common's
// retry.IsErrorRetryable, which retries a *net.DNSError only when it timed
// out: a name server that answers SERVFAIL ("server misbehaving") or
// NXDOMAIN ("no such host") ends the pull of a FROM image at once, however
// short the outage. The engine already classes that failure from Buildah's
// report (errs.BuildahReport), as it classes every tool's, so the build is
// run again on the class instead. A RUN step that fails is the build's own
// failure and is not run again.
func (a *Adapter) retryUnreached(ctx context.Context, out io.Writer, build func() error) error {
	return retry.Run(ctx, nil, container.RegistryRetries+1, retry.Delay(a.RetryDelay, container.RegistryRetryDelay), func() error {
		err := build()
		if err != nil && !errs.Retriable(err) {
			return retry.Permanent(err)
		}

		return err
	}, retry.WithBackoff(retry.Constant), retry.OnRetry(func(attempt, attempts int, wait time.Duration, _ error) {
		if out != nil {
			_, _ = fmt.Fprintf(out, "buildah could not reach a registry (attempt %d/%d); building again in %s...\n", attempt, attempts, wait)
		}
	}))
}

// runBuildWithEnv keeps --timestamp authoritative. Newer Buildah defaults
// --source-date-epoch from SOURCE_DATE_EPOCH and rejects it alongside
// --timestamp, even when both values agree. Keep --timestamp's layer and config
// normalization and older-version support; without it, leave Buildah's defaults
// alone. Explicit build arguments are passed through unchanged.
func (a *Adapter) runBuildWithEnv(ctx context.Context, out io.Writer, env []string, timestamp string, args ...string) error {
	env = append(safeexec.ImageBuilderEnv(os.Environ()), env...)
	if timestamp != "" {
		env = safeexec.EnvWithout(env, "SOURCE_DATE_EPOCH")
	}

	return a.runWithCommandEnv(ctx, out, env, args...)
}

func (a *Adapter) runWithCommandEnv(ctx context.Context, w io.Writer, env []string, args ...string) error {
	cmd := safeexec.Command(ctx, a.bin(), args...)

	// One writer for both streams keeps them in the order buildah wrote
	// them, and keeps a single goroutine writing to w.
	var said bytes.Buffer

	heard := io.Writer(&said)
	if w != nil {
		heard = io.MultiWriter(w, &said)
	}

	cmd.Stdout = heard
	cmd.Stderr = heard
	cmd.Env = env

	err := cmd.Run()
	if err == nil {
		return nil
	}

	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		// The class is read from the error buildah ended on: a registry it
		// could not reach is the dependency being unavailable, and every
		// other failure is the build's own.
		report := strings.TrimPrefix(errs.BuildahReport(said.String()), "Error: ")

		return safeexec.ExitFailure(err, a.bin(), safeexec.FirstArg(args), report)
	}

	// A buildah that did not start keeps safeexec's class.
	return safeexec.WrapError(err, a.bin(), safeexec.FirstArg(args))
}

func (a *Adapter) outputWithEnv(ctx context.Context, env []string, args ...string) (string, error) {
	out, err := a.outputBytesWithEnv(ctx, env, args...)

	return string(out), err
}

func (a *Adapter) outputBytesWithEnv(ctx context.Context, env []string, args ...string) ([]byte, error) {
	cmd := safeexec.Command(ctx, a.bin(), args...)

	cmd.Env = append(safeexec.ImageBuilderEnv(os.Environ()), env...)

	// Output, not CombinedOutput: callers parse this. InfoDriver reads it as
	// the graph-driver name and compares it to the configured one, and buildah
	// writes warnings to stderr while exiting 0 -- a "WARN[0000] Failed to
	// decode the keys ..." line from a system storage.conf would be returned
	// as the driver name and fail that comparison with a nonsense message.
	// On failure stderr is the diagnosis -- "buildah info: exit status 1"
	// alone once left a hosted runner's storage refusal unexplained -- so it
	// travels on the error, redacted, the way the mise adapter does it.
	var stderr bytes.Buffer

	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		wrapped := safeexec.WrapError(err, a.bin(), safeexec.FirstArg(args))
		if stderr.Len() == 0 {
			return nil, wrapped
		}

		return nil, fmt.Errorf("%w\n%s", wrapped, safeexec.RedactKeyMaterial(stderr.Bytes()))
	}

	return out, nil
}

func (a *Adapter) bin() string {
	if a.Bin != "" {
		return a.Bin
	}

	return "buildah"
}
