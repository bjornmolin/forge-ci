// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// The forge-native package registries, as an oracle.
//
// A package publish is only believable if the forge says the package is there,
// and the two forges answer that question through different APIs: GitLab lists
// packages under the project, the Gitea family lists them under the owner. That
// difference is exactly the kind of knowledge this kit exists to absorb, so a
// scenario can ask "is it published?" without knowing which forge it is talking
// to.
//
// Deliberately not asked through npm or mvn: the tool that published is the
// worst possible witness that publishing worked. The forge's own REST API is the
// oracle, the same rule the rest of this kit follows.

// PublishedPackageVersions returns the versions the forge lists for one package
// in one ecosystem, or an empty slice when the forge knows of none.
//
// ecosystem is spelled the way each forge spells it ("npm", "maven"); both
// forges happen to agree on those two names.
func PublishedPackageVersions(tb TB, target Target, repo, ecosystem, name string) []string {
	tb.Helper()
	requireAccepted(tb, target)

	ctx, cancel := context.WithTimeout(Context(tb), timeoutAPI)
	defer cancel()

	packages, err := publishedPackages(target, repo, ecosystem, name, packageRequests(ctx, target))
	if err != nil {
		tb.Fatalf("livetest: read published packages: %v", err)

		return nil
	}

	versions := make([]string, 0, len(packages))
	for _, pkg := range packages {
		versions = append(versions, pkg.Version)
	}

	return versions
}

// DeletePublishedPackage removes one published version, and is a no-op when the
// forge has already forgotten it.
//
// Needed because a package does not belong to the scratch repository that
// published it on every forge: the Gitea family scopes packages to the OWNER, so
// deleting the repository leaves the package behind and the next run inherits
// it. GitLab scopes to the project and is cleaned up by the repository delete,
// but both are swept here so the rule is one rule.
func DeletePublishedPackage(tb TB, target Target, repo, ecosystem, name, version string) {
	tb.Helper()
	requireAccepted(tb, target)

	if err := refuseDemoDeletion(target); err != nil {
		cleanupErrorf(tb, "livetest: %v", err)

		return
	}

	// Own root, not tb.Context(): this runs from Cleanup, where the test
	// context is already cancelled.
	ctx, cancel := cleanupContext(timeoutAPI)
	defer cancel()

	if err := deletePublishedPackage(target, repo, ecosystem, name, version, packageRequests(ctx, target)); err != nil {
		cleanupErrorf(tb, "livetest: cleanup %s package %s@%s: %v", ecosystem, name, version, err)
	}
}

// ClearLeftoverPackageVersions removes, before a release is requested, the
// versions of one package an earlier run left in the registry, as
// NewScratchRepo deletes a leftover repository before it creates one. A run
// killed before its cleanup leaves them: the Gitea family scopes packages to
// the owner, so deleting the repository keeps them, and the release would be
// refused or show nothing. They are no other run's: the launcher holds the
// lab account's lock through each run and its cleanup. The demo account's
// are kept demos, so there they are refused and not removed.
func ClearLeftoverPackageVersions(tb TB, target Target, repo, ecosystem, name string, versions []string) {
	tb.Helper()
	requireAccepted(tb, target)

	if len(versions) == 0 {
		return
	}

	if err := refuseDemoDeletion(target); err != nil {
		tb.Fatalf("livetest: the %s registry already holds %s %v, which a release cannot publish again: %v", ecosystem, name, versions, err)

		return
	}

	ctx, cancel := context.WithTimeout(Context(tb), timeoutAPI)
	defer cancel()

	for _, version := range versions {
		if err := deletePublishedPackage(target, repo, ecosystem, name, version, packageRequests(ctx, target)); err != nil {
			tb.Fatalf("livetest: remove the %s package %s@%s an earlier run left: %v", ecosystem, name, version, err)

			return
		}

		tb.Logf("livetest: removed the %s package %s@%s an earlier run left", ecosystem, name, version)
	}
}

type publishedPackage struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	PackageType string `json:"package_type"`
	Type        string `json:"type"`
}

type packageRequest func(method, endpoint string, into any, accept ...int) error

func packageRequests(ctx context.Context, target Target) packageRequest {
	return func(method, endpoint string, into any, accept ...int) error {
		_, err := decode(ctx, target, method, endpoint, nil, into, accept...)

		return err
	}
}

