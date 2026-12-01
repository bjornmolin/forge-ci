// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package toolchain

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/jobuser"
	"github.com/diggsweden/forge-ci/internal/retry"
)

// A mise install that cannot reach a download host is tried four times,
// 10, 20 and 30 seconds apart by default: the waits double from the
// configured delay up to miseInstallMaxWait, a minute in all, which outlasts
// a name server or a link that is gone for about that long.
const (
	defaultMiseInstallAttempts = 4
	defaultMiseInstallDelay    = 10 * time.Second
	miseInstallMaxWait         = 30 * time.Second
	// defaultMiseHTTPTimeout replaces mise's own 30 seconds for a connection
	// or a pause between reads, which a slow or briefly stalled link to a
	// tool's download host exceeds.
	defaultMiseHTTPTimeout = 2 * time.Minute
)

const (
	// miseCommandInstall is the mise subcommand that installs declared tools.
	miseCommandInstall = "install"
	// toolGo is the mise runtime name for the Go toolchain.
	toolGo = "go"
	// toolRust is the mise runtime name for the Rust toolchain.
	toolRust = "rust"
)

// InstallMiseToolsInput drives `forge-ci toolchain install-mise-tools`.
type InstallMiseToolsInput struct {
	Root          string
	Locked        string
	Tools         string
	RetryAttempts int
	RetryDelay    time.Duration
	// HTTPTimeout is handed to mise as MISE_HTTP_TIMEOUT, in whole seconds:
	// how long mise waits for a connection or between two reads of a
	// response. Zero takes defaultMiseHTTPTimeout.
	HTTPTimeout time.Duration
}

// InstallMiseTools runs the setup-toolchain mise install orchestration: sanitize
// child env, install declared backend runtimes first, install rustup/toolchain
// when declared, then install either the selected tool subset or the full config.
// Every mise install is a download, and so are the rustup calls that bring the
// toolchain rust-toolchain.toml pins, so each one is retried.
func InstallMiseTools(ctx context.Context, runner MiseRunner, out io.Writer, in InstallMiseToolsInput) error { //nolint:cyclop // evidence and subset preflight precede runtime bootstrap and ordered tool installation.
	if runner == nil {
		return fmt.Errorf("mise runner is required: %w", errs.ErrUsage)
	}

	locked, err := parseMiseLocked(in.Locked)
	if err != nil {
		return err
	}

	httpTimeout, err := miseHTTPTimeout(in.HTTPTimeout)
	if err != nil {
		return err
	}

	root := in.Root
	if root == "" {
		root = "."
	}

	configs, _, err := readMiseConfigs(root)
	if err != nil {
		return err
	}

	if err = validateToolchainEvidence(root, locked); err != nil {
		return err
	}

	tools := strings.Fields(in.Tools)

	configs, err = selectedMiseTools(configs, tools)
	if err != nil {
		return err
	}

	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}

	runner = rootedMiseRunner{MiseRunner: runner, root: root}

	env, err := miseInstallEnv(os.Environ(), locked)
	if err != nil {
		return err
	}

	env = envWithOverrides(env, map[string]string{"MISE_HTTP_TIMEOUT": httpTimeout})

	flags := miseInstallFlags(locked)
	retried := miseRetrier{runner: runner, out: out, attempts: miseRetryAttempts(in.RetryAttempts), delay: miseRetryDelay(in.RetryDelay)}
	install := func(tools ...string) error {
		args := append(append([]string{miseCommandInstall}, flags...), tools...)

		return retried.run(ctx, env, args...)
	}

	for _, tool := range []string{"uv", toolGo, toolRust} {
		if toolDeclared(configs, tool) {
			if err = install(tool); err != nil {
				return err
			}
		}
	}

	if rustupDeclared(configs) {
		if err = install("aqua:rust-lang/rustup"); err != nil {
			return err
		}

		if env, err = rustupToolchainEnv(ctx, retried, env, root, flags); err != nil {
			return err
		}
	}

	return install(tools...)
}

