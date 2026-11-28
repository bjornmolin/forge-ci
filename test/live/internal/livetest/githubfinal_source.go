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
	"slices"
	"strings"

	appconfig "github.com/diggsweden/forge-ci/internal/app/config"
	"github.com/diggsweden/forge-ci/internal/domain/output"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/lexer"
	"github.com/goccy/go-yaml/parser"
	"github.com/goccy/go-yaml/token"
)

var (
	errFinalConsumerRoot        = errors.New("absolute final consumer checkout required")
	errFinalConsumerCommit      = errors.New("final consumer must be reviewed 7371653d runtime-extraction export")
	errFinalConsumerClean       = errors.New("final consumer must remain clean")
	errFinalConsumerDeclaration = errors.New("final consumer must select .forge-ci/artifacts.yml")
	errFinalConsumerBuilds      = errors.New("final Go consumer requires two native image builds")
	errFinalConsumerExtract     = errors.New("final Go consumer must extract /usr/local/bin/my-service from runtime")
)

var (
	errFinalWorkflowYAML            = errors.New("ambiguous final workflow YAML")
	errFinalWorkflowEventsMissing   = errors.New("missing final workflow events")
	errFinalWorkflowEventsAmbiguous = errors.New("ambiguous final workflow events")
	errFinalWorkflowEventsInvalid   = errors.New("invalid final workflow events")
	errFinalWorkflowPath            = errors.New("unknown final workflow path")
	errFinalWorkflowEventsChanged   = errors.New("final workflow event map changed")
	errFinalWorkflowCallOnly        = errors.New("final workflow must remain call-only")
	errFinalWorkflowCallField       = errors.New("unknown workflow_call field")
	errFinalWorkflowUnknown         = errors.New("unknown final workflow")
)

var (
	errFinalGitObjects        = errors.New("cannot inspect or prepare final Git objects")
	errFinalSourceRoot        = errors.New("absolute frozen checkout required")
	errFinalSourceCommit      = errors.New("final source must be frozen 560bd0f")
	errFinalSourceClean       = errors.New("frozen source must be clean")
	errFinalSourceChecksum    = errors.New("final engine checksum changed")
	errFinalWorkflowInventory = errors.New("invalid workflow inventory")
	errFinalWorkflowCount     = errors.New("complete 46-workflow inventory required")
	errFinalPushBoundary      = errors.New("final push violates exact tag/inert branch boundary")
)

// FinalGitHubCommit is the one reviewed engine identity admitted by this controller.
// It and finalPins bind the hosted acceptance evidence: change them only with a new hosted run.
const FinalGitHubCommit = "560bd0f1b6236483d0c2cd93c9854d59a8a424d3"
const finalTag = "v0.0.0-fci560bd0f"
const finalBranch = "fci-runtime-inert"
const finalEmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
const finalWorkflow = ".github/workflows/self-runtime-container.yml"
const finalOrg = "hanklankorg"
const finalOrgID int64 = 341275058

