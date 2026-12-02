// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/container"
)

// Root needs no account or user namespace; a rootless job needs both, and
// the first one missing is the one named. Missing ranges block nothing:
// Buildah maps the job's UID alone.
func TestRootlessHost_NestedEngineBlocker(t *testing.T) {
	t.Parallel()

	capable := container.RootlessHost{EUID: 1000, Account: "build", SubordinateIDs: true, UserNamespaces: true}
	for name, tc := range map[string]struct {
		host    container.RootlessHost
		blocked bool
	}{
		"root":          {container.RootlessHost{}, false},
		"capable":       {capable, false},
		"no account":    {container.RootlessHost{EUID: 1000, SubordinateIDs: true, UserNamespaces: true}, true},
		"no ranges":     {container.RootlessHost{EUID: 1000, Account: "build", UserNamespaces: true}, false},
		"no namespaces": {container.RootlessHost{EUID: 1000, Account: "build", SubordinateIDs: true}, true},
	} {
		if got := tc.host.NestedEngineBlocker(); (got != "") != tc.blocked {
			t.Errorf("%s: blocker %q, want blocked=%v", name, got, tc.blocked)
		}
	}
}

// Only a rootless job with an account and no ranges is warned.
func TestRootlessHost_NestedEngineWarning(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		host   container.RootlessHost
		warned bool
	}{
		"root":       {container.RootlessHost{}, false},
		"capable":    {container.RootlessHost{EUID: 1000, Account: "build", SubordinateIDs: true, UserNamespaces: true}, false},
		"no account": {container.RootlessHost{EUID: 1000, UserNamespaces: true}, false},
		"no ranges":  {container.RootlessHost{EUID: 1000, Account: "build", UserNamespaces: true}, true},
	} {
		if got := tc.host.NestedEngineWarning(); (got != "") != tc.warned {
			t.Errorf("%s: warning %q, want warned=%v", name, got, tc.warned)
		}
	}
}
