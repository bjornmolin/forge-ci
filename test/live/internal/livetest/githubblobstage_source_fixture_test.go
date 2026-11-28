// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/lexer"
	"github.com/goccy/go-yaml/parser"
	"github.com/goccy/go-yaml/token"
)

const blobStageEmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// Complete approved roster. Unknown paths are refused even if call-only.
const blobStageCallOnly = `base-image-lifecycle build-cargo build-cli build-go build-gradle-android build-gradle-app build-maven build-npm build-xcode-ios canonical-cli-bootstrap generate-changelog lint-megalinter lint-nanolinter lint-swift promote-stage publish-apple-appstore publish-container publish-google-play publish-maven-central publish-maven-github publish-snapshot-npm pullrequest-orchestrator pullrequest-quality-stage release-build-stage release-create-github release-images-build release-images-promote release-images-sign release-orchestrator release-prepare-stage release-publish-stage release-snapshot-build-stage release-snapshot-orchestrator release-snapshot-publish-stage resolve-forge-ci-bootstrap sbom-cargo sbom-go security-openssf-scorecard slsa-attestor snapshot-images validate-release-prerequisites version-bump`

// SHA256 of JSON-encoded decoded `on` maps from the approved commit. JSON
// sorts map keys; arrays retain order. Bind every filter AND input declaration,
// not merely the trigger names. No GitHub glob implementation is approximated.
// self-release: tags release-request/v*; self-runtime: branches **, PR paths,
// published release, weekly schedule, manual input. Neither admits our tag.
var blobStageEventDigests = map[string]string{
	"release-binary":         "834c9c88cff228002d0f45fb06b2f905b33bce7a60c62b513a6242989a8710f0",
	"self-pullrequest":       "4e0b36505d41a168c47dfafe74c25cae80f02b573724872af5b49db126e48640",
	"self-release":           "946b407e7cbc650e6f47232d1abfd3b2cf4dc9545ce97242be588c5b7767df5a",
	"self-runtime-container": "f140473091c7e905ac0269525d2107cde0ef00781bafc195d6781e581aeb03d8",
}

func blobStageEvents(path string, body []byte) error {
	// Reject YAML indirection, tags, merges and multiple documents rather than
	// accepting alternate parser interpretations. Duplicate keys are rejected
	// by the decoder's default (AllowDuplicateMapKey is never used).
	file, err := parser.ParseBytes(body, 0)
	if err != nil || len(file.Docs) != 1 {
		return errors.New("ambiguous staging workflow YAML")
	}

	pathOn, err := yaml.PathString("$.on")
	if err != nil {
		return err
	}

	on, err := pathOn.FilterFile(file)
	if err != nil || on == nil {
		return errors.New("missing staging workflow events")
	}

	for _, tok := range lexer.Tokenize(on.String()) {
		switch tok.Type {
		case token.AnchorType, token.AliasType, token.TagType, token.MergeKeyType, token.DocumentHeaderType, token.DocumentEndType:
			return errors.New("ambiguous staging workflow YAML")
		default:
			// Ordinary tokens are decoded and matched against the exact event inventory below.
		}
	}

	var document struct {
		On map[string]any `yaml:"on"`
	}
	if err := yaml.Unmarshal(body, &document); err != nil || len(document.On) == 0 {
		return errors.New("invalid staging workflow events")
	}

	name := strings.TrimSuffix(filepath.Base(path), ".yml")
	if path != ".github/workflows/"+name+".yml" {
		return errors.New("unknown staging workflow path")
	}

	if want, ok := blobStageEventDigests[name]; ok {
		encoded, err := json.Marshal(document.On)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(encoded)) != want {
			return errors.New("staging workflow events or filters changed")
		}

		return nil
	}

	for known := range strings.FieldsSeq(blobStageCallOnly) {
		if name == known {
			value, ok := document.On["workflow_call"]

			fields, mapping := value.(map[string]any)
			if !ok || len(document.On) != 1 || (value != nil && !mapping) {
				return errors.New("staging workflow must remain call-only")
			}

			for key := range fields {
				if key != "inputs" && key != "secrets" && key != "outputs" {
					return errors.New("unknown workflow_call configuration")
				}
			}

			return nil
		}
	}

	return errors.New("unknown staging workflow")
}

func blobStageGit(ctx context.Context, root string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "-C", root}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_NO_LAZY_FETCH=1", "GIT_AUTHOR_NAME=Forge CI inert fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Forge CI inert fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid", "GIT_AUTHOR_DATE=2020-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2020-01-01T00:00:00Z"}

	out, err := cmd.Output()
	if err != nil {
		return "", errors.New("cannot inspect or prepare staging Git objects")
	}

	return string(out), nil
}

func blobStageSHA(value string) bool {
	if len(value) != 40 {
		return false
	}

	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

// A distinct parentless empty-tree fixture, created only in a temporary repo.
// It is never represented as engine source or pushed from the engine checkout.
func blobStageSeed(ctx context.Context, root string) (string, error) {
	if _, err := blobStageGit(ctx, root, "init", "--bare", "--object-format=sha1", "--initial-branch="+blobStageBranch); err != nil {
		return "", err
	}

	tree, err := blobStageGit(ctx, root, "hash-object", "-w", "-t", "tree", "/dev/null")
	if err != nil || strings.TrimSpace(tree) != blobStageEmptyTree {
		return "", errors.New("cannot prepare empty seed tree")
	}

	sha, err := blobStageGit(ctx, root, "-c", "commit.gpgsign=false", "commit-tree", blobStageEmptyTree, "-m", "Inert staging default; not engine source")
	if err != nil {
		return "", err
	}

	sha = strings.TrimSpace(sha)

	boundTree, err := blobStageGit(ctx, root, "rev-parse", sha+"^{tree}")
	if err != nil || strings.TrimSpace(boundTree) != blobStageEmptyTree {
		return "", errors.New("local inert seed tree binding failed")
	}

	size, err := blobStageGit(ctx, root, "cat-file", "-s", blobStageEmptyTree)
	if err != nil || strings.TrimSpace(size) != "0" {
		return "", errors.New("local inert tree is not empty")
	}

	return sha, nil
}

func blobStagePushArgs(root, remote, sha, ref string) ([]string, error) {
	if !blobStageSHA(sha) || ((sha != blobStageCommit || ref != "refs/tags/"+blobStageTag) && (sha == blobStageCommit || ref != "refs/heads/"+blobStageBranch)) {
		return nil, errors.New("staging push violates inert-branch/exact-tag contract")
	}

	return []string{"--no-replace-objects", "-C", root, "-c", "push.followTags=false", "push", "--no-follow-tags", "--no-mirror", "--", remote, sha + ":" + ref}, nil
}
