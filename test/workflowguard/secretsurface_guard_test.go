// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// declaredJobSecretReferences is, per job of the workflows that hold release
// signing material, the release token or a registry write credential (the
// container publisher, snapshot images and promotion), the exact set of
// `secrets.*`, `secrets['…']` and
// `github.token` references the job may make anywhere in its text: env, with,
// if, run, or a `secrets:` block of a nested call.
//
// job-privileges.json pins what the token may do; this pins which material a
// job can reach at all. The two signers are the point: the GPG signer must
// never gain a Cosign key, the Cosign signer must never gain the OpenPGP key,
// and the publisher must hold no signing secret. The orchestrator forwards
// larger sets, but only a reference in the leaf job makes a secret usable
// there, so the leaves are what is listed. A job absent from this table, or a
// reference absent from its row, fails the guard: widening is a diff here.
func declaredJobSecretReferences() map[string]map[string][]string {
	return map[string]map[string][]string{
		"release-create-github.yml": {
			"resolve-bootstrap":  nil,
			"generate-changelog": nil,
			"assemble-release":   {"github.token"},
			"sign-release-gpg": {
				"github.token",
				"secrets.RELEASE_GPG_PASSPHRASE",
				"secrets.RELEASE_GPG_PRIVATE_KEY",
				"secrets.RELEASE_GPG_PUBLIC_KEY",
			},
			// The public release key verifies the signed tag (late-authorization)
			// in every job that acts on it; it is not signing material.
			"sign-release": {
				"github.token",
				"secrets.RELEASE_COSIGN_PASSPHRASE",
				"secrets.RELEASE_COSIGN_PRIVATE_KEY",
				"secrets.RELEASE_GPG_PUBLIC_KEY",
			},
			"create-release": {"github.token", "secrets.RELEASE_GPG_PUBLIC_KEY", "secrets.RELEASE_TOKEN"},
		},
		"release-prepare-stage.yml": {
			"resolve-bootstrap":       nil,
			"generate-full-changelog": nil,
			"prepare-version-files":   {"github.token"},
			"version-bump": {
				"github.token",
				"secrets.RELEASE_GPG_PASSPHRASE",
				"secrets.RELEASE_GPG_PRIVATE_KEY",
				"secrets.RELEASE_SSH_SIGNING_KEY",
				"secrets.RELEASE_TOKEN",
			},
			"summarize-prepare-stage": nil,
		},
		"version-bump.yml": {
			"resolve-bootstrap":       nil,
			"generate-full-changelog": nil,
			"prepare-version-files":   {"github.token"},
			"bump-version": {
				"github.token",
				"secrets.RELEASE_GPG_PASSPHRASE",
				"secrets.RELEASE_GPG_PRIVATE_KEY",
				"secrets.RELEASE_SSH_SIGNING_KEY",
				"secrets.RELEASE_TOKEN",
			},
		},
		"generate-changelog.yml": {
			"resolve-bootstrap":  nil,
			"generate-changelog": {"github.token"},
		},
		"publish-container.yml": {
			"resolve-bootstrap": nil,
			"prep":              nil,
			"shared-build":      {"secrets.CODE_SCANNING_TOKEN", "secrets.FORGE_CI_BUILD_SECRETS_JSON", "secrets['registry-password']", "secrets['registry-read-password']"},
			"shared-sign":       {"secrets.RELEASE_COSIGN_PASSPHRASE", "secrets.RELEASE_COSIGN_PRIVATE_KEY", "secrets['registry-password']"},
			"shared-promote":    {"secrets['registry-password']"},
		},
		"release-images-build.yml": {
			"resolve-bootstrap": nil,
			"plan":              {"github.token"},
			"fetch-inputs":      {"github.token", "secrets['registry-read-password']"},
			"build":             {"github.token", "secrets.FORGE_CI_BUILD_SECRETS_JSON"},
			"public-sbom":       {"github.token", "secrets['registry-read-password']"},
			"publish":           {"github.token", "secrets.CODE_SCANNING_TOKEN", "secrets['registry-password']"},
			"validate-only":     {"github.token"},
		},
		"release-images-sign.yml": {
			"resolve-bootstrap": nil,
			"checkpoint":        {"github.token"},
			"sign":              {"github.token", "secrets.RELEASE_COSIGN_PASSPHRASE", "secrets.RELEASE_COSIGN_PRIVATE_KEY", "secrets['registry-password']"},
		},
		"release-images-promote.yml": {
			"resolve-bootstrap": nil,
			"gate":              nil,
			// The ladder's rungs share the promote job's steps; a rung reads
			// only its own destination's password, by job id.
			"promote":    {"github.token", "secrets['production-registry-password']", "secrets['registry-password']", "secrets['stage-registry-password']"},
			"dev":        {"github.token", "secrets['production-registry-password']", "secrets['registry-password']", "secrets['stage-registry-password']"},
			"staging":    {"github.token", "secrets['production-registry-password']", "secrets['registry-password']", "secrets['stage-registry-password']"},
			"production": {"github.token", "secrets['production-registry-password']", "secrets['registry-password']", "secrets['stage-registry-password']"},
		},
		"base-image-lifecycle.yml": {
			"resolve-bootstrap": nil,
			"plan":              nil,
			"build":             {"github.token", "secrets.PARENT_REGISTRY_READ_TOKEN"},
			"publish":           {"github.token", "secrets.RELEASE_REGISTRY_TOKEN"},
			"sign":              {"github.token", "secrets.RELEASE_COSIGN_PASSPHRASE", "secrets.RELEASE_COSIGN_PRIVATE_KEY", "secrets.RELEASE_REGISTRY_TOKEN"},
			"promote":           {"secrets.RELEASE_REGISTRY_TOKEN"},
			"authenticate":      {"secrets.RELEASE_REGISTRY_TOKEN"},
		},
		"snapshot-images.yml": {
			"resolve-bootstrap": nil,
			"plan":              nil,
			"build-artifacts":   nil,
			// Runs the consumer's build for a file output: no token, no secret.
			"build-files":     nil,
			"prepare-context": {"github.token"},
			"build":           nil,
			"publish":         {"github.token", "secrets.registry-password"},
			"collect":         nil,
		},
		"promote-stage.yml": {
			"shared-promote": {"secrets['registry-password']", "secrets['stage-registry-password']"},
		},
		"validate-release-prerequisites.yml": {
			"resolve-bootstrap": nil,
			"validate": {
				"github.token",
				"secrets.CODE_SCANNING_TOKEN",
				"secrets.MAVEN_CENTRAL_PASSWORD",
				"secrets.MAVEN_CENTRAL_USERNAME",
				"secrets.NPM_TOKEN",
				"secrets.RELEASE_GPG_PASSPHRASE",
				"secrets.RELEASE_GPG_PRIVATE_KEY",
				"secrets.RELEASE_GPG_PUBLIC_KEY",
				"secrets.RELEASE_TOKEN",
			},
		},
	}
}

