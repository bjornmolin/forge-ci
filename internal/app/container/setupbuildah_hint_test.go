// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/fakeoutputsink"
)

// refusingBuildahSetupTool is Buildah whose `buildah info` fails the same way
// for every driver, with stderr.
type refusingBuildahSetupTool struct {
	fakeBuildahSetupTool

	stderr string
}

func (f *refusingBuildahSetupTool) InfoDriver(context.Context, []string) (string, error) {
	return "", errors.New("buildah info: exit status 1: " + errs.ErrValidation.Error() + "\n" + f.stderr)
}

func setupBuildahIn(t *testing.T, tool appcontainer.BuildahSetupTool, out io.Writer) error {
	t.Helper()

	scratch := t.TempDir()

	_, err := appcontainer.SetupBuildah(context.Background(), tool, nil, fakeoutputsink.New(t), &fakeSummarySink{}, out, appcontainer.SetupBuildahInput{
		StorageConf: filepath.Join(scratch, "storage.conf"),
		StorageRoot: filepath.Join(scratch, "root"),
		TmpDir:      filepath.Join(scratch, "tmp"),
		RunnerTemp:  scratch,
	})

	return err
}

// A job in which rootless Buildah cannot start is refused before any
// package or storage is touched, with one message: the cause, that the pool
// cannot run a nested engine, and the build pool to move the builds to.
func TestSetupBuildah_SendsImageBuildsToTheBuildPool(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		host domaincontainer.RootlessHost
		why  string
	}{
		"no passwd entry": {
			host: domaincontainer.RootlessHost{EUID: 1000680000, SubordinateIDs: true, UserNamespaces: true},
			why:  "UID 1000680000, which has no passwd entry",
		},
		"user namespaces denied": {
			host: domaincontainer.RootlessHost{EUID: 1000, Account: "build", SubordinateIDs: true},
			why:  "denies user namespaces (unshare(CLONE_NEWUSER) is refused)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tool := &fakeBuildahSetupTool{commands: map[string]bool{"buildah": true, "fuse-overlayfs": true}, host: tc.host}

			var log strings.Builder

			err := setupBuildahIn(t, tool, &log)
			if !errors.Is(err, errs.ErrPrerequisite) {
				t.Fatalf("err = %v, want ErrPrerequisite", err)
			}

			for _, want := range []string{tc.why, "this pool's profile cannot run a nested container engine", "build-runs-on-linux-<arch>", "build-runner-tags-linux-<arch>", "CI_RUNNER_LABEL_CONTAINER", "request-runner", "CI_IMAGE_BUILDER=kaniko", "runs its job image as root"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err=%q lacks %q", err.Error(), want)
				}
			}

			if log.Len() != 0 || len(tool.probeCalls) != 0 {
				t.Errorf("storage was tried before the refusal: log %q, probes %v", log.String(), tool.probeCalls)
			}
		})
	}
}

// Where Buildah can start, a storage failure keeps Buildah's own words and
// gets no build-pool advice: the pool is not the cause.
func TestSetupBuildah_OtherStorageFailuresGetNoBuildPoolAdvice(t *testing.T) {
	t.Parallel()

	for name, host := range map[string]domaincontainer.RootlessHost{
		"root":             {},
		"rootless capable": {EUID: 1000, Account: "build", SubordinateIDs: true, UserNamespaces: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tool := &refusingBuildahSetupTool{
				commands: map[string]bool{"buildah": true},
				host:     host,
				stderr:   "Error: mkdir /run/containers: read-only file system",
			}

			err := setupBuildahIn(t, tool, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "read-only file system") || strings.Contains(err.Error(), "nested container engine") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

// A probe of the host that cannot run gives no answer: setup stops with its
// error, before Buildah or its storage is touched.
func TestSetupBuildah_StopsWhenTheHostCannotBeProbed(t *testing.T) {
	t.Parallel()

	probeErr := errors.New("getsubids could not start")
	tool := &fakeBuildahSetupTool{commands: map[string]bool{"buildah": true, "fuse-overlayfs": true}, hostErr: probeErr}

	if err := setupBuildahIn(t, tool, io.Discard); !errors.Is(err, probeErr) {
		t.Fatalf("err = %v, want the probe's", err)
	}

	if len(tool.calls) != 0 {
		t.Errorf("setup went on to %q", tool.calls)
	}
}

// Without subordinate ID ranges Buildah still starts, mapping the job's UID
// alone: setup warns, naming the user and what may fail, and goes on.
func TestSetupBuildah_WarnsWithoutSubordinateIDs(t *testing.T) {
	t.Parallel()

	tool := &fakeBuildahSetupTool{
		commands: map[string]bool{"buildah": true, "fuse-overlayfs": true},
		host:     domaincontainer.RootlessHost{EUID: 1000, Account: "build", UserNamespaces: true},
	}

	var log strings.Builder

	if err := setupBuildahIn(t, tool, &log); err != nil {
		t.Fatalf("setup refused a Buildah that can start: %v", err)
	}

	for _, want := range []string{"warning: ", "build (UID 1000) has no subordinate ID ranges", "getsubids", "maps that UID alone", "build pool"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the warning lacks %q:\n%s", want, log.String())
		}
	}
}

// When the precheck passes and Buildah is still denied a user namespace, as
// under an AppArmor profile that restricts them, the failure names the
// runner and the build pool beside Buildah's own words.
func TestSetupBuildah_ExplainsAUserNamespaceBuildahIsDenied(t *testing.T) {
	t.Parallel()

	tool := &refusingBuildahSetupTool{
		commands: map[string]bool{"buildah": true},
		host:     domaincontainer.RootlessHost{EUID: 1000, Account: "build", SubordinateIDs: true, UserNamespaces: true},
		stderr:   "Error: cannot re-exec process: unshare(CLONE_NEWUSER): Operation not permitted",
	}

	err := setupBuildahIn(t, tool, io.Discard)
	for _, want := range []string{"unshare(CLONE_NEWUSER): Operation not permitted", "denies Buildah a user namespace", "CI_RUNNER_LABEL_CONTAINER"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err=%v lacks %q", err, want)
		}
	}
}
