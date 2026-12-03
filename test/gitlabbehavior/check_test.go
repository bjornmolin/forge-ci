// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package gitlabbehavior

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/diggsweden/forge-ci/internal/testutil/testenv"
)

// Release components run under GNU coreutils on Linux. Expose those tools
// explicitly without importing the developer's full PATH into isolated scripts.
func componentTools(t *testing.T) string {
	t.Helper()

	return testenv.GNUPath(t, "cp", "chmod", "realpath", "wc", "sha256sum") + ":/usr/bin:/bin"
}

func componentBash(t *testing.T) string {
	t.Helper()

	return testenv.GNUExecutable(t, "bash")
}

// commandHangBound only catches a hung component subprocess, with a clear
// deadline error before the test binary's -timeout; a loaded host never
// comes near it.
const commandHangBound = 2 * time.Minute

// commandContext bounds a test's subprocesses: they end with the test, or
// after commandHangBound.
func commandContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), commandHangBound)
	t.Cleanup(cancel)

	return ctx
}

// Execute the actual component's guard. A fake Git records any attempted
// checkout; all files stay in the test directory and no network tool is called.
func TestCheck_RefusesSigningMaterialAndMutablePinsBeforeCheckout(t *testing.T) {
	t.Parallel()
	bootstrap := checkBootstrapScript(t)

	const canary = "fixture-value-must-not-appear-in-output"

	for _, tc := range []struct {
		name, variable, reference, want string
	}{

		{"SSH key", "RELEASE_SSH_SIGNING_KEY", strings.Repeat("a", 40), "RELEASE_SSH_SIGNING_KEY must not be available"},
		{"Cosign key", "RELEASE_COSIGN_PRIVATE_KEY", strings.Repeat("a", 40), "RELEASE_COSIGN_PRIVATE_KEY must not be available"},
		{"GPG key", "RELEASE_GPG_PRIVATE_KEY", strings.Repeat("a", 40), "RELEASE_GPG_PRIVATE_KEY must not be available"},
		{"release token", "RELEASE_TOKEN", strings.Repeat("a", 40), "RELEASE_TOKEN must not be available"},
		{"GitLab API token", "GITLAB_TOKEN", strings.Repeat("a", 40), "GITLAB_TOKEN must not be available"},
		{"mutable pin", "", "main", "pin the check component by its full commit SHA"},
		{"malformed pipeline commit", "", strings.Repeat("a", 40), "CI_COMMIT_SHA must be a full SHA-1 or SHA-256 commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			marker := filepath.Join(dir, "checkout-attempted")

			mockbinary.WriteExecutable(t, filepath.Join(dir, "git"), []byte("#!/bin/sh\ntouch \"$MARKER\"\nexit 93\n"))

			script := strings.NewReplacer(
				"$[[ inputs.job-user ]]", "",
				"$[[ inputs.server-url ]]", "https://gitlab.invalid",
				"$[[ component.sha ]]", strings.Repeat("a", 40),
				"$[[ component.reference ]]", tc.reference,
				"/tmp/forge-ci-helpers.XXXXXXXX", filepath.Join(dir, "helpers.XXXXXXXX"),
			).Replace(bootstrap)
			ctx := commandContext(t)

			command := exec.CommandContext(ctx, componentBash(t), "--noprofile", "--norc", "-c", script)
			command.Dir = dir
			command.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "MARKER=" + marker,
				"CI_SERVER_URL=https://gitlab.invalid", "RC_FORGE_CI_REPOSITORY=owner/engine", "CI_COMMIT_SHA=not-a-commit"}

			if tc.variable != "" {
				command.Env = append(command.Env, tc.variable+"="+canary)
			}

			output, runErr := command.CombinedOutput()
			if runErr == nil || !strings.Contains(string(output), tc.want) || strings.Contains(string(output), canary) {
				t.Fatalf("guard result=%v; expected a non-disclosing refusal naming %q", runErr, tc.want)
			}

			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a refused check attempted checkout")
			}
		})
	}
}

func checkBootstrapScript(t *testing.T) string {
	t.Helper()
	decoder := yaml.NewDecoder(bytes.NewReader(reporoot.ReadFile(t, "templates/check.yml")))

	var header any
	if err := decoder.Decode(&header); err != nil {
		t.Fatal(err)
	}

	var jobs map[string]struct {
		Before []string `yaml:"before_script"`
	}
	if err := decoder.Decode(&jobs); err != nil {
		t.Fatal(err)
	}

	job := jobs["$[[ inputs.job-name ]]"]
	if len(job.Before) != 1 {
		t.Fatal("check component must have its bootstrap guard")
	}

	return job.Before[0]
}