// rustupToolchainEnv runs `rustup show` when the repository pins a toolchain
// via rust-toolchain.toml and prepends the rustup-managed cargo bin directory
// to PATH in the returned environment. rustup downloads the pinned toolchain in
// whichever of the two calls first finds it missing, so both are retried.
func rustupToolchainEnv(ctx context.Context, retried miseRetrier, env []string, root string, flags []string) ([]string, error) {
	hasRustToolchain, err := regularFileExists(root, "rust-toolchain.toml")
	if err != nil {
		return nil, err
	}

	if !hasRustToolchain {
		return env, nil
	}

	execArgs := append(append([]string{"exec", "--no-deps"}, flags...), "aqua:rust-lang/rustup", "--", "rustup")
	if err = retried.run(ctx, env, append(execArgs, "show")...); err != nil {
		return nil, err
	}

	cargoPath, err := retried.output(ctx, env, append(execArgs, "which", "cargo")...)
	if err != nil {
		return nil, fmt.Errorf("resolve rustup cargo path: %w", err)
	}

	cargoPath = strings.TrimSpace(cargoPath)
	if cargoPath == "" {
		return nil, fmt.Errorf("resolve rustup cargo path: empty output: %w", errs.ErrValidation)
	}

	return prependEnvPath(env, filepath.Dir(cargoPath)), nil
}

func runMise(ctx context.Context, runner MiseRunner, env []string, out io.Writer, args ...string) error {
	stdout, err := runner.Run(ctx, env, args...)
	if stdout != "" && out != nil {
		_, _ = fmt.Fprintln(out, stdout)
	}

	return err
}

// miseRetrier runs one mise call up to attempts times, waiting delay and
// then twice the last wait, up to miseInstallMaxWait, between them. Only a
// call that states a transport failure is tried again, and it ends as the
// dependency being unavailable; a refused checksum, a status and every other
// failure of mise or rustup returns at once as the tool's own.
type miseRetrier struct {
	runner   MiseRunner
	out      io.Writer
	attempts int
	delay    time.Duration
}

// run prints what each attempt wrote to stdout.
func (m miseRetrier) run(ctx context.Context, env []string, args ...string) error {
	return m.retry(ctx, args, func() error {
		return runMise(ctx, m.runner, env, m.out, args...)
	})
}

// output returns what the attempt that succeeded wrote to stdout.
func (m miseRetrier) output(ctx context.Context, env []string, args ...string) (string, error) {
	var stdout string

	err := m.retry(ctx, args, func() error {
		var runErr error

		stdout, runErr = m.runner.Run(ctx, env, args...)

		return runErr
	})

	return stdout, err
}

func (m miseRetrier) retry(ctx context.Context, args []string, call func() error) error {
	return retry.Run(ctx, nil, m.attempts, m.delay, func() error {
		err := call()
		if err == nil {
			return nil
		}

		class := errs.ToolFailure(errs.MiseReport(err.Error()))
		if !errs.Retriable(class) {
			return retry.Permanent(err)
		}

		//nolint:errorlint // flattened: the tool's failure class must not outrank the retriable one.
		return fmt.Errorf("%v: %w", err, class)
	}, retry.WithBackoff(retry.Exponential), retry.WithMaxWait(max(m.delay, miseInstallMaxWait)), retry.OnRetry(func(attempt, total int, _ time.Duration, _ error) {
		if m.out != nil {
			_, _ = fmt.Fprintf(m.out, "mise %s failed (attempt %d/%d); retrying...\n", strings.Join(args, " "), attempt, total)
		}
	}))
}

func miseInstallFlags(locked bool) []string {
	if locked {
		return []string{"--locked"}
	}

	return nil
}

func miseRetryAttempts(value int) int {
	if value <= 0 {
		return defaultMiseInstallAttempts
	}

	return value
}

func miseRetryDelay(value time.Duration) time.Duration {
	if value < 0 {
		return 0
	}

	if value == 0 {
		return defaultMiseInstallDelay
	}

	return value
}

