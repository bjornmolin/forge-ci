// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/go-github/v91/github"
	"gopkg.in/yaml.v3"
)

const (
	workflowFieldWith       = "with"
	workflowFieldRepository = "repository"
	workflowFieldRef        = "ref"
	workflowFieldRunsOn     = "runs-on"
	workflowFieldTimeout    = "timeout-minutes"
	workflowFieldInputs     = "inputs"
	workflowFieldType       = "type"
	workflowFieldRequired   = "required"
	workflowFieldJobs       = "jobs"
	workflowReadPermission  = "read"
	workflowRuntimeProfile  = "runtime"
	workflowFieldDigest     = "digest"
	recoveryPrepareJob      = "prepare"
	recoverySignJob         = "sign"
	recoveryPromoteJob      = "promote"
	recoveryPublishJob      = "publish"
	recoveryValidateStep    = "Validate exact checkpoint"
	recoverySignStep        = "Sign and attest admitted fixture digests"
	cosignTransparencyEnv   = "FORGE_CI_COSIGN_TRANSPARENCY"
	runCompleted            = "completed"
)

var (
	errRecoveryPostWrite = errors.New("missing or foreign post-command receipt")
	errRecoveryIdentity  = errors.New("invalid owned recovery identity")
	errRecoveryChanged   = errors.New("refuse changed recovery run/job identity")
)

