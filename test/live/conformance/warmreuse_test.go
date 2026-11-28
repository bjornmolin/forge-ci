// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diggsweden/forge-ci/internal/adapters/cosign"
	"github.com/diggsweden/forge-ci/internal/app/baseimages"
	"github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
	"github.com/google/go-containerregistry/pkg/name"
)

// admitRequiredWarmReuse runs under run-live-tests.sh's normal account lock,
// before Admitted (including preflight) and before any provider mutation. A
// campaign requires a selected cold handoff; standalone required-warm tests
// retain their operator-owned contract semantics but also authenticate early.
func admitRequiredWarmReuse(t *testing.T, target livetest.Target, repo, consumer string, lifetime *livetest.BaseReuseLifetime) {
	t.Helper()

	file := os.Getenv(livetest.RequireWarmReuseEnv)
	if file == "" {
		if os.Getenv(livetest.WarmHandoffEnv) != "" {
			t.Fatal("warm handoff requires required-warm selection")
		}

		return
	}

	f, err := os.Open(file)
	if err != nil {
		t.Fatal("required warm receipt unavailable")
	}

	body, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))

	closeErr := f.Close()
	if err != nil || closeErr != nil || len(body) > 1<<20 {
		t.Fatal("required warm receipt unreadable or exceeds budget")
	}

	var contract livetest.WarmReuseContract
	decodeWarmReceipt(t, bytes.NewReader(body), &contract)

	host, err := livetest.RegistryHost(target)
	if err != nil {
		t.Fatal(err)
	}

	if contract.Repository != strings.ToLower(host+"/"+livetest.RepoSlug(target, repo)+"-base") || contract.Source != target.BaseURL()+"/"+livetest.RepoSlug(target, repo) {
		t.Fatal("warm receipt belongs to another repository")
	}

	signing, _, err := livetest.LabSigningKeyDir(os.Getenv, target.CAFile)
	if err != nil || signing == "" {
		t.Fatal("warm requires existing lab signing identity")
	}

	if err := livetest.CheckLabSigningKey(signing); err != nil {
		t.Fatal(err)
	}

	publicKey := filepath.Join(signing, "lab-cosign.pub")
	if _, err := os.Stat(publicKey); err != nil {
		t.Fatal("warm signing public key unavailable")
	}

	verifier := &cosign.Adapter{Bin: livetest.HostTool(t, "cosign"), AuthFile: livetest.RegistryAuthFile(t, target, t.TempDir()), Env: livetest.ToolEnvironment(t, target, nil), Transparency: release.TransparencyNone}
	resolve := func(ctx context.Context, ref string) (string, error) {
		return livetest.ResolveBaseLifetimeDigest(ctx, target, repo+"-base", ref)
	}
	authenticate := func(ctx context.Context, expected livetest.WarmReuseContract) error {
		return livetest.AuthenticateWarmReuse(ctx, expected, publicKey, resolve, verifier)
	}

	ctx, cancel := context.WithTimeout(livetest.Context(t), 2*time.Minute)
	defer cancel()

	if lifetime != nil {
		envelope, err := livetest.ReadWarmEvidence(livetest.WarmEvidenceFile{Path: os.Getenv(livetest.WarmHandoffEnv), SHA256: os.Getenv("FORGE_CI_LIVE_WARM_HANDOFF_SHA256")}, 1<<20)
		if err != nil {
			t.Fatal(err)
		}

		runID, err := strconv.ParseInt(os.Getenv("FORGE_CI_LIVE_COLD_RUN_ID"), 10, 64)
		if err != nil {
			t.Fatal("warm requires independently selected cold run ID")
		}

		repositoryID, err := strconv.ParseInt(os.Getenv("FORGE_CI_LIVE_COLD_REPOSITORY_ID"), 10, 64)
		if err != nil {
			t.Fatal("warm requires independently selected cold repository ID")
		}

		selected := livetest.WarmCampaignIdentity{Campaign: os.Getenv("FORGE_CI_LIVE_COLD_CAMPAIGN"), Generation: livetest.WarmTargetGeneration(target), EngineCommit: livetest.WarmEngineCommit(t, target), ConsumerCommit: consumer, RunID: runID, RepositoryID: repositoryID, SourceSHA256: os.Getenv("FORGE_CI_LIVE_COLD_SOURCE_SHA256"), DependencySHA256: os.Getenv("FORGE_CI_LIVE_COLD_DEPENDENCY_SHA256")}
		if err := livetest.AdmitWarmCampaign(ctx, envelope, os.Getenv("FORGE_CI_LIVE_WARM_HANDOFF_SHA256"), selected, lifetime, body, contract, authenticate); err != nil {
			t.Fatal(err)
		}

		if err := livetest.RetainAcceptanceEvidence(t, "warm-cold-handoff.json", envelope); err != nil {
			t.Fatal(err)
		}
	} else {
		if os.Getenv(livetest.WarmHandoffEnv) != "" {
			t.Fatal("campaign handoff requires lifetime ownership")
		}

		if err := authenticate(ctx, contract); err != nil {
			t.Fatal(err)
		}
	}
	// Later pre-dispatch and post-run checks use exactly these admitted bytes,
	// even if the original operator file changes. No caller receipt is re-read.
	captured := filepath.Join(t.TempDir(), "required-warm.json")
	if err := os.WriteFile(captured, body, 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(livetest.RequireWarmReuseEnv, captured)

	if err := livetest.RetainAcceptanceEvidence(t, "warm-early-admitted.json", body); err != nil {
		t.Fatal(err)
	}
}

