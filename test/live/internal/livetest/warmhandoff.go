// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
)

// WarmHandoffEnv selects the independently pinned cold campaign handoff.
const WarmHandoffEnv = "FORGE_CI_LIVE_WARM_HANDOFF"

var (
	errWarmEvidenceIdentity    = errors.New("warm evidence requires absolute path and SHA256")
	errWarmEvidenceUnavailable = errors.New("warm evidence unavailable")
	errWarmEvidenceIntegrity   = errors.New("warm evidence size/hash mismatch")
	errWarmHandoffSelection    = errors.New("warm handoff was not independently selected")
	errWarmHandoffIdentity     = errors.New("warm handoff identity differs from selected cold campaign")
	errWarmHandoffLifetime     = errors.New("warm lifetime expectation differs from selected receipt")
	errWarmHandoffRun          = errors.New("warm handoff has no successful exact native run")
	errWarmHandoffReceipt      = errors.New("warm retained receipt substituted")
	errWarmHandoffRetained     = errors.New("warm retained receipt unavailable or substituted")
	errWarmHandoffVerdict      = errors.New("warm requires successful overall cold verdict from selected engine")
	errWarmHandoffRelease      = errors.New("warm handoff verdict is not the selected public cold release")
	errWarmHandoffLeaf         = errors.New("warm cold verdict has unsuccessful leaf")
	errWarmHandoffConsumer     = errors.New("warm cold verdict has no successful consumer release")
	errWarmHandoffReaders      = errors.New("warm requires authenticated base readers")
)

// WarmEvidenceFile identifies one bounded, hash-pinned external evidence file.
type WarmEvidenceFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// WarmCampaignIdentity is independently selected by the reviewed caller. The
// envelope must not select its own expected run, generation or source freeze.
type WarmCampaignIdentity struct {
	Campaign         string `json:"campaign"`
	Generation       string `json:"generation"`
	EngineCommit     string `json:"engine_commit"`
	ConsumerCommit   string `json:"consumer_commit"`
	SourceSHA256     string `json:"source_sha256"`
	DependencySHA256 string `json:"dependency_sha256"`
	RunID            int64  `json:"run_id"`
	RepositoryID     int64  `json:"repository_id"`
}

// WarmCampaignHandoff is an operator's hash-pinned association of actual cold
// evidence. It is not signed provenance. AuthenticateWarmReuse remains the
// authority for registry content, signatures, SBOM and parent lineage.
type WarmCampaignHandoff struct {
	Version        int                  `json:"version"`
	Identity       WarmCampaignIdentity `json:"identity"`
	NativeRun      WorkflowRun          `json:"native_run"`
	Repository     string               `json:"repository"`
	RepositoryID   int64                `json:"repository_id"`
	Verdict        WarmEvidenceFile     `json:"verdict"`
	NativeEvidence WarmEvidenceFile     `json:"native_evidence"`
	Retained       WarmEvidenceFile     `json:"retained"`
}

func warmSHA(body []byte) string { return fmt.Sprintf("%x", sha256.Sum256(body)) }

// ReadWarmEvidence bounds each read; no token, target or signing private key is
// passed here. JSON is limited to 1 MiB and retained native evidence to 16 MiB.
func ReadWarmEvidence(file WarmEvidenceFile, limit int64) ([]byte, error) {
	if !filepath.IsAbs(file.Path) || !validWarmSHA(file.SHA256) {
		return nil, errWarmEvidenceIdentity
	}

	f, err := os.Open(file.Path)
	if err != nil {
		return nil, errWarmEvidenceUnavailable
	}

	body, err := io.ReadAll(io.LimitReader(f, limit+1))

	closeErr := f.Close()
	if closeErr != nil {
		return nil, errWarmEvidenceUnavailable
	}

	if err != nil || int64(len(body)) > limit || warmSHA(body) != file.SHA256 {
		return nil, errWarmEvidenceIntegrity
	}

	return body, nil
}