// miseHTTPTimeout renders the MISE_HTTP_TIMEOUT value: whole seconds with the
// unit mise's Duration settings take.
func miseHTTPTimeout(value time.Duration) (string, error) {
	if value == 0 {
		value = defaultMiseHTTPTimeout
	}

	if value < time.Second || value%time.Second != 0 {
		return "", fmt.Errorf("mise HTTP timeout must be a positive number of whole seconds, got %s: %w", value, errs.ErrUsage)
	}

	return fmt.Sprintf("%ds", int64(value/time.Second)), nil
}

func miseInstallEnv(env []string, locked bool) ([]string, error) {
	home, err := jobuser.Home()
	if err != nil {
		return nil, err
	}

	// A forge token the job holds for its own work never reaches mise, which
	// reads each of these (GITLAB_TOKEN, CI_JOB_TOKEN and CODEBERG_TOKEN in
	// its gitlab and ubi backends); a MISE_ one is mise's own and kept when set.
	drop := map[string]bool{
		"GITHUB_TOKEN": true, "GH_TOKEN": true, "GITHUB_API_TOKEN": true, "FORGEJO_TOKEN": true, "GITEA_TOKEN": true,
		"CODEBERG_TOKEN": true, "GITLAB_TOKEN": true, "CI_JOB_TOKEN": true,
	}
	dropIfEmpty := map[string]bool{
		"MISE_GITHUB_TOKEN": true, "MISE_FORGEJO_TOKEN": true, "MISE_GITLAB_TOKEN": true,
		"PIP_INDEX_URL": true, "PIP_EXTRA_INDEX_URL": true, "PIP_FIND_LINKS": true, "PIP_CONFIG_FILE": true,
		"PIP_ARGS": true, "PIPX_ARGS": true, "PIPX_HOME": true, "PIPX_BIN_DIR": true, "PIPX_DEFAULT_PYTHON": true,
		"PIPX_PIP_ARGS": true, "MISE_PIPX_ARGS": true, "MISE_PIPX_PIP_ARGS": true,
		"UV_INDEX_URL": true, "UV_EXTRA_INDEX_URL": true, "UV_DEFAULT_INDEX": true,
	}

	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}

		if drop[name] || (dropIfEmpty[name] && strings.TrimSpace(value) == "") {
			continue
		}

		out = append(out, entry)
	}

	out = prependEnvPath(out,
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".local", "share", "mise", "shims"),
		filepath.Join(home, ".cargo", "bin"),
	)

	if locked {
		// Deliberately disable mise's OWN verification layers in locked
		// mode: integrity is carried by the lockfile's per-tool checksums
		// (mise.lock pins exact archives) and by the mise binary itself
		// being sha256-pinned before it ever runs (validateInstallMiseInput).
		// LOCKED_VERIFY_PROVENANCE needs network calls to slsa-verifier
		// infrastructure the locked boundary must not depend on, and
		// PARANOID requires a GitHub token the signer deliberately lacks —
		// so both would trade a checksum guarantee we already have for a
		// network/credential dependency we must not add.
		overrides := map[string]string{"MISE_LOCKED_VERIFY_PROVENANCE": "0"}
		if !envHasNonEmpty(out, "MISE_GITHUB_TOKEN") {
			overrides["MISE_PARANOID"] = "0"
		}

		out = envWithOverrides(out, overrides)
	}

	return out, nil
}

func prependEnvPath(env []string, dirs ...string) []string {
	prefix := strings.Join(nonEmptyStrings(dirs), string(os.PathListSeparator))
	if prefix == "" {
		return env
	}

	out := env[:0]
	replaced := false

	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if ok && name == "PATH" {
			if value != "" {
				value = prefix + string(os.PathListSeparator) + value
			} else {
				value = prefix
			}

			out = append(out, "PATH="+value)
			replaced = true

			continue
		}

		out = append(out, entry)
	}

	if !replaced {
		out = append(out, "PATH="+prefix)
	}

	return out
}

func envHasNonEmpty(env []string, name string) bool {
	for _, entry := range env {
		got, value, ok := strings.Cut(entry, "=")
		if ok && got == name && strings.TrimSpace(value) != "" {
			return true
		}
	}

	return false
}

func nonEmptyStrings(values []string) []string {
	out := values[:0]
	for _, value := range values {
		if value != "" {
			out = append(out, value)
		}
	}

	return out
}
