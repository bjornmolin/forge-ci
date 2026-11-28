// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/diggsweden/forge-ci/internal/adapters/cosign"
	"github.com/diggsweden/forge-ci/internal/app/baseimages"
	"github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
	"github.com/google/go-containerregistry/pkg/name"
)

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
	livetest.RetainAcceptanceEvidence(t, filename, body)
	livetest.RetainAcceptanceEvidence(t, filename+".sha256", []byte(digest+"  "+filename+"\n"))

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

	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(into); err != nil {
		t.Fatal("warm reuse JSON: ", err)
	}

	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatal("warm reuse JSON has trailing data: ", err)
	}
}
