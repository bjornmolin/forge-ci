// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provenance"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
)

// ReadCheckpointImageProvenance consumes the retained file signer's checkpoint,
// not the consumer checkout. It preserves the signed attachment's bytes, including
// its original dependency metadata. The publication ledger is admitted by the
// caller against its separately retained publication digest.
func ReadCheckpointImageProvenance(directory, digest string, subjects []provenance.Subject, repository, ref, sha string) (_ []byte, retErr error) {
	if digest == "" {
		return nil, fmt.Errorf("image checkpoint requires retained digest: %w", errs.ErrUsage)
	}

	if err := VerifyDistWithManifestRoot(directory, digest, "."); err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}

	defer func() { retErr = errors.Join(retErr, root.Close()) }()

	body, err := root.ReadFile(domainrelease.DefaultAssemblyFile)
	if err != nil {
		return nil, err
	}

	var assembly domainrelease.Assembly
	if err := json.Unmarshal(body, &assembly); err != nil {
		return nil, err
	}

	if assembly.Version != domainrelease.AssemblyVersion {
		return nil, fmt.Errorf("unsupported image checkpoint assembly version: %w", errs.ErrValidation)
	}

	selected, err := checkpointImageAttachment(assembly)
	if err != nil {
		return nil, err
	}

	body, err = root.ReadFile(selected)
	if err != nil {
		return nil, err
	}

	if err := validateCheckpointImageStatement(body, subjects, repository, ref, sha); err != nil {
		return nil, err
	}

	return body, nil
}

func checkpointImageAttachment(assembly domainrelease.Assembly) (string, error) {
	var selected string

	for _, asset := range assembly.Assets {
		if asset.SourcePath != ".forge-ci/image-provenance.intoto.json" {
			continue
		}

		if selected != "" || asset.SourceKind != assemblySourceAttachment || asset.Name != "image-provenance.intoto.json" || !filepath.IsLocal(asset.Path) || filepath.Clean(asset.Path) != asset.Path || !strings.HasPrefix(asset.Path, "release-files/") {
			return "", fmt.Errorf("ambiguous or unsafe image provenance attachment: %w", errs.ErrValidation)
		}

		selected = asset.Path
	}

	if selected == "" {
		return "", fmt.Errorf("assembly lacks image provenance attachment: %w", errs.ErrMissingInput)
	}

	return selected, nil
}

type checkpointSubject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

type checkpointDependency struct {
	URI    string            `json:"uri"`
	Digest map[string]string `json:"digest"`
}

func validateCheckpointImageStatement(body []byte, subjects []provenance.Subject, repository, ref, sha string) error {
	var statement struct {
		Type          string              `json:"_type"`
		PredicateType string              `json:"predicateType"`
		Subject       []checkpointSubject `json:"subject"`
		Predicate     struct {
			BuildDefinition struct {
				BuildType          string `json:"buildType"`
				ExternalParameters struct {
					Source string `json:"source"`
					Ref    string `json:"ref"`
				} `json:"externalParameters"`
				ResolvedDependencies []checkpointDependency `json:"resolvedDependencies"`
			} `json:"buildDefinition"`
		} `json:"predicate"`
	}
	if err := json.Unmarshal(body, &statement); err != nil {
		return err
	}

	fail := func() error {
		return fmt.Errorf("checkpoint image provenance differs from admitted publication or release source: %w", errs.ErrValidation)
	}

	definition := statement.Predicate.BuildDefinition
	if statement.Type != "https://in-toto.io/Statement/v1" || statement.PredicateType != "https://slsa.dev/provenance/v1" || definition.BuildType != provenance.ReleaseBuildType || definition.ExternalParameters.Source != "git+"+repository || definition.ExternalParameters.Ref != ref || len(subjects) == 0 || len(statement.Subject) != len(subjects) {
		return fail()
	}

	if !checkpointSubjectsMatch(statement.Subject, subjects) {
		return fail()
	}

	if !checkpointSourceMatches(definition.ResolvedDependencies, repository, ref, sha) {
		return fail()
	}

	return nil
}

func checkpointSubjectsMatch(actual []checkpointSubject, subjects []provenance.Subject) bool {
	wanted := make(map[string]string, len(subjects))
	for _, subject := range subjects {
		wanted[subject.Name] = subject.SHA256
	}

	for _, subject := range actual {
		if hash, ok := wanted[subject.Name]; !ok || len(subject.Digest) != 1 || subject.Digest["sha256"] != hash {
			return false
		}

		delete(wanted, subject.Name)
	}

	return len(wanted) == 0
}

func checkpointSourceMatches(dependencies []checkpointDependency, repository, ref, sha string) bool {
	source := provenance.SourceDependency(repository, ref, sha)
	found := false

	for _, dependency := range dependencies {
		if dependency.URI == source.URI {
			if found || len(dependency.Digest) != 1 || dependency.Digest["gitCommit"] != sha {
				return false
			}

			found = true
		}
	}

	return found
}