// Both precondition and post-cleanup observation inspect every page. A lookup
// failure is never evidence that the requested version is absent.
func publishedPackages(target Target, repo, ecosystem, name string, request packageRequest) ([]publishedPackage, error) {
	endpoint := target.BaseURL() + "/api/v1/packages/" + url.PathEscape(target.Owner) + "?type=" + url.QueryEscape(ecosystem) + "&limit=100"
	if target.Forge == provider.ForgeGitLab {
		endpoint = target.BaseURL() + "/api/v4/projects/" + url.PathEscape(target.Owner+"/"+repo) + "/packages?per_page=100"
	}

	var found []publishedPackage

	for page := 1; ; page++ {
		var packages []publishedPackage
		if err := request(http.MethodGet, endpoint+"&page="+strconv.Itoa(page), &packages, http.StatusOK); err != nil {
			return nil, err
		}

		for _, pkg := range packages {
			kind := pkg.Type
			if target.Forge == provider.ForgeGitLab {
				kind = pkg.PackageType
			}

			if pkg.Name == name && kind == ecosystem {
				found = append(found, pkg)
			}
		}

		if len(packages) < 100 {
			return found, nil
		}
	}
}

func deletePublishedPackage(target Target, repo, ecosystem, name, version string, request packageRequest) error {
	packages, err := publishedPackages(target, repo, ecosystem, name, request)
	if err != nil {
		return fmt.Errorf("lookup before cleanup: %w", err)
	}

	for _, pkg := range packages {
		if pkg.Version != version {
			continue
		}

		endpoint := target.BaseURL() + "/api/v1/packages/" + url.PathEscape(target.Owner) + "/" + url.PathEscape(ecosystem) + "/" + url.PathEscape(name) + "/" + url.PathEscape(version)
		if target.Forge == provider.ForgeGitLab {
			if pkg.ID <= 0 {
				return fmt.Errorf("package lookup returned no valid id: %w", errs.ErrMalformedInput)
			}

			endpoint = target.BaseURL() + "/api/v4/projects/" + url.PathEscape(target.Owner+"/"+repo) + "/packages/" + strconv.Itoa(pkg.ID)
		}

		if deleteErr := request(http.MethodDelete, endpoint, nil, http.StatusNoContent, http.StatusOK, http.StatusNotFound); deleteErr != nil {
			return fmt.Errorf("delete package: %w", deleteErr)
		}
	}

	remaining, err := publishedPackages(target, repo, ecosystem, name, request)
	if err != nil {
		return fmt.Errorf("verify cleanup: %w", err)
	}

	for _, pkg := range remaining {
		if pkg.Version == version {
			return fmt.Errorf("package version remains after cleanup: %w", errs.ErrValidation)
		}
	}

	return nil
}

// DeleteOwnerPackage removes every version of one owner-scoped package on a
// Gitea-family forge before a run, and returns how many it removed. A cold
// base route deletes the trial's base package with it, so the release finds
// no published base. GitLab keeps images in the project's container
// registry, not here, so it is refused.
func DeleteOwnerPackage(tb TB, target Target, ecosystem, name string) int {
	tb.Helper()
	requireAccepted(tb, target)

	if target.Forge == provider.ForgeGitLab {
		tb.Fatalf("livetest: deleting the owner package %s is for the Gitea family; GitLab keeps it under the project", name)

		return 0
	}

	if err := refuseDemoDeletion(target); err != nil {
		tb.Fatalf("livetest: %v", err)

		return 0
	}

	ctx, cancel := context.WithTimeout(Context(tb), timeoutAPI)
	defer cancel()

	request := packageRequests(ctx, target)

	found, err := publishedPackages(target, "", ecosystem, name, request)
	if err != nil {
		tb.Fatalf("livetest: list %s package %s: %v", ecosystem, name, err)
	}

	for _, pkg := range found {
		endpoint := target.BaseURL() + "/api/v1/packages/" + url.PathEscape(target.Owner) + "/" + url.PathEscape(ecosystem) + "/" + url.PathEscape(name) + "/" + url.PathEscape(pkg.Version)
		if err := request(http.MethodDelete, endpoint, nil, http.StatusNoContent, http.StatusOK, http.StatusNotFound); err != nil {
			tb.Fatalf("livetest: delete %s package %s: %v", ecosystem, name, err)
		}
	}

	remaining, err := publishedPackages(target, "", ecosystem, name, request)
	if err != nil {
		tb.Fatalf("livetest: verify deletion of %s package %s: %v", ecosystem, name, err)
	}

	if len(remaining) != 0 {
		tb.Fatalf("livetest: %d versions of %s package %s remain after deletion", len(remaining), ecosystem, name)
	}

	return len(found)
}

