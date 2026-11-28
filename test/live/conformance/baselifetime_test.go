// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/diggsweden/forge-ci/internal/adapters/cosign"
	"github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

func readBaseLifetime(t *testing.T, target livetest.Target, repo, configured string) *livetest.BaseReuseLifetime {
	t.Helper()

	file := os.Getenv(livetest.BaseReuseLifetimeEnv)
	if file == "" {
		return nil
	}

	if livetest.DemoName() != "" || os.Getenv("FORGE_CI_LIVE_KEEP_SCRATCH") != "" {
		t.Fatal("base lifetime requires ordinary disposable scratch cleanup")
	}

	body, err := os.ReadFile(file)
	if err != nil || len(body) > 1<<20 {
		t.Fatal("base lifetime contract unreadable or exceeds 1 MiB: ", err)
	}

	var lifetime livetest.BaseReuseLifetime
	decodeWarmReceipt(t, bytes.NewReader(body), &lifetime)

	if lifetime.Disposition == "cleanup" && (os.Getenv(livetest.RequireWarmReuseEnv) != "" || os.Getenv(livetest.ColdBaseEnv) == "true") {
		t.Fatal("cleanup-only campaign retirement conflicts with cold or required-warm execution")
	}

	host, err := livetest.RegistryHost(target)
	if err != nil {
		t.Fatal(err)
	}

	if err := lifetime.Validate(host, target.Owner, repo, configured, target.BaseURL()+"/"+livetest.RepoSlug(target, repo), livetest.BuildsBases, livetest.WarmReuseAcceptance); err != nil {
		t.Fatal(err)
	}

	livetest.RetainAcceptanceEvidence(t, "base-reuse-lifetime.json", body)

	if t.Failed() {
		t.Fatal("base lifetime ownership evidence must be retained before dispatch")
	}

	return &lifetime
}

// cleanup is an authorized exact-package retirement through the same guarded
// trial admission and lock, without dispatching a release or creating repos.
func retireBaseLifetime(t *testing.T, target livetest.Target, repo string, lifetime *livetest.BaseReuseLifetime) {
	t.Helper()

	ctx, cancel := context.WithTimeout(livetest.Context(t), time.Minute)
	defer cancel()

	if err := livetest.CleanupBaseCampaign(ctx, target, repo, true); err != nil {
		t.Fatal("campaign retirement: ", err)
	}

	receipt := fmt.Sprintf("FORGE_CI_LIVE_BASE_LIFETIME campaign=%s cleanup_owner=%s repository=%s producers-drained scratch-absent base-absent\n", lifetime.Campaign, lifetime.CleanupOwner, lifetime.Expected.Repository)
	livetest.RetainAcceptanceEvidence(t, "base-reuse-cleanup.txt", []byte(receipt))

	if t.Failed() {
		return
	}

	t.Log(receipt)
}

// One owner resets, creates-only, then tears down the campaign. No ordinary
// scratch deletion/sweep callbacks accompany these repositories. Keys and the
// restricted tool proxy outlive this callback because they were created first.
func prepareBaseLifetime(t *testing.T, target livetest.Target, repo string, keys releaseKeys, lifetime *livetest.BaseReuseLifetime, cold bool) func() {
	t.Helper()

	if lifetime == nil {
		return func() {}
	}

	verifier := &cosign.Adapter{Bin: livetest.HostTool(t, "cosign"), AuthFile: livetest.RegistryAuthFile(t, target, t.TempDir()), Env: livetest.ToolEnvironment(t, target, nil), Transparency: release.TransparencyNone}
	resolve := func(ctx context.Context, ref string) (string, error) {
		return livetest.ResolveBaseLifetimeDigest(ctx, target, repo+"-base", ref)
	}
	resetCtx, resetCancel := context.WithTimeout(livetest.Context(t), 3*time.Minute)
	err := livetest.CleanupBaseCampaign(resetCtx, target, repo, cold)

	resetCancel()

	if err != nil {
		t.Fatal("campaign reset refused: ", err)
	}

	t.Logf("base route: campaign=%s cold=%t; exact producers drained and scratch reset verified", lifetime.Campaign, cold)
	t.Cleanup(func() {
		retained, err := lifetime.Complete(context.Background(), keys.cosignPublicPath, resolve, verifier, func(ctx context.Context) error {
			cleanupErr := livetest.CleanupBaseCampaign(ctx, target, repo, false)
			// Earlier auxiliary cleanup callbacks (for example the exact generic
			// engine upload) must not fail via t.Errorf and still get a receipt.
			if t.Failed() {
				cleanupErr = errors.Join(cleanupErr, errors.New("release or auxiliary cleanup failed"))
			}

			return cleanupErr
		}, func(ctx context.Context) error { return livetest.CleanupBaseCampaign(ctx, target, repo, true) })
		if err != nil {
			t.Errorf("base lifetime cleanup/authentication failed (campaign %s, owner %s): %v", lifetime.Campaign, lifetime.CleanupOwner, err)

			return
		}

		status := "absent"

		if retained != nil {
			body, err := json.MarshalIndent(retained, "", "  ")
			if err != nil {
				t.Error(err)

				return
			}

			livetest.RetainAcceptanceEvidence(t, "base-reuse-retained.json", body)

			if t.Failed() {
				return
			}

			status = "authenticated-retained"
		}

		receipt := fmt.Sprintf("FORGE_CI_LIVE_BASE_LIFETIME campaign=%s cleanup_owner=%s cleanup_by=%s repository=%s producers-drained scratch-absent %s\n", lifetime.Campaign, lifetime.CleanupOwner, lifetime.CleanupBy.Format(time.RFC3339), lifetime.Expected.Repository, status)
		livetest.RetainAcceptanceEvidence(t, "base-reuse-cleanup.txt", []byte(receipt))

		if t.Failed() {
			return
		}

		t.Log(receipt)
	})

	return func() {
		if t.Failed() {
			return
		}

		ctx, cancel := context.WithTimeout(livetest.Context(t), 2*time.Minute)
		defer cancel()

		if err := lifetime.Capture(ctx, keys.cosignPublicPath, resolve, verifier); err != nil {
			t.Fatal("capture bases before teardown: ", err)
		}
	}
}