func validWarmSHA(value string) bool {
	if len(value) != 64 {
		return false
	}

	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

// AdmitWarmCampaign is invoked before Admitted and before any reset, creation,
// push or teardown registration. A failure cannot schedule campaign retirement.
// The callback uses the existing authenticated reader/verifier; tests exercise
// this same boundary with inert verifiers and a continuation containing effects.
func AdmitWarmCampaign(ctx context.Context, envelope []byte, pinnedSHA string, selected WarmCampaignIdentity,
	lifetime *BaseReuseLifetime, receipt []byte, contract WarmReuseContract, authenticate func(context.Context, WarmReuseContract) error) error {
	if !validWarmSHA(pinnedSHA) || warmSHA(envelope) != pinnedSHA {
		return errWarmHandoffSelection
	}

	var handoff WarmCampaignHandoff
	if err := DecodeWarmReceipt(bytes.NewReader(envelope), &handoff); err != nil {
		return err
	}

	if err := validateWarmHandoffIdentity(handoff, selected); err != nil {
		return err
	}

	if err := validateWarmHandoffOwnership(handoff, selected, lifetime, contract); err != nil {
		return err
	}

	if handoff.Retained.SHA256 != warmSHA(receipt) {
		return errWarmHandoffReceipt
	}

	retained, err := ReadWarmEvidence(handoff.Retained, 1<<20)
	if err != nil || !bytes.Equal(retained, receipt) {
		return errWarmHandoffRetained
	}

	verdictBody, err := ReadWarmEvidence(handoff.Verdict, 1<<20)
	if err != nil {
		return err
	}

	var verdict LiveRunVerdict
	if err := DecodeWarmReceipt(bytes.NewReader(verdictBody), &verdict); err != nil {
		return err
	}

	if err := validateWarmColdVerdict(verdict, selected); err != nil {
		return err
	}

	if _, err := ReadWarmEvidence(handoff.NativeEvidence, 16<<20); err != nil {
		return err
	}

	if authenticate == nil {
		return errWarmHandoffReaders
	}

	return authenticate(ctx, contract)
}

func validateWarmHandoffIdentity(handoff WarmCampaignHandoff, selected WarmCampaignIdentity) error {
	if handoff.Version != 1 || handoff.Identity != selected || selected.RunID <= 0 || selected.Generation == "" || selected.EngineCommit == "" || selected.ConsumerCommit == "" || !validWarmSHA(selected.SourceSHA256) || !validWarmSHA(selected.DependencySHA256) {
		return errWarmHandoffIdentity
	}

	return nil
}

func validateWarmHandoffOwnership(handoff WarmCampaignHandoff, selected WarmCampaignIdentity, lifetime *BaseReuseLifetime, contract WarmReuseContract) error {
	if lifetime == nil || selected.Campaign == "" || lifetime.Campaign != selected.Campaign || lifetime.Disposition == "cleanup" || !reflect.DeepEqual(lifetime.Expected, contract) {
		return errWarmHandoffLifetime
	}

	if handoff.NativeRun.ID != selected.RunID || handoff.NativeRun.Status != runSuccess || handoff.Repository != contract.Source || handoff.RepositoryID <= 0 || handoff.RepositoryID != selected.RepositoryID {
		return errWarmHandoffRun
	}

	return nil
}

func validateWarmColdVerdict(verdict LiveRunVerdict, selected WarmCampaignIdentity) error {
	if verdict.Verdict != verdictPassed || verdict.ExitCode != 0 || len(verdict.Reruns) != 0 || len(verdict.Infrastructure) != 0 || verdict.Run.SourceCommit != selected.EngineCommit || verdict.Run.Provider != "forgejo" {
		return errWarmHandoffVerdict
	}

	if verdict.Run.Inputs["forge_ci_live_consumer_event"] != TrialRelease || verdict.Run.Inputs["forge_ci_live_consumer_visibility"] != "public" || verdict.Run.Inputs["forge_ci_live_require_warm_reuse"] != "" {
		return errWarmHandoffRelease
	}

	return validateWarmColdLeaves(verdict)
}

func validateWarmColdLeaves(verdict LiveRunVerdict) error {
	passed := false

	for _, test := range verdict.Tests {
		if test.Result != "pass" {
			return errWarmHandoffLeaf
		}

		if test.Name == "TestForgejoLayer_ConsumerTrial/public" && test.Package == "./test/live/conformance" {
			passed = true
		}
	}

	if !passed {
		return errWarmHandoffConsumer
	}

	return nil
}

// WarmTargetGeneration comes from the accepted contract, never the envelope.
func WarmTargetGeneration(target Target) string {
	if target.contract == nil {
		return ""
	}

	return target.contract.Generation.ID
}

// WarmEngineCommit reads the controller HEAD recorded in the overall verdict,
// rather than the parentless serving snapshot, using the local git collaborator.
func WarmEngineCommit(tb TB, target Target) string {
	tb.Helper()
	git := layerGit{target: target, env: ToolEnvironment(tb, target, nil)}

	commit, err := git.run(Context(tb), "", gitRevParse, "HEAD")
	if err != nil {
		tb.Fatalf("warm controller commit unavailable")
	}

	return commit
}