func TestCheck_PreservesPublicRootsAndExportsPrivateRegistryTrust(t *testing.T) {
	t.Parallel()

	bootstrap := checkBootstrapScript(t)

	_, trust, found := strings.Cut(bootstrap, "git_options=")
	if !found {
		t.Fatal("missing trust setup")
	}

	trust, _, found = strings.Cut(trust, "# The consumer may default Git")
	if !found {
		t.Fatal("missing end of trust setup")
	}

	for _, privateCA := range []bool{false, true} {
		t.Run(map[bool]string{false: "public roots unchanged", true: "private registry plus public roots"}[privateCA], func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			public, private := filepath.Join(dir, "public.pem"), filepath.Join(dir, "private.pem")
			if err := os.WriteFile(public, []byte("public-root\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(private, []byte("lab-root\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			script := strings.NewReplacer("/etc/ssl/certs/ca-certificates.crt", public,
				"/etc/pki/tls/certs/ca-bundle.crt", filepath.Join(dir, "absent.pem")).Replace("git_options=" + trust)
			command := exec.CommandContext(t.Context(), componentBash(t), "--noprofile", "--norc", "-c",
				"set -eu\n"+script+"\nprintf '%s\\n' \"${SSL_CERT_FILE:-}\" \"${CURL_CA_BUNDLE:-}\" \"${GIT_SSL_CAINFO:-}\"")

			command.Env = []string{"PATH=/usr/bin:/bin", "RC_HELPERS_DIR=" + dir}
			if privateCA {
				command.Env = append(command.Env, "CI_SERVER_TLS_CA_FILE="+private)
			}

			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("trust setup: %v\n%s", err, output)
			}

			if !privateCA {
				if strings.TrimSpace(string(output)) != "" {
					t.Fatalf("public roots overridden: %s", output)
				}

				return
			}

			bundle := filepath.Join(dir, "ca-bundle.crt")
			if string(output) != strings.Repeat(bundle+"\n", 3) {
				t.Fatalf("trust not exported for consumer commands: %s", output)
			}

			body, err := os.ReadFile(bundle)
			if err != nil || string(body) != "public-root\nlab-root\n" {
				t.Fatalf("combined trust=%q: %v", body, err)
			}
		})
	}
}

// GitLab refuses an empty image user (its executor_opts schema sets
// minLength 1), so a component that lets the consumer leave the user unset
// names a job variable there instead. The runner expands it as the job
// starts, and both executors read an empty result as the image's own user:
// the Docker executor leaves the container's User empty, the Kubernetes
// executor sets no runAsUser. Only the Kubernetes executor reads
// image:kubernetes:user, so both are set.
func TestCheckJobUser_IsAVariableBothExecutorsRead(t *testing.T) {
	t.Parallel()

	decoder := yaml.NewDecoder(bytes.NewReader(reporoot.ReadFile(t, "templates/check.yml")))

	var header struct {
		Spec struct {
			Inputs map[string]struct {
				Default any    `yaml:"default"`
				Regex   string `yaml:"regex"`
			} `yaml:"inputs"`
		} `yaml:"spec"`
	}
	if err := decoder.Decode(&header); err != nil {
		t.Fatal(err)
	}

	input := header.Spec.Inputs["job-user"]
	if input.Default != "" || input.Regex != `^$|^(0|[1-9][0-9]*)(:(0|[1-9][0-9]*))?$` {
		t.Fatalf("job-user must default to empty and take a numeric UID or UID:GID, got %+v", input)
	}

	var jobs map[string]map[string]any
	if err := decoder.Decode(&jobs); err != nil {
		t.Fatal(err)
	}

	requireImageUserVariable(t, jobs["$[[ inputs.job-name ]]"], "RC_JOB_USER", "$[[ inputs.job-user ]]")
}

