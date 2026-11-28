// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

import (
	"os"
	"path"
	"testing"

	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

// baseRoute is how a release scenario that builds bases treats the bases an
// earlier run published. Such a scenario registers with
// livetest.BuildsBases; every other one refuses FORGE_CI_LIVE_COLD_BASE at
// registration. It reads the setting through newBaseRoute before its first
// durable effect, refusing what it cannot honour there, and calls apply
// once its admission checks are behind it (at once where a route does
// nothing durable), which prints its one "base route:" line. A case of it
// that builds none calls refuseColdBase.
type baseRoute struct {
	cold bool
	// base is the lab registry's base repository, whose owner package a cold
	// route deletes; empty on an external registry.
	base string
	// fresh is why the scenario's base registry starts empty on every run,
	// so every run builds its bases; empty when the release's discovery may
	// reuse what an earlier run published.
	fresh string
}

// newBaseRoute reads the setting for a scenario whose bases go to base,
// with fresh as baseRoute's.
func newBaseRoute(t *testing.T, base, fresh string) baseRoute {
	t.Helper()

	cold, err := livetest.ColdBase(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}

	if cold && base == "" && fresh == "" {
		t.Fatalf("%s=true needs the lab registry's base repository, not an external registry", livetest.ColdBaseEnv)
	}

	return baseRoute{cold: cold, base: base, fresh: fresh}
}

// apply makes the route and logs it. A cold route on a registry that keeps
// bases deletes the base repository's owner package, so the release finds
// none; the default lets the release's own discovery reuse a base whose
// input ID matches and that verifies against the lab key.
func (route baseRoute) apply(t *testing.T, target livetest.Target) {
	t.Helper()

	switch {
	case route.fresh != "":
		t.Logf("base route: cold, %s", route.fresh)
	case route.base == "":
		t.Log("base route: reuse allowed on the external registry")
	case route.cold:
		removed := livetest.DeleteOwnerPackage(t, target, "container", path.Base(route.base))
		t.Logf("base route: cold (%s=true), deleted %d versions of %s", livetest.ColdBaseEnv, removed, route.base)
	default:
		t.Logf("base route: reuse allowed, bases in %s that verify against the lab key are reused (%s=true builds them)", route.base, livetest.ColdBaseEnv)
	}
}

// gitlabBaseRoute is the route of a GitLab scenario whose bases, if it has
// any, go to its publication project: a scratch project made again for
// every run, so always cold, unless a demo keeps it.
func gitlabBaseRoute(t *testing.T, target livetest.Target, bases bool) {
	t.Helper()

	switch {
	case !bases:
		refuseColdBase(t, "this GitLab consumer builds none")
	case livetest.DemoName() != "":
		refuseColdBase(t, "a GitLab demo keeps its publication project; delete the demo to build its bases again")
		t.Log("base route: reuse allowed, the demo keeps its publication project")
	default:
		newBaseRoute(t, "", "the publication project and its registry are made again for every run").apply(t, target)
	}
}

// refuseColdBase stops a case that builds no bases when the run asks for a
// cold base route, which it could not honour.
func refuseColdBase(t *testing.T, why string) {
	t.Helper()

	if cold, err := livetest.ColdBase(os.Getenv); err != nil || cold {
		t.Fatalf("%s is for scenarios that build base images; %s", livetest.ColdBaseEnv, why)
	}
}