// This opt-in contract is independent of the run's artifact. Authenticate the
// already-existing bases before dispatch, then require the run's discovery
// output and job observations and authenticate the same bases after release.
func prepareRequiredWarmReuse(t *testing.T, target livetest.Target, repo string, keys releaseKeys) func(int64) {
	t.Helper()

	file := os.Getenv(livetest.RequireWarmReuseEnv)
	if file == "" {
		return func(int64) {}
	}

	if cold, err := livetest.ColdBase(os.Getenv); err != nil || cold {
		t.Fatal("required warm reuse conflicts with cold bases: ", err)
	}

	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	// Capture once: both authentications and the retained evidence must judge
	// the same operator input even if its original path changes during the run.
	body, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))

	closeErr := f.Close()
	if err != nil || closeErr != nil || len(body) > 1<<20 {
		t.Fatal("required warm reuse contract is unreadable or exceeds 1 MiB")
	}

	var contract livetest.WarmReuseContract
	decodeWarmReceipt(t, bytes.NewReader(body), &contract)
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	filename := "warm-reuse-contract-" + digest + ".json"
	bodyErr := livetest.RetainAcceptanceEvidence(t, filename, body)

	digestErr := livetest.RetainAcceptanceEvidence(t, filename+".sha256", []byte(digest+"  "+filename+"\n"))
	if bodyErr != nil || digestErr != nil {
		t.Fatal("required warm reuse contract evidence must be retained before dispatch")
	}

	if t.Failed() {
		t.Fatal("required warm reuse contract evidence must be retained before dispatch")
	}

	t.Logf("required warm reuse contract: sha256=%s evidence=%s", digest, filename)

	host, err := livetest.RegistryHost(target)
	if err != nil {
		t.Fatal(err)
	}

	repository := strings.ToLower(host + "/" + livetest.RepoSlug(target, repo) + "-base")
	if contract.Repository != repository {
		t.Fatal("required warm reuse is scoped to the trial's local base repository")
	}

	verifier := &cosign.Adapter{Bin: livetest.HostTool(t, "cosign"), AuthFile: livetest.RegistryAuthFile(t, target, t.TempDir()), Env: livetest.ToolEnvironment(t, target, nil), Transparency: release.TransparencyNone}
	resolve := func(ctx context.Context, ref string) (string, error) {
		tag, err := name.NewTag(ref)
		if err != nil || tag.Context().Name() != repository {
			return "", errors.New("warm base outside expected repository")
		}

		digest, found := livetest.ImageDigestContext(ctx, t, target, repo+"-base", tag.TagStr())
		if !found {
			return "", errors.New("required warm base is missing")
		}

		return digest, nil
	}
	authenticate := func() {
		ctx, cancel := context.WithTimeout(livetest.Context(t), 2*time.Minute)
		defer cancel()

		if err := livetest.AuthenticateWarmReuse(ctx, contract, keys.cosignPublicPath, resolve, verifier); err != nil {
			t.Fatal(err)
		}
	}
	authenticate()

	return func(runID int64) {
		var parents map[string]baseimages.BaseImageParent

		found := false

		for _, artifact := range livetest.RunArtifacts(t, target, repo, runID) {
			if artifact.Name != "warm-reuse" {
				continue
			}

			if found || artifact.Expired {
				t.Fatal("duplicate or expired warm-reuse discovery receipt")
			}

			found = true

			tree, err := livetest.ZIPTree(livetest.ArtifactZIP(t, target, repo, artifact.ID), 1<<20)
			if err != nil {
				t.Fatal(err)
			}

			if len(tree) != 1 || len(tree["parent-bases.json"]) == 0 {
				t.Fatal("warm-reuse artifact must contain parent-bases.json alone")
			}

			decodeWarmReceipt(t, bytes.NewReader(tree["parent-bases.json"]), &parents)

			if err := livetest.RetainAcceptanceEvidence(t, "warm-reuse-discovery.json", tree["parent-bases.json"]); err != nil {
				t.Fatal(err)
			}
		}

		for _, finding := range livetest.WarmReuseFindings(contract, livetest.RunJobs(t, target, repo, runID), parents) {
			t.Error(finding)
		}

		authenticate()

		if !t.Failed() {
			t.Logf("required warm reuse: %d expected bases authenticated before and after run %d; discovery receipt matched and declared mutation jobs did not execute", len(contract.Parents), runID)
		}
	}
}

func decodeWarmReceipt(t *testing.T, reader io.Reader, into any) {
	t.Helper()

	if err := livetest.DecodeWarmReceipt(reader, into); err != nil {
		t.Fatal("warm reuse JSON: ", err)
	}
}