var secretReferencePattern = regexp.MustCompile(`secrets\.[A-Za-z0-9_-]+|secrets\[['"][A-Za-z0-9_-]+['"]\]|github\.token`)

func TestJobSecretReferences_AreDeclared(t *testing.T) {
	t.Parallel()

	for file, declared := range declaredJobSecretReferences() {
		root, err := effectiveWorkflow(reporoot.ReadFile(t, ".github/workflows/"+file))
		require.NoError(t, err, file)

		jobs := mappingChild(root, "jobs")
		require.NotNil(t, jobs, file)

		var names []string

		for i := 0; i+1 < len(jobs.Content); i += 2 {
			name, job := jobs.Content[i].Value, jobs.Content[i+1]
			names = append(names, name)

			want, ok := declared[name]
			require.Truef(t, ok, "%s job %s is not in declaredJobSecretReferences; list the secrets it may reference", file, name)

			found := map[string]bool{}
			collectSecretReferences(job, found)

			if scalarChild(job, "secrets") == "inherit" {
				found["secrets: inherit"] = true
			}

			got := slices.Sorted(func(yield func(string) bool) {
				for reference := range found {
					if !yield(reference) {
						return
					}
				}
			})

			require.Equalf(t, want, nilIfEmpty(got), "%s job %s references other material than declared", file, name)
		}

		slices.Sort(names)

		declaredNames := slices.Sorted(func(yield func(string) bool) {
			for name := range declared {
				if !yield(name) {
					return
				}
			}
		})
		require.Equalf(t, declaredNames, names, "%s: the declared job set and the workflow's jobs differ", file)
	}
}

func collectSecretReferences(node *yaml.Node, found map[string]bool) {
	if node == nil {
		return
	}

	if node.Kind == yaml.ScalarNode {
		for _, match := range secretReferencePattern.FindAllString(node.Value, -1) {
			found[match] = true
		}

		return
	}

	for _, child := range node.Content {
		collectSecretReferences(child, found)
	}
}

func nilIfEmpty(values []string) []string {
	if len(values) == 0 {
		return nil
	}

	return values
}

// A reusable workflow reads every secret it declares. A declared secret no
// job reads still reaches the workflow from each caller that passes it, a key
// carried where nothing needs it.
func TestReusableWorkflowsReadEveryDeclaredSecret(t *testing.T) {
	t.Parallel()

	paths, err := filepath.Glob(filepath.Join(reporoot.Path(t), ".github", "workflows", "*.yml"))
	require.NoError(t, err)

	for _, path := range paths {
		body, err := os.ReadFile(path)
		require.NoError(t, err)

		root, err := effectiveWorkflow(body)
		require.NoError(t, err, path)

		secrets := mappingChild(mappingChild(mappingChild(root, "on"), "workflow_call"), "secrets")
		if secrets == nil {
			continue
		}

		found := map[string]bool{}
		collectSecretReferences(mappingChild(root, "jobs"), found)

		for i := 0; i+1 < len(secrets.Content); i += 2 {
			name := secrets.Content[i].Value
			require.Truef(t, found["secrets."+name] || found["secrets['"+name+"']"] || found[`secrets["`+name+`"]`],
				"%s declares secret %s but no job reads it", filepath.Base(path), name)
		}
	}
}
