// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package git_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	adaptergit "github.com/diggsweden/forge-ci/internal/adapters/git"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/jobuser"
	"github.com/diggsweden/forge-ci/internal/runcontext"
	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
)

func TestReleaseRequestGitHelpers_UseHookDisabledRemoteCommands(t *testing.T) {
	t.Parallel()

	mock := mockbinary.New(t)
	// Every remote read runs with prompting off, so a missing credential fails
	// fast instead of reaching for a terminal the runner does not have.
	mock.Add("git", `
set -euo pipefail
[ "${GIT_TERMINAL_PROMPT:-}" = 0 ] || { echo "interactive prompt left enabled" >&2; exit 1; }
case "$*" in
  '-c core.hooksPath=/dev/null fetch --no-tags origin refs/tags/release-request/v1.2.3:refs/tags/release-request/v1.2.3') ;;
  '-c core.hooksPath=/dev/null ls-remote --tags origin refs/tags/release-request/v1.2.3')
    printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\trefs/tags/release-request/v1.2.3\n'
    ;;
  '-c core.hooksPath=/dev/null ls-remote --tags origin refs/tags/v1.2.3') ;;
  *) echo "unexpected git args: $*" >&2; exit 1 ;;
esac
`)

	repo := &adaptergit.Repo{GitBin: mock.Path("git")}
	ctx := context.Background()

	if err := repo.FetchTagFromRemote(ctx, "origin", "release-request/v1.2.3", runcontext.Credential{}); err != nil {
		t.Fatal(err)
	}

	obj, err := repo.RemoteTagObject(ctx, "origin", "release-request/v1.2.3", runcontext.Credential{})
	if err != nil {
		t.Fatal(err)
	}

	if obj != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Errorf("remote object = %q", obj)
	}

	exists, err := repo.RemoteTagExists(ctx, "origin", "v1.2.3", runcontext.Credential{})
	if err != nil {
		t.Fatal(err)
	}

	if exists {
		t.Error("final tag should not exist when ls-remote returns no rows")
	}

	invocations := mock.Invocations("git")
	if len(invocations) != 3 {
		t.Fatalf("git invocations = %d, want 3", len(invocations))
	}

	for _, inv := range invocations {
		if !slices.Contains(inv.Args, "core.hooksPath=/dev/null") {
			t.Errorf("git args missing hook disable: %s", strings.Join(inv.Args, " "))
		}
	}
}

// Neither a failed query nor contradictory output is evidence of absence.
func TestRemoteTagExistence_PreservesQueryFailures(t *testing.T) {
	const first = "2222222222222222222222222222222222222222"

	for _, test := range []struct {
		name     string
		output   string
		exitCode int
		want     error
	}{
		{name: "malformed object", output: "not-a-sha\trefs/tags/v1.2.3\n", want: errs.ErrMalformedInput},
		{
			name: "conflicting objects",
			output: first + "\trefs/tags/v1.2.3\n" +
				"3333333333333333333333333333333333333333\trefs/tags/v1.2.3\n",
			want: errs.ErrMalformedInput,
		},
		{name: "transport failure", exitCode: 1, want: errs.ErrToolFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeGitBinary(t, test.output, "query failed", test.exitCode)
			repo := &adaptergit.Repo{GitBin: fake.path}

			exists, err := repo.RemoteTagExists(t.Context(), "origin", "v1.2.3", runcontext.Credential{})
			if exists || !errors.Is(err, test.want) {
				t.Errorf("RemoteTagExists = %v, %v; want false, %v", exists, err, test.want)
			}

			object, exists, err := repo.RemoteTagObjectIfExists(t.Context(), "origin", "v1.2.3", runcontext.Credential{})
			if object != "" || exists || !errors.Is(err, test.want) {
				t.Errorf("RemoteTagObjectIfExists = %q, %v, %v; want empty, false, %v", object, exists, err, test.want)
			}
		})
	}
}

func TestVerifyTagSSHAgainstAllowedSigners_UsesSSHFormat(t *testing.T) {
	t.Parallel()

	mock := mockbinary.New(t)
	mock.Add("git", `
set -euo pipefail
if [ "$*" != '-c core.hooksPath=/dev/null -c gpg.format=ssh -c gpg.ssh.allowedSignersFile=allowed_signers tag -v release-request/v1.2.3' ]; then
  echo "unexpected git args: $*" >&2
  exit 1
fi
printf 'Good "git" signature for release-request/v1.2.3\n'
`)

	repo := &adaptergit.Repo{GitBin: mock.Path("git")}

	ok, out, err := repo.VerifyTagSSHAgainstAllowedSigners(context.Background(), "release-request/v1.2.3", "allowed_signers")
	if err != nil {
		t.Fatal(err)
	}

	if !ok || !strings.Contains(out, "Good") {
		t.Fatalf("VerifyTagSSHAgainstAllowedSigners = (%v, %q), want ok output", ok, out)
	}
}