// ValidateFinalGitHubConsumer admits the exact migrated export and plans its
// selected declaration before either final entry point allocates a runtime.
func ValidateFinalGitHubConsumer(ctx context.Context, root string) error {
	if !filepath.IsAbs(root) {
		return errFinalConsumerRoot
	}

	head, err := finalGit(ctx, root, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(head) != "7371653d1b0a38dd596ff2ebfa98d2f6bcf1dc4c" {
		return errFinalConsumerCommit
	}

	status, err := finalGit(ctx, root, "status", "--porcelain", "--untracked-files=all")
	if err != nil || status != "" {
		return errFinalConsumerClean
	}

	return validateFinalConsumerPlan(root)
}

func validateFinalConsumerPlan(root string) error {
	body, err := readHostedCheckoutFile(root, "test/live/github/workflows/release-workflow.yml")
	if err != nil {
		return err
	}

	var workflow struct {
		Jobs map[string]struct {
			With struct {
				Declaration string `yaml:"artifacts-config"`
			} `yaml:"with"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(body, &workflow); err != nil {
		return err
	}

	declaration := workflow.Jobs["release"].With.Declaration
	if declaration != ".forge-ci/artifacts.yml" {
		return errFinalConsumerDeclaration
	}

	plan, err := appconfig.ResolveReleaseImagesPlan(appconfig.EmitReleaseImagesPlanInput{
		Config: appconfig.EmitConfigPlanInput{Path: filepath.Join(root, declaration)},
		Images: pipeline.ReleaseImagesInput{ImageRepository: "ghcr.io/hanklankorg/final-consumer-preflight", Repository: "hanklankorg/final-consumer-preflight", ReleaseTag: "v0.2.0"},
	}, output.Annotator{})
	if err != nil {
		return fmt.Errorf("final consumer release-images preflight: %w", err)
	}

	if len(plan.Builds) != 2 {
		return errFinalConsumerBuilds
	}

	for _, build := range plan.Builds {
		if build.Target != workflowRuntimeProfile || len(build.BinaryPaths) != 1 || build.BinaryPaths[0] != "/usr/local/bin/my-service" {
			return errFinalConsumerExtract
		}
	}

	wire, err := json.Marshal(plan)
	if err != nil {
		return err
	}

	_, err = pipeline.ReadImageBuildPlan(string(wire), "ghcr.io/hanklankorg/final-consumer-preflight", "v0.2.0")

	return err
}

// finalPins are the engine checksums of FinalGitHubCommit, not of this tree.
var finalPins = map[string]string{
	".engine/bin/forge-ci-linux-amd64.sha256": "5a6364cb37f09b07a6828defd3abea2ce434b5ad451e32e632387f6da8f3aaf2  bin/forge-ci\n",
	".engine/bin/forge-ci-linux-arm64.sha256": "f99afec2eb040c1f2e4e184592e7f101f4f9c169a1666d78df0bf8d51c668e99  bin/forge-ci\n",
}

const finalCalls = `base-image-lifecycle build-cargo build-cli build-go build-gradle-android build-gradle-app build-maven build-npm build-xcode-ios canonical-cli-bootstrap generate-changelog lint-megalinter lint-nanolinter lint-swift promote-stage publish-apple-appstore publish-container publish-google-play publish-maven-central publish-maven-github publish-snapshot-npm pullrequest-orchestrator pullrequest-quality-stage release-build-stage release-create-github release-images-build release-images-promote release-images-sign release-orchestrator release-prepare-stage release-publish-stage release-snapshot-build-stage release-snapshot-orchestrator release-snapshot-publish-stage resolve-forge-ci-bootstrap sbom-cargo sbom-go security-openssf-scorecard slsa-attestor snapshot-images validate-release-prerequisites version-bump`

// Event admission follows the reviewed inert blob staging helper. The final
// runtime map updates PR path filters and the manual input description; its
// branch-only push and published-release triggers remain explicitly bound.
var finalEvents = map[string]string{
	"release-binary":         "834c9c88cff228002d0f45fb06b2f905b33bce7a60c62b513a6242989a8710f0",
	"self-pullrequest":       "4e0b36505d41a168c47dfafe74c25cae80f02b573724872af5b49db126e48640",
	"self-release":           "946b407e7cbc650e6f47232d1abfd3b2cf4dc9545ce97242be588c5b7767df5a",
	"self-runtime-container": "f140473091c7e905ac0269525d2107cde0ef00781bafc195d6781e581aeb03d8",
}

func finalEvent(path string, body []byte) error {
	file, err := parser.ParseBytes(body, 0)
	if err != nil || len(file.Docs) != 1 {
		return errFinalWorkflowYAML
	}

	p, err := yaml.PathString("$.on")
	if err != nil {
		return err
	}

	on, err := p.FilterFile(file)
	if err != nil || on == nil {
		return errFinalWorkflowEventsMissing
	}

	for _, tok := range lexer.Tokenize(on.String()) {
		if slices.Contains([]token.Type{token.AnchorType, token.AliasType, token.TagType, token.MergeKeyType, token.DocumentHeaderType, token.DocumentEndType}, tok.Type) {
			return errFinalWorkflowEventsAmbiguous
		}
	}

	var document struct {
		On map[string]any `yaml:"on"`
	}
	if err := yaml.Unmarshal(body, &document); err != nil || len(document.On) == 0 {
		return errFinalWorkflowEventsInvalid
	}

	return finalEventMap(path, document.On)
}

func finalEventMap(path string, events map[string]any) error {
	name := strings.TrimSuffix(filepath.Base(path), ".yml")
	if path != ".github/workflows/"+name+".yml" {
		return errFinalWorkflowPath
	}

	if want, ok := finalEvents[name]; ok {
		encoded, err := json.Marshal(events)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(encoded)) != want {
			return fmt.Errorf("%w: digest=%x", errFinalWorkflowEventsChanged, sha256.Sum256(encoded))
		}

		return nil
	}

	for known := range strings.FieldsSeq(finalCalls) {
		if name != known {
			continue
		}

		return finalCallEvent(events)
	}

	return errFinalWorkflowUnknown
}

func finalCallEvent(events map[string]any) error {
	value, ok := events["workflow_call"]

	fields, mapping := value.(map[string]any)
	if !ok || len(events) != 1 || (value != nil && !mapping) {
		return errFinalWorkflowCallOnly
	}

	for key := range fields {
		if key != "inputs" && key != "secrets" && key != "outputs" {
			return errFinalWorkflowCallField
		}
	}

	return nil
}

func finalGit(ctx context.Context, root string, args ...string) (string, error) {
	// #nosec G204 G702 -- Fixed git executable, discrete arguments, no shell. Callers select inspection or exact-object staging verbs.
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "-C", root}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", gitNoSystemConfig, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_NO_LAZY_FETCH=1", "GIT_AUTHOR_NAME=Forge CI inert fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Forge CI inert fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid", "GIT_AUTHOR_DATE=2020-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2020-01-01T00:00:00Z"}

	body, err := cmd.Output()
	if err != nil {
		return "", errFinalGitObjects
	}

	return string(body), nil
}

func finalSource(ctx context.Context, root string) error {
	if !filepath.IsAbs(root) {
		return errFinalSourceRoot
	}

	head, err := finalGit(ctx, root, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(head) != FinalGitHubCommit {
		return errFinalSourceCommit
	}

	status, err := finalGit(ctx, root, "status", "--porcelain", "--untracked-files=all")
	if err != nil || status != "" {
		return errFinalSourceClean
	}

	for path, want := range finalPins {
		got, err := finalGit(ctx, root, "show", FinalGitHubCommit+":"+path)
		if err != nil || got != want {
			return errFinalSourceChecksum
		}
	}

	return finalSourceWorkflows(ctx, root)
}

func finalSourceWorkflows(ctx context.Context, root string) error {
	entries, err := finalGit(ctx, root, "ls-tree", "-r", FinalGitHubCommit, "--", ".github/workflows")
	if err != nil {
		return err
	}

	seen := map[string]bool{}

	for line := range strings.SplitSeq(strings.TrimSpace(entries), "\n") {
		metadata, path, ok := strings.Cut(line, "\t")
		if !ok || !strings.HasPrefix(metadata, "100644 blob ") || seen[path] {
			return errFinalWorkflowInventory
		}

		body, err := finalGit(ctx, root, "show", FinalGitHubCommit+":"+path)
		if err != nil {
			return err
		}

		if err := finalEvent(path, []byte(body)); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}

		seen[path] = true
	}

	if len(seen) != 46 || !seen[finalWorkflow] {
		return errFinalWorkflowCount
	}

	return nil
}

func finalSHA(value string) bool {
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

func finalPushArgs(root, remote, sha, ref string) ([]string, error) {
	if !finalSHA(sha) || ((sha != FinalGitHubCommit || ref != "refs/tags/"+finalTag) && (sha == FinalGitHubCommit || ref != "refs/heads/"+finalBranch)) {
		return nil, errFinalPushBoundary
	}

	return []string{"--no-replace-objects", "-C", root, "-c", "push.followTags=false", "push", "--no-follow-tags", "--no-mirror", "--", remote, sha + ":" + ref}, nil
}
