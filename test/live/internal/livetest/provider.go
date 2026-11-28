// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"github.com/diggsweden/forge-ci/internal/adapters/forgejo"
	"github.com/diggsweden/forge-ci/internal/adapters/gitlab"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// Provider builds the product's real adapter for a Target — the same type the
// CLI wires in production, so a scenario exercises the true adapter rather than
// a stand-in.
//
// Both adapters expose Env and APIBaseOverride as injection seams, so the
// target is supplied *through* them rather than by mutating the process
// environment. That matters more than convenience: scenarios for two forges run
// in the same process, and a suite that reached them via os.Setenv could not
// hold two targets at once without the providers reading each other's tokens.
// The repo is bound at construction because the adapters disagree about where
// it comes from: GitLab's UploadReleaseAsset reads $CI_PROJECT_PATH while its
// CreateRelease takes the repo as an argument, and Forgejo's context reads
// $FORGEJO_REPOSITORY. A scenario should not have to know that, so the kit
// answers every spelling from one place.
func Provider(tb TB, target Target, repo string) provider.Provider {
	tb.Helper()
	requireAccepted(tb, target)

	env := targetEnv(target, repo)

	client, err := targetHTTPClient(target, timeoutAPI)
	if err != nil {
		tb.Fatalf("livetest: configure target HTTP trust: %v", err)
	}

	switch target.Forge {
	case provider.ForgeForgejo:
		return &forgejo.Provider{Env: env, APIBaseOverride: target.BaseURL(), HTTPClient: client}
	case provider.ForgeGitLab:
		return &gitlab.Provider{Env: env, APIBaseOverride: target.BaseURL(), HTTPClient: client}
	case provider.ForgeGitHub, provider.ForgeLocal:
		tb.Fatalf("livetest: platform %q is not a live-forge target in this tier", target.Forge)
	default:
		tb.Fatalf("livetest: unknown platform %q", target.Forge)
	}

	return nil
}

// targetEnv is the adapter's whole view of the environment: the token and
// server for this target and nothing else.
//
// It is a closed map, not a fallback onto os.Getenv, so a variable that happens
// to be set in the operator's shell — a real GITHUB_TOKEN, a CI_JOB_TOKEN from
// some other pipeline — cannot reach the adapter and cannot be sent to a lab
// host. Every key an adapter may consult is answered here or answered empty.
func targetEnv(target Target, repo string) func(string) string {
	slug := target.Owner + "/" + repo
	values := map[string]string{}

	switch target.Forge {
	case provider.ForgeForgejo:
		values["FORGEJO_TOKEN"] = target.Token
		values["GITEA_TOKEN"] = target.Token
		values["FORGEJO_SERVER_URL"] = target.BaseURL()
		values["FORGEJO_REPOSITORY"] = slug
	case provider.ForgeGitLab:
		values["GITLAB_TOKEN"] = target.Token
		values["CI_SERVER_URL"] = target.BaseURL()
		values["CI_PROJECT_PATH"] = slug
	case provider.ForgeGitHub, provider.ForgeLocal:
	}

	return func(key string) string { return values[key] }
}

// RepoSlug is the owner/repo form both adapters address a repository by.
func RepoSlug(target Target, repo string) string { return target.Owner + "/" + repo }

// Reading is the target addressing another account's repositories with this
// suite's credential, for the lab's durable fixtures, which belong to the
// lab's fixture owner and are only read. Every mutating helper stays bound to
// this suite's resource prefix, which no durable fixture carries.
func (t Target) Reading(owner string) Target {
	t.Owner = owner

	return t
}

// requireAccepted is the lab-effect boundary every helper that reaches the
// lab passes: it refuses a target the destructive guard never accepted and,
// in a preflight run, stops the scenario here, before the effect. A scenario
// that calls Admitted stops there first, so only one without a boundary gets
// this far; its preflight is then unadmitted.
func requireAccepted(tb TB, target Target) {
	tb.Helper()
	requireAcceptedTarget(tb, target)

	if PreflightRun() {
		tb.Skipf("preflight: %v", errNoPreflightBoundary)
	}
}

// requireAcceptedTarget is requireAccepted without the effect boundary, for
// helpers that read only the contract or the local checkout, which an
// admission may do.
func requireAcceptedTarget(tb TB, target Target) {
	tb.Helper()

	if !target.accepted {
		tb.Fatalf("livetest: refusing to act through a target the destructive guard never accepted")
	}
}