// An account without a passwd entry verifies through the ssh-keygen wrapper,
// whose entry has a scratch home: verifying needs no HOME of the job's.
func TestVerifyTagSSHAgainstAllowedSigners_WrapsAnAccountWithoutAnEntry(t *testing.T) {
	// No t.Parallel(): HOME and RUNNER_TEMP are set with t.Setenv.
	t.Setenv("HOME", "/")
	t.Setenv("RUNNER_TEMP", t.TempDir())

	// git prints the passwd entry beside the signing program it was given.
	mock := mockbinary.New(t)
	mock.Add("git", `
set -euo pipefail
for arg in "$@"; do
  case "$arg" in gpg.ssh.program=*) cat "$(dirname "${arg#gpg.ssh.program=}")/passwd" ;; esac
done
`)

	repo := &adaptergit.Repo{GitBin: mock.Path("git"), SSHAccount: &jobuser.Account{UID: 1000680000, NSSWrapper: "/usr/lib/libnss_wrapper.so"}}

	ok, out, err := repo.VerifyTagSSHAgainstAllowedSigners(t.Context(), "v1.2.3", "allowed_signers")
	if err != nil || !ok {
		t.Fatalf("VerifyTagSSHAgainstAllowedSigners = %v, %q, %v", ok, out, err)
	}

	scratch := filepath.Join(os.Getenv("RUNNER_TEMP"), "forge-ci-ssh.")
	if !strings.HasPrefix(out, "forge-ci:x:1000680000:0:Forge CI job:"+scratch) {
		t.Errorf("ssh-keygen ran with the entry %q, want one with a scratch home under %s", out, scratch)
	}

	if entries, _ := os.ReadDir(os.Getenv("RUNNER_TEMP")); len(entries) != 0 {
		t.Errorf("verify left %v behind", entries)
	}
}

// TestVerifyTagSSHAgainstAllowedSigners_ClassifiesEachFailure covers the three
// outcomes an operator can hit and the sentinel each one carries.
//
// Only the success path was tested. The other three are the ones that decide
// what a failed release tells the operator to do: a missing allowed_signers
// file is missing input (exit 66, "commit this file"), a signature from a key
// that is not listed is a refusal (exit 77, "this signer is not authorised"),
// and anything else stays a plain validation failure. Collapsing any of them
// into another turns an actionable message into a generic one, and collapsing
// the refusal specifically would report an unauthorised signer with the same
// exit code as a broken repository.
func TestVerifyTagSSHAgainstAllowedSigners_ClassifiesEachFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stderr  string
		want    error
		wantMsg string
	}{
		{
			name:    "the allowed_signers file cannot be opened",
			stderr:  "error: Unable to open allowed keys file: allowed_signers\n",
			want:    errs.ErrMissingInput,
			wantMsg: "read SSH allowed_signers file",
		},
		{
			name:    "the file is absent",
			stderr:  "error: gpg.ssh.allowedSignersFile: No such file or directory\n",
			want:    errs.ErrMissingInput,
			wantMsg: "read SSH allowed_signers file",
		},
		{
			// The v0.90.0 release request hit this in a runtime image
			// without openssh-client; it read as a missing allowlist.
			name:    "ssh-keygen is not installed",
			stderr:  "error: cannot run ssh-keygen: No such file or directory\n",
			want:    errs.ErrPrerequisite,
			wantMsg: "install openssh-client",
		},
		{
			name:    "the signature is valid but the signer is not listed",
			stderr:  "Good \"git\" signature with ED25519 key SHA256:abc\nNo principal matched.\n",
			want:    errs.ErrPermissionDenied,
			wantMsg: "not in allowed_signers",
		},
		{
			name:   "an unrecognised failure stays a validation error",
			stderr: "error: could not read the tag object\n",
			want:   errs.ErrValidation,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeGitBinary(t, "", tc.stderr, 1)
			repo := &adaptergit.Repo{GitBin: fake.path}

			ok, out, err := repo.VerifyTagSSHAgainstAllowedSigners(
				context.Background(), "v1.2.3", "allowed_signers")
			if ok {
				t.Error("a failing git must not report the tag as verified")
			}

			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if tc.wantMsg != "" && !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("err = %v, want it to say %q", err, tc.wantMsg)
			}

			// The returned output is what a caller prints for context, so
			// git's own diagnostic has to survive into it.
			if !strings.Contains(out, strings.TrimSpace(strings.Split(tc.stderr, "\n")[0])) {
				t.Errorf("returned output dropped git's diagnostic: %q", out)
			}
		})
	}
}