// requireImageUserVariable checks that a job's image user is the variable
// name on both executors, and that the job sets that variable to value.
func requireImageUserVariable(t *testing.T, job map[string]any, name, value string) {
	t.Helper()

	image, _ := job["image"].(map[string]any)
	for _, executor := range []string{"docker", "kubernetes"} {
		options, _ := image[executor].(map[string]any)
		if got, _ := options["user"].(string); got != "$"+name {
			t.Errorf("image:%s:user is %q, want $%s", executor, got, name)
		}
	}

	variables, _ := job["variables"].(map[string]any)
	if got, _ := variables[name].(string); got != value {
		t.Errorf("variable %s is %q, want %q", name, got, value)
	}
}

// The restricted-profile job is the check job with one engine call for its
// script: the same start, image, user, tags and rules, none of the
// consumer's commands, and the call's exit for the job's.
func TestRestrictedProfileJob_RunsTheOneCallAfterTheCheckJobsStart(t *testing.T) {
	t.Parallel()

	_, body, _ := strings.Cut(string(reporoot.ReadFile(t, "templates/check.yml")), "\n---\n")

	var jobs map[string]map[string]any
	if err := yaml.Unmarshal([]byte(body), &jobs); err != nil {
		t.Fatal(err)
	}

	check, job := jobs["$[[ inputs.job-name ]]"], jobs["Restricted job profile"]
	if len(jobs) != 2 || job == nil {
		t.Fatalf("check.yml defines %d jobs, want the check job and the restricted-profile job", len(jobs))
	}

	const call = "forge-ci validate restricted-profile --enforce-restricted-profile='$[[ inputs.enforce-restricted-profile ]]'"
	if script, _ := job["script"].([]any); len(script) != 1 || script[0] != call {
		t.Fatalf("the job's script is %v, want only %q", job["script"], call)
	}

	for key, value := range check {
		if key != "script" && !reflect.DeepEqual(job[key], value) {
			t.Errorf("the job's %s is %v, not the check job's %v", key, job[key], value)
		}
	}

	if len(job) != len(check) {
		t.Errorf("the job has keys the check job lacks: %v", job)
	}

	segment := startSegment(t, "templates/check.yml", "forge_ci_admin_path ", "  script:")

	for name, tc := range map[string]struct{ profile, want int }{"warning only": {0, 0}, "blocking": {1, 1}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			engine := filepath.Join(dir, "engine")
			mockbinary.WriteExecutable(t, engine, []byte(`#!/bin/sh
echo "engine $*"
case "$*" in *"validate restricted-profile"*) exit "$PROFILE_EXIT" ;; esac
`))

			script := `set -euo pipefail
source "$LIB"
HELPERS_ENGINE_VERIFIED="$ENGINE"
` + segment + "\n" + strings.ReplaceAll(call, "$[[ inputs.enforce-restricted-profile ]]", "true") + "\n"
			command := exec.CommandContext(commandContext(t), componentBash(t), "--noprofile", "--norc", "-c", script)
			command.Dir = dir
			command.Env = []string{
				"PATH=" + componentTools(t), "HOME=" + dir, "LIB=" + filepath.Join(reporoot.Path(t), ".engine/bin/lib-forge-ci.sh"),
				"ENGINE=" + engine, "RC_HELPERS_DIR=" + filepath.Join(dir, "helpers"), "PROFILE_EXIT=" + strconv.Itoa(tc.profile),
				"RC_ADMIN_LINT=false", "RC_ADMIN_VULNERABILITIES=false", "RC_ADMIN_APPLICATION_TESTS=false", "RC_ADMIN_REPRODUCIBLE_BUILDS=false",
				"CI_PROJECT_DIR=" + dir, "RC_SERVER_URL=https://gitlab.invalid", "CI_PROJECT_PATH=team/app",
				"CI_COMMIT_SHA=" + strings.Repeat("a", 40), "CI_DEFAULT_BRANCH=main", "consumer_object_format=sha1",
			}

			output, err := command.CombinedOutput()

			got := 0
			if exitErr := (*exec.ExitError)(nil); errors.As(err, &exitErr) {
				got = exitErr.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}

			ran := "engine --enforce-lint=false --enforce-vulnerabilities=false --enforce-application-tests=false --enforce-reproducible-builds=false validate restricted-profile --enforce-restricted-profile=true\n"
			if got != tc.want || !strings.HasSuffix(string(output), ran) {
				t.Fatalf("the job exited %d, want %d, after the one call %q:\n%s", got, tc.want, ran, output)
			}
		})
	}
}