// Deliberately a primitive fixture: every attempt consumes the approved image
// via the existing checksum verifier, never an invented canonical producer.
func githubRecoveryWorkflow(engine, commit, image, repository string, rollback bool) ([]byte, error) {
	checkout := func(repo, ref, path string) map[string]any {
		return map[string]any{fieldUses: "actions/checkout@df4cb1c069e1874edd31b4311f1884172cec0e10", workflowFieldWith: map[string]any{workflowFieldRepository: repo, workflowFieldRef: ref, fieldPath: path, "persist-credentials": false}}
	}
	bootstrap := func() []any {
		return []any{checkout(engine, commit, "_forge_ci_bootstrap"), map[string]any{
			fieldUses: "./_forge_ci_bootstrap/.github/actions/consume-canonical-cli", workflowFieldWith: map[string]any{"source": settingImage, "tool-profile": workflowRuntimeProfile},
		}, map[string]any{fieldRun: "forge-ci validate event-context"}}
	}
	download := func(name, path string, original bool) map[string]any {
		with := map[string]any{fieldName: name, fieldPath: path}
		if original {
			with["run-id"] = "${{ inputs.original-run }}"
			with["github-token"] = "${{ github.token }}"
		}

		return map[string]any{fieldUses: "actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c", workflowFieldWith: with}
	}
	upload := func(name, path string) map[string]any {
		return map[string]any{fieldName: "Retain " + name, fieldUses: "actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a", "if": "${{ always() }}", workflowFieldWith: map[string]any{fieldName: name, fieldPath: path, "if-no-files-found": "error", "retention-days": 1}}
	}
	job := func(steps []any, write bool) map[string]any {
		permissions := map[string]string{"contents": workflowReadPermission, "actions": workflowReadPermission}
		if write {
			permissions["packages"] = "write"
		}

		return map[string]any{workflowFieldRunsOn: "ubuntu-26.04", workflowFieldTimeout: 15, "container": map[string]string{settingImage: image}, "permissions": permissions, "steps": steps}
	}
	validate := map[string]any{fieldName: recoveryValidateStep, fieldEnv: map[string]string{"DIGEST": "${{ needs.prepare.outputs.digest }}"}, fieldRun: "forge-ci release validate-dist --dist-dir downloaded --manifest-root . --expected-digest \"$DIGEST\" --stage-dir evidence"}
	// No --registry: on GitHub, GHCR is not the forge's own registry (that flag
	// is GitLab's $CI_REGISTRY), so rollback deletes through the GHCR Packages
	// API with the registry token, as release-images-promote.yml does.
	mutation := func(verb string) map[string]any {
		script := `forge-ci container release-images ` + verb + ` --dist-dir evidence --ledger evidence/release-images.json --tag v0.0.2 --stage qa --expected-image-repository "$IMAGE_REPOSITORY" --server-url "$GITHUB_SERVER_URL" --repository "$GITHUB_REPOSITORY" --registry-username "$REGISTRY_USER" --journal state/image-promotions.jsonl`
		if verb == recoveryPromoteJob {
			script += `
jq -n --arg run "$GITHUB_RUN_ID" --arg attempt "$GITHUB_RUN_ATTEMPT" --arg source "$GITHUB_SHA" '{run:$run,attempt:$attempt,source:$source,command:"promotion-returned-success"}' > state/post-write.json
if [[ $GITHUB_RUN_ATTEMPT == 1 ]]; then echo 'fixture: promotion returned successfully; injected post-write failure'; exit 42; fi`
		}

		return map[string]any{fieldName: verb, fieldRun: script, fieldEnv: map[string]string{"REGISTRY_PASSWORD": "${{ secrets.FIXTURE_REGISTRY_TOKEN }}", "REGISTRY_USER": "${{ vars.FIXTURE_REGISTRY_USER }}"}} // #nosec G101 -- These are native secret references, not credential values.
	}
	jobs := map[string]any{}

	dispatch := map[string]any{workflowFieldInputs: map[string]any{"mismatch": map[string]any{workflowFieldType: "boolean", resourceDefaultMode: false}}}
	if rollback {
		dispatch = map[string]any{workflowFieldInputs: map[string]any{"original-run": map[string]any{workflowFieldType: "string", workflowFieldRequired: true}, "checkpoint-digest": map[string]any{workflowFieldType: "string", workflowFieldRequired: true}}}
		validate[fieldEnv] = map[string]string{"DIGEST": "${{ inputs.checkpoint-digest }}"}
		steps := append(bootstrap(), download("checkpoint", "downloaded", true), validate, download("recovery-1", "state", true), mutation("rollback"), upload("rollback", "state"))
		jobs["rollback"] = job(steps, true)
	} else {
		steps := append(bootstrap(), checkout("${{ github.repository }}", "${{ github.sha }}", "fixture"), map[string]any{"id": workflowFieldDigest, fieldRun: "digest=$(forge-ci release dist-digest --dist-dir fixture/checkpoint --manifest-root .)\nprintf 'digest=%s\\n' \"$digest\" >>\"$GITHUB_OUTPUT\""}, upload("checkpoint", "fixture/checkpoint/"))
		prepare := job(steps, false)
		prepare["outputs"] = map[string]string{workflowFieldDigest: "${{ steps.digest.outputs.digest }}"}
		jobs[recoveryPrepareJob] = prepare

		steps = append(bootstrap(), download("checkpoint", "downloaded", false), map[string]any{"if": "${{ inputs.mismatch }}", fieldRun: `printf '%s\n' '{"fixture":"foreign","image":"b"}' > downloaded/provenance-b.json`}, validate)
		// Only the signer sees the key. The promotion and rollback jobs get only
		// registry authority, and the prepare job gets neither.
		// #nosec G101 -- GitHub secret expressions are resolved by the runner; no key or password is embedded.
		steps = append(steps, map[string]any{fieldName: recoverySignStep, fieldEnv: map[string]string{"COSIGN_KEY": "${{ secrets.FIXTURE_COSIGN_KEY }}", "COSIGN_PASSWORD": "${{ secrets.FIXTURE_COSIGN_PASSWORD }}", cosignTransparencyEnv: cosignTransparencyNone, "REGISTRY_PASSWORD": "${{ secrets.FIXTURE_REGISTRY_TOKEN }}", "REGISTRY_USER": "${{ vars.FIXTURE_REGISTRY_USER }}"}, fieldRun: `export DOCKER_CONFIG="$RUNNER_TEMP/recovery-registry"
mkdir -m 0700 "$DOCKER_CONFIG"
printf '%s' "$REGISTRY_PASSWORD" | cosign login ghcr.io --username "$REGISTRY_USER" --password-stdin
# The documents forge-ci's cosign adapter signs with when no log is kept.
cosign signing-config create --no-default-rekor --no-default-fulcio --no-default-oidc --no-default-tsa --out "$DOCKER_CONFIG/signing-config.json"
cosign trusted-root create --out "$DOCKER_CONFIG/trusted-root.json"
for suffix in a b; do
  ref=$(jq -er --arg role "$suffix" '.[] | select(.role == $role) | .ref' evidence/release-images.json)
  cosign sign --yes --signing-config "$DOCKER_CONFIG/signing-config.json" --trusted-root "$DOCKER_CONFIG/trusted-root.json" --key env://COSIGN_KEY "$ref"
  forge-ci container attest --method kms --key env://COSIGN_KEY --type https://example.invalid/primitive/v1 --predicate "evidence/provenance-$suffix.json" "$ref"
done`})
		sign := job(steps, true)
		sign["needs"] = []string{recoveryPrepareJob}
		jobs[recoverySignJob] = sign

		steps = append(bootstrap(), download("checkpoint", "downloaded", false), validate)
		restore := download("recovery-1", "state", false)
		restore["if"] = "${{ github.run_attempt > 1 }}"
		steps = append(steps, restore, mutation(recoveryPromoteJob), upload("recovery-${{ github.run_attempt }}", "state/"))
		promote := job(steps, true)
		promote["needs"] = []string{recoveryPrepareJob, recoverySignJob}
		jobs[recoveryPromoteJob] = promote
		publish := job([]any{map[string]any{fieldRun: "echo 'primitive downstream witness; no product release publication'"}}, false)
		publish["needs"] = []string{recoveryPromoteJob}
		jobs[recoveryPublishJob] = publish
	}

	return yaml.Marshal(map[string]any{fieldName: "Primitive hosted recovery", "on": map[string]any{EventWorkflowDispatch: dispatch}, "permissions": map[string]string{"contents": workflowReadPermission}, "defaults": map[string]any{fieldRun: map[string]string{"shell": "bash -euo pipefail {0}"}}, fieldEnv: map[string]string{"ENGINE_REPOSITORY": engine, "ENGINE_COMMIT": commit, "ENGINE_ORIGIN": "https://github.com/" + engine, "RUNTIME_IMAGE": image, "IMAGE_REPOSITORY": repository}, workflowFieldJobs: jobs})
}