// NPMPackageName is the name a package must carry to be publishable to this
// forge's npm registry.
//
// This is a real divergence rather than a convenience. The Gitea family serves
// npm under /api/packages/<owner>/npm/ and requires the package to be scoped to
// that owner, so an unscoped name is rejected outright. GitLab's project-level
// registry accepts any name. A fixture that hard-coded one shape would be
// testing a forge it was not running against.
func NPMPackageName(target Target, base string) string {
	if target.Forge == provider.ForgeGitLab {
		return base
	}

	return "@" + target.Owner + "/" + base
}

// SetRepoSecret puts a secret on the scratch repository so a workflow can
// reference it, and returns the expression a job uses to read it.
//
// Needed because a forge's automatic job token is not always enough. Forgejo's
// is documented as having read permission to the repository on push events, and
// it is refused by the package registry — measured, not assumed: a PUT with it
// answers 401/403. So publishing packages from Forgejo Actions requires a token
// carrying write:package, exactly as a real pipeline would have to supply one.
// GitLab needs nothing here: $CI_REGISTRY_PASSWORD / $CI_JOB_TOKEN already carry
// package-write for the project that issued them.
func SetRepoSecret(tb TB, target Target, repo, name, value string) {
	tb.Helper()
	requireAccepted(tb, target)

	ctx, cancel := context.WithTimeout(Context(tb), timeoutAPI)
	defer cancel()

	switch target.Forge {
	case provider.ForgeGitLab:
		// GitLab CI variables are project variables; not needed by any scenario
		// yet, and adding an unused branch would be untested code.
		tb.Fatalf("livetest: SetRepoSecret is not implemented for %s", target.Forge)
	case provider.ForgeForgejo, provider.ForgeGitHub, provider.ForgeLocal:
		endpoint := target.BaseURL() + "/api/v1/repos/" + url.PathEscape(target.Owner) + "/" +
			url.PathEscape(repo) + "/actions/secrets/" + url.PathEscape(name)
		if err := discard(ctx, target, http.MethodPut, endpoint,
			map[string]any{"data": value},
			http.StatusCreated, http.StatusNoContent, http.StatusOK); err != nil {
			tb.Fatalf("livetest: set secret %s on %s/%s: %v", name, target.Owner, repo, err)
		}
	}
}

// MavenPackageName is the name a forge lists a Maven artifact under.
//
// The two spell coordinates differently: GitLab's package registry names the
// package "<groupId as path>/<artifactId>", while the Gitea family joins them
// with a colon. Asserting one spelling on both would fail against whichever
// forge was not the one it was written for.
func MavenPackageName(target Target, groupID, artifactID string) string {
	if target.Forge == provider.ForgeGitLab {
		return strings.ReplaceAll(groupID, ".", "/") + "/" + artifactID
	}

	return groupID + ":" + artifactID
}

// MavenRegistryFile reads bytes independently of the publishing command. The
// forge-native registry URL and lab transport remain owned by the test kit.
func MavenRegistryFile(tb TB, target Target, repo, relative string) []byte {
	tb.Helper()
	requireAccepted(tb, target)

	if !fs.ValidPath(relative) || strings.ContainsAny(relative, "\\%?#") {
		tb.Fatalf("livetest: invalid Maven fixture file coordinate")

		return nil
	}

	ctx, cancel := context.WithTimeout(Context(tb), timeoutAPI)
	defer cancel()

	var base string

	switch target.Forge {
	case provider.ForgeForgejo:
		base = target.BaseURL() + "/api/packages/" + url.PathEscape(target.Owner) + "/maven/"
	case provider.ForgeGitLab:
		id, exists, err := repositoryID(ctx, target, repo)
		if err != nil || !exists {
			tb.Fatalf("livetest: resolve Maven registry project: %v", err)

			return nil
		}

		base = target.BaseURL() + "/api/v4/projects/" + strconv.FormatInt(id, 10) + "/packages/maven/"
	default:
		tb.Fatalf("livetest: Maven registry readback is unsupported for %s", target.Forge)

		return nil
	}

	body, err := fetch(ctx, target, base+relative, 16<<20)
	if err != nil {
		tb.Fatalf("livetest: read Maven registry artifact: %v", err)

		return nil
	}

	return body
}