// TestGitRun_PinsTheMessageLocale is the control for the test above.
//
// Every classification there matches an English string that git and ssh-keygen
// translate. Under a Swedish or German LANG the same failures come back with
// different words, every match misses, and the missing-file and unauthorised-
// signer cases both fall through to the generic branch. The tests would still
// pass, because they set the message themselves.
//
// So this asserts the property that makes them meaningful: the subprocess is
// run with the message locale pinned, whatever the host's locale is. The
// ambient locale is set to something non-English first, so "pinned" is
// distinguishable from "the machine running the tests is already in English".
func TestGitRun_PinsTheMessageLocale(t *testing.T) {
	t.Setenv("LANG", "sv_SE.UTF-8")
	t.Setenv("LC_MESSAGES", "sv_SE.UTF-8")
	t.Setenv("LC_ALL", "")

	fake := newFakeGitBinary(t, "ok", "", 0)
	repo := &adaptergit.Repo{GitBin: fake.path}

	if _, err := repo.Run(context.Background(), "rev-parse", "HEAD"); err != nil {
		t.Fatal(err)
	}

	if got := fake.env(t); !strings.Contains(got, "LC_ALL=C\n") {
		t.Errorf("git ran with:\n%s\nwant LC_ALL=C, or the message classification is a property of the host", got)
	}
}

// TestGitRun_PassesTheAmbientEnvironmentThrough is the other half of that fix.
//
// Pinning the locale means setting cmd.Env, and cmd.Env REPLACES the
// environment rather than adding to it. These same invocations reach ssh-agent,
// gpg-agent and credential helpers through variables like SSH_AUTH_SOCK and
// GNUPGHOME, so an env that carries only the locale would leave every signing
// and authenticated operation unable to find its agent — and it would fail at
// runtime on a real runner, not here.
func TestGitRun_PassesTheAmbientEnvironmentThrough(t *testing.T) {
	t.Setenv("RCI_TEST_PROBE", "owned-test-value")

	fake := newFakeGitBinary(t, "", "", 0)
	repo := &adaptergit.Repo{GitBin: fake.path}

	if _, err := repo.Run(context.Background(), "rev-parse", "HEAD"); err != nil {
		t.Fatal(err)
	}

	// What git saw, not what this process has: the point is that setting
	// cmd.Env did not discard the inherited environment.
	if got := fake.env(t); !strings.Contains(got, "RCI_TEST_PROBE=owned-test-value\n") {
		t.Errorf("git ran with:\n%s\nwant the inherited RCI_TEST_PROBE; cmd.Env replaced the environment instead of extending it", got)
	}
}

// TestGitRun_RedactsKeyMaterialFromADiagnostic proves the failure path does not
// forward key material into the error.
//
// Run appends git's combined output to the wrapped error so an operator can see
// what went wrong. git and the tools it drives read key files, and a failure
// that echoes one would put it in the error, which is printed and logged. The
// redaction is applied on that path already; nothing asserted it, so removing
// it would have been invisible.
func TestGitRun_RedactsKeyMaterialFromADiagnostic(t *testing.T) {
	// Base64-looking, but it is the literal string "secret-key-material":
	// deliberately recognisable so a leak is obvious in a failure message.
	const secret = "c2VjcmV0LWtleS1tYXRlcmlhbA" // gitleaks:allow -- encoded redaction fixture, not a credential.

	fake := newFakeGitBinary(t, "",
		"error: bad key\n-----BEGIN OPENSSH PRIVATE KEY-----\n"+secret+"\n-----END OPENSSH PRIVATE KEY-----\n", 1)
	repo := &adaptergit.Repo{GitBin: fake.path}

	_, err := repo.Run(context.Background(), "tag", "-v", "v1.2.3")
	if err == nil {
		t.Fatal("a non-zero git exit must be an error")
	}

	if strings.Contains(err.Error(), secret) {
		t.Errorf("the error carries key material:\n%s", err)
	}

	if !strings.Contains(err.Error(), "redacted") {
		t.Errorf("err = %v, want it to say the output was redacted", err)
	}
}

// TestGitRun_CancellationIsReported keeps a cancelled context distinguishable
// from a tool that simply failed. A release job cancelled mid-verification must
// not read as "this tag is not signed".
func TestGitRun_CancellationIsReported(t *testing.T) {
	fake := newFakeGitBinary(t, "", "", 0)
	repo := &adaptergit.Repo{GitBin: fake.path}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := repo.Run(ctx, "rev-parse", "HEAD"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want it to carry context.Canceled", err)
	}
}

// A remote command that ends on ssh's own statement that the host was not
// reached is an unavailable dependency; a remote that refused is not. Not
// parallel: see newFakeGitBinary.
func TestFetch_ARemoteThatWasNotReachedIsAnUnavailableDependency(t *testing.T) {
	for said, want := range map[string]error{
		"ssh: connect to host forge.example port 22: Connection timed out\nfatal: Could not read from remote repository.\n": errs.ErrDependencyUnavailable,
		"git@forge.example: Permission denied (publickey).\nfatal: Could not read from remote repository.\n":                errs.ErrToolFailed,
	} {
		fake := newFakeGitBinary(t, "", said, 128)
		repo := &adaptergit.Repo{GitBin: fake.path}

		err := repo.Fetch(context.Background(), "ssh://git@forge.example/org/repo.git", nil, runcontext.Credential{}, 1)
		if err == nil || !errors.Is(err, want) || errs.ExitCodeFromError(err) != errs.ExitCodeFromError(want) {
			t.Errorf("%q: err = %v, want %v", said, err, want)
		}
	}
}
