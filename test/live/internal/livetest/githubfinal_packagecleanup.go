// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	sdk "github.com/google/go-github/v91/github"
)

var errFinalPackageCleanup = errors.New("exact package cleanup refused")

func (p *finalPackages) scope() error {
	if !strings.HasPrefix(p.repository, "fci-") || len(p.repository) <= len("fci-") || strings.ContainsAny(p.repository, "/\\%?# \t\r\n") || len(p.names) == 0 {
		return fmt.Errorf("%w: invalid fresh package namespace", errFinalPackageCleanup)
	}

	seen := map[string]bool{}

	if p.aggregate {
		if len(p.names) != 1 || p.names[0] != p.repository {
			return fmt.Errorf("%w: invalid aggregate package scope", errFinalPackageCleanup)
		}

		return nil
	}

	for _, name := range p.names {
		suffix, ok := strings.CutPrefix(name, p.repository+"/")
		if !ok || suffix == "" || suffix == "." || suffix == ".." || strings.ContainsAny(suffix, "/\\%?# \t\r\n") || seen[name] {
			return fmt.Errorf("%w: invalid exact package name", errFinalPackageCleanup)
		}

		seen[name] = true
	}

	return nil
}

func (p *finalPackages) matches(pkg *sdk.Package, name string) bool {
	r := pkg.GetRepository()

	return pkg.GetID() > 0 && pkg.GetName() == name && pkg.GetPackageType() == packageTypeContainer &&
		pkg.GetOwner().GetID() == finalOrgID && pkg.GetOwner().GetLogin() == finalOrg &&
		r.GetID() == p.repositoryID && r.GetName() == p.repository && r.GetFullName() == finalOrg+"/"+p.repository &&
		r.GetOwner().GetID() == finalOrgID && r.GetOwner().GetLogin() == finalOrg &&
		pkg.VersionCount != nil && pkg.GetVersionCount() >= 0
}

// Canonical digest/tag inventories compare identities, not list ordering. Empty
// tags are valid for OCI child manifests, signatures and interrupted uploads.
func finalVersionIdentity(version *sdk.PackageVersion) (string, error) {
	if version.GetID() <= 0 || version.DeletedAt != nil || !pinnedImage.MatchString("x@"+version.GetName()) {
		return "", fmt.Errorf("%w: invalid package version identity", errFinalPackageCleanup)
	}

	var metadata struct {
		Type      string `json:"package_type"`
		Container *struct {
			Tags *[]string `json:"tags"`
		} `json:"container"`
	}
	if err := json.Unmarshal(version.Metadata, &metadata); err != nil || metadata.Type != packageTypeContainer || metadata.Container == nil || metadata.Container.Tags == nil {
		return "", fmt.Errorf("%w: package version metadata incomplete", errFinalPackageCleanup)
	}

	tags := slices.Clone(*metadata.Container.Tags)
	slices.Sort(tags)

	for i, tag := range tags {
		if tag == "" || strings.ContainsAny(tag, "\x00\n\r ") || i > 0 && tag == tags[i-1] {
			return "", fmt.Errorf("%w: invalid package version tags", errFinalPackageCleanup)
		}
	}

	return version.GetName() + "\x00" + strings.Join(tags, "\x00"), nil
}

func (p *finalPackages) versionInventory(ctx context.Context, name string, pkg *sdk.Package) (map[int64]string, error) {
	const maxPages = 10

	versions := map[int64]string{}

	for page := 1; page <= maxPages; page++ {
		list, response, err := p.api.Organizations.PackageGetAllVersions(ctx, finalOrg, packageTypeContainer, name, &sdk.PackageListOptions{State: new("active"), PerPage: 100, Page: page})
		if err != nil || response == nil || response.StatusCode != http.StatusOK || list == nil || len(list) > 100 {
			return nil, fmt.Errorf("%w: package version inventory unreadable: %s", errFinalPackageCleanup, finalAPIStatus(response, err))
		}

		for _, version := range list {
			identity, err := finalVersionIdentity(version)
			if err != nil {
				return nil, err
			}

			if _, exists := versions[version.GetID()]; exists {
				return nil, fmt.Errorf("%w: duplicate package version identity", errFinalPackageCleanup)
			}

			versions[version.GetID()] = identity
		}

		if response.NextPage == 0 {
			if int64(len(versions)) != pkg.GetVersionCount() {
				return nil, fmt.Errorf("%w: package version inventory count mismatch", errFinalPackageCleanup)
			}

			return versions, nil
		}

		if response.NextPage != page+1 || len(list) == 0 {
			return nil, fmt.Errorf("%w: package version pagination changed", errFinalPackageCleanup)
		}
	}

	return nil, fmt.Errorf("%w: package version inventory exceeds cleanup bound", errFinalPackageCleanup)
}

func (p *finalPackages) recheckVersions(ctx context.Context, name string, pkg *sdk.Package, versions map[int64]string) error {
	for _, id := range slices.Sorted(maps.Keys(versions)) {
		version, response, err := p.api.Organizations.PackageGetVersion(ctx, finalOrg, packageTypeContainer, name, id)
		if err != nil || response == nil || response.StatusCode != http.StatusOK {
			return fmt.Errorf("%w: exact package version read failed: %s", errFinalPackageCleanup, finalAPIStatus(response, err))
		}

		identity, err := finalVersionIdentity(version)
		if err != nil || version.GetID() != id || identity != versions[id] {
			return fmt.Errorf("%w: package version changed before package deletion", errFinalPackageCleanup)
		}
	}

	current, err := p.versionInventory(ctx, name, pkg)
	if err != nil {
		return err
	}

	if !maps.Equal(current, versions) {
		return fmt.Errorf("%w: package version inventory changed before package deletion", errFinalPackageCleanup)
	}

	return nil
}

// After the one accepted DELETE, only observe. Never repeat a mutation, adopt a
// replacement package, or interpret a permissions/transport error as absence.
func (p *finalPackages) confirmAbsent(ctx context.Context, name string, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		pkg, response, err := p.api.Organizations.GetPackage(ctx, finalOrg, packageTypeContainer, name)
		if err != nil && response != nil && response.StatusCode == http.StatusNotFound {
			return nil
		}

		diagnostic := fmt.Errorf("%w: package deletion not confirmed: %s", errFinalPackageCleanup, finalAPIStatus(response, err))
		if err != nil || response == nil || response.StatusCode != http.StatusOK || !p.matches(pkg, name) || pkg.GetID() != id {
			return diagnostic
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: package absence deadline: %s", errFinalPackageCleanup, finalAPIStatus(response, ctx.Err()))
		case <-ticker.C:
		}
	}
}