func githubRecoveryPostWrite(body []byte, run, attempt, source string) error {
	var receipt struct {
		Run     string `json:"run"`
		Attempt string `json:"attempt"`
		Source  string `json:"source"`
		Command string `json:"command"`
	}
	if len(body) > 4096 || json.Unmarshal(body, &receipt) != nil || receipt.Run != run || receipt.Attempt != attempt || receipt.Source != source || receipt.Command != "promotion-returned-success" {
		return errRecoveryPostWrite
	}

	return nil
}

// Re-read exact native identity immediately before the single mutation. Caller
// polls the incremented attempt; neither a run-wide retry nor a new dispatch is
// an acceptable substitute for this endpoint.
func githubRecoveryRetry(ctx context.Context, api *github.Client, owner, prefix, repo, source string, runID, jobID int64) error {
	_, sourceErr := hex.DecodeString(source)
	if runID <= 0 || jobID <= 0 || len(source) != 40 || sourceErr != nil || source != strings.ToLower(source) || owner == "" || prefix == "" || !strings.HasPrefix(repo, prefix) || repo == prefix || strings.ContainsAny(repo, "/\\") {
		return errRecoveryIdentity
	}

	run, _, err := api.Actions.GetWorkflowRunByID(ctx, owner, repo, runID)
	if err != nil {
		return err
	}

	job, _, err := api.Actions.GetWorkflowJobByID(ctx, owner, repo, jobID)
	if err != nil {
		return err
	}

	if !githubRecoveryRunIdentity(run, owner+"/"+repo, source, runID) || !githubRecoveryJobIdentity(job, source, runID, jobID) {
		return errRecoveryChanged
	}

	_, err = api.Actions.RerunJobByID(ctx, owner, repo, jobID)

	return err
}

func githubRecoveryRunIdentity(run *github.WorkflowRun, repository, source string, runID int64) bool {
	return run.GetRepository().GetFullName() == repository && run.GetID() == runID && run.GetHeadSHA() == source && run.GetRunAttempt() == 1 && run.GetStatus() == runCompleted && run.GetConclusion() == runFailure && run.GetEvent() == EventWorkflowDispatch
}

func githubRecoveryJobIdentity(job *github.WorkflowJob, source string, runID, jobID int64) bool {
	return job.GetID() == jobID && job.GetRunID() == runID && job.GetHeadSHA() == source && job.GetRunAttempt() == 1 && job.GetName() == recoveryPromoteJob && job.GetStatus() == runCompleted && job.GetConclusion() == runFailure
}
