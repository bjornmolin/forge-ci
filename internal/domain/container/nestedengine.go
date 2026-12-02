// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"fmt"

	"github.com/diggsweden/forge-ci/internal/docslink"
)

// RootlessHost is what the job's process offers rootless Buildah, which a
// job that is not root runs as: an account in passwd with subordinate ID
// ranges to map an image's files to, and a kernel that lets it create a user
// namespace.
type RootlessHost struct {
	EUID int
	// Account is the job's passwd name; empty when its UID has no entry.
	Account        string
	SubordinateIDs bool
	UserNamespaces bool
}

// NestedEngineBlocker says why a nested container engine cannot start for
// the job, or "" when it can. Root needs neither the account nor the user
// namespace.
func (h RootlessHost) NestedEngineBlocker() string {
	switch {
	case h.EUID == 0:
		return ""
	case h.Account == "":
		return fmt.Sprintf("the job runs as UID %d, which has no passwd entry, so Buildah has no user to map into a user namespace; "+
			"this pool runs jobs as an arbitrary non-root UID, as OpenShift's restricted SCCs do", h.EUID)
	case !h.UserNamespaces:
		return "this runner denies user namespaces (unshare(CLONE_NEWUSER) is refused), which rootless Buildah needs; a pool whose job containers share the host's kernel between tenants denies them"
	default:
		return ""
	}
}

// NestedEngineWarning says what may still fail a nested container engine
// that can start, or "": without subordinate ID ranges, Buildah maps the
// job's own UID alone, and an image whose files belong to other users fails
// to unpack.
func (h RootlessHost) NestedEngineWarning() string {
	if h.EUID == 0 || h.Account == "" || h.SubordinateIDs {
		return ""
	}

	return fmt.Sprintf("the job's user %s (UID %d) has no subordinate ID ranges (in /etc/subuid and /etc/subgid, or from getsubids), "+
		"so Buildah maps that UID alone into its user namespace, and an image with files of other users fails to unpack. "+
		"Give the user ranges in the job image, or run image builds on the build pool if a build fails", h.Account, h.EUID)
}

// BuildPoolAdvice is what to do when the job's pool cannot build images:
// move the image builds to a pool that can.
func BuildPoolAdvice() string {
	return "Run image builds on the build pool, a runner pool whose profile permits a nested container engine (for example an OpenShift pool with an SCC for nested containers): " +
		"build-runs-on-linux-<arch> on GitHub, build-runner-tags-linux-<arch> on GitLab, and the CI_RUNNER_LABEL_CONTAINER variable on Forgejo, where `forge-ci platform request-runner` can also lend one. " +
		"CI_IMAGE_BUILDER=kaniko is a way out only on a pool that runs its job image as root, at least root in a user namespace (" + docslink.URL("runners.md") + ")"
}
