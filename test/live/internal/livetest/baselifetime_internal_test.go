// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"codefloe.com/itiquette/forge-lab-contract/labclient/labclienttest"
	"codefloe.com/itiquette/forge-lab-contract/labcontract"
	"github.com/diggsweden/forge-ci/internal/app/baseimages"
)

func baseLifetimeFixture() BaseReuseLifetime {
	return BaseReuseLifetime{Campaign: "cold-warm-1", CleanupOwner: "operator", CleanupBy: time.Now().Add(time.Hour), Disposition: "retain", Expected: WarmReuseContract{
		Repository: "registry.invalid/owner/fci-consumer-trial-base", Source: "https://forge.invalid/owner/fci-consumer-trial", Workflow: "release.yml",
		Inputs:        []baseimages.BaseInput{{Flavor: "base", BaseInputID: strings.Repeat("a", 64)}},
		DiscoveryJobs: []string{"discovery"}, MutationJobs: baseMutationJobs(),
	}}
}

// Exercise the actual delegated cleanup, not a bool claiming teardown worked.
// The server models ordinary package and both repository lifetimes; receipt
// eligibility is the real Complete result used by the conformance writer.
func TestBaseLifetimeRealCleanupGatesReceipt(t *testing.T) {
	for _, mode := range []string{"retained", "sweep failure", "repository failure", "repository readback404", "package404"} {
		t.Run(mode, func(t *testing.T) {
			remaining := map[string]bool{"ft-consumer": true, "ft-consumer-layer": true}
			ordinary, deletedRepo := true, false
			server := labclienttest.NewServer(t, labcontract.Forgejo, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")

				path := request.URL.Path
				switch {
				case request.Method == http.MethodGet && path == "/api/v1/packages/fixture-user":
					if mode == "package404" {
						writer.WriteHeader(http.StatusNotFound)

						return
					}

					pkgs := make([]map[string]any, 0, 4)
					for id, version := range []string{"root", "root.sig", "root.att"} {
						pkgs = append(pkgs, map[string]any{"id": id + 1, "owner": map[string]any{"id": 1, "login": "fixture-user"}, "type": "container", "name": "ft-consumer-base", "version": version})
					}

					if ordinary {
						pkgs = append(pkgs, map[string]any{"type": "container", "name": "ft-consumer", "version": "release"})
					}

					_ = json.NewEncoder(writer).Encode(pkgs)
				case request.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/packages/fixture-user/container/ft-consumer-base/") && strings.HasSuffix(path, "/files"):
					_ = json.NewEncoder(writer).Encode([]map[string]any{{"id": 1, "name": "manifest.json", "sha256": strings.Repeat("a", 64)}})
				case request.Method == http.MethodGet && path == "/api/v1/user/repos":
					if mode == "repository readback404" && deletedRepo {
						writer.WriteHeader(http.StatusNotFound)

						return
					}

					repos := []map[string]any{}
					for repo := range remaining {
						repos = append(repos, map[string]any{"name": repo, "owner": map[string]string{"login": "fixture-user"}})
					}

					_ = json.NewEncoder(writer).Encode(repos)
				case request.Method == http.MethodGet && strings.HasSuffix(path, "/actions/runs"):
					_, _ = writer.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
				case request.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/repos/fixture-user/"):
					name := strings.TrimPrefix(path, "/api/v1/repos/fixture-user/")
					if !remaining[name] {
						writer.WriteHeader(http.StatusNotFound)

						return
					}

					id := 1
					if name == "ft-consumer-layer" {
						id = 2
					}

					_ = json.NewEncoder(writer).Encode(map[string]any{"id": id, "name": name, "full_name": "fixture-user/" + name, "owner": map[string]any{"id": 1, "login": "fixture-user"}, "has_actions": true})
				case request.Method == http.MethodDelete && path == "/api/v1/packages/fixture-user/container/ft-consumer/release":
					if mode == "sweep failure" {
						writer.WriteHeader(http.StatusForbidden)

						return
					}

					ordinary = false

					writer.WriteHeader(http.StatusNoContent)
				case request.Method == http.MethodDelete && strings.HasPrefix(path, "/api/v1/repos/fixture-user/"):
					if mode == "repository failure" {
						writer.WriteHeader(http.StatusForbidden)

						return
					}

					delete(remaining, strings.TrimPrefix(path, "/api/v1/repos/fixture-user/"))

					deletedRepo = true

					writer.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request %s %s", request.Method, path)
					writer.WriteHeader(http.StatusNotFound)
				}
			}), labclienttest.WithCredential("fixture-user", "fake-token"))

			repos, err := server.Client(t).Repositories("ft-")
			if err != nil {
				t.Fatal(err)
			}

			l := baseLifetimeFixture()
			digest := "sha256:" + strings.Repeat("b", 64)
			l.Expected.Parents = map[string]baseimages.BaseImageParent{"base": {Ref: l.Expected.Repository + "@" + digest, InputID: l.Expected.Inputs[0].BaseInputID}}
			l.observed = &l.Expected
			verifier := &warmEvidence{contract: l.Expected}

			retained, err := l.Complete(t.Context(), "key.pem", func(context.Context, string) (string, error) { return digest, nil }, verifier,
				func(ctx context.Context) error { return repos.CleanupBaseCampaign(ctx, "ft-consumer", false) },
				func(context.Context) error {
					t.Fatal("retirement after refused teardown")

					return nil
				})
			if (retained != nil) != (mode == "retained") || (err == nil) != (mode == "retained") {
				t.Fatalf("retained=%v error=%v", retained, err)
			}

			if mode != "retained" && verifier.checks != 0 {
				t.Fatal("authentication overrode teardown failure")
			}

			if mode == "retained" && (len(remaining) != 0 || ordinary || verifier.checks != 3) {
				t.Fatal("retained without complete teardown and authentication")
			}
		})
	}
}

func TestBaseLifetimeMustBeSupportedByScenario(t *testing.T) {
	t.Setenv(BaseReuseLifetimeEnv, "/inert/campaign.json")
	t.Setenv(ColdBaseEnv, "")
	t.Setenv(RequireWarmReuseEnv, "")
	t.Setenv(livePreflightEnv, "")

	for _, options := range [][]ScenarioOption{nil, {BuildsBases}, {WarmReuseAcceptance}, {BuildsBases, WarmReuseAcceptance}} {
		tb := &namedTB{}
		RegisterLiveScenario(tb, options...)

		if (tb.fatal == "") != (len(options) == 2) {
			t.Fatalf("options=%v error=%s", options, tb.fatal)
		}
	}
}

func TestBaseLifetimeExactOwnership(t *testing.T) {
	for _, mode := range []string{"valid", "no scenario", "no owner", "expired", "wrong namespace", "wrong repo", "wrong host", "wrong configured", "wrong source", "unknown disposition"} {
		t.Run(mode, func(t *testing.T) {
			lifetime := baseLifetimeFixture()
			configured := lifetime.Expected.Repository
			options := []ScenarioOption{BuildsBases, WarmReuseAcceptance}

			switch mode {
			case "no scenario":
				options = nil
			case "no owner":
				lifetime.CleanupOwner = ""
			case "expired":
				lifetime.CleanupBy = time.Now().Add(-time.Hour)
			case "wrong namespace":
				lifetime.Expected.Repository = "registry.invalid/other/fci-consumer-trial-base"
			case "wrong repo":
				lifetime.Expected.Repository += "-other"
			case "wrong host":
				lifetime.Expected.Repository = "other.invalid/owner/fci-consumer-trial-base"
			case "wrong configured":
				configured += "-other"
			case "wrong source":
				lifetime.Expected.Source += "-other"
			case "unknown disposition":
				lifetime.Disposition = "forever"
			}

			err := lifetime.Validate("registry.invalid", "owner", "fci-consumer-trial", configured, "https://forge.invalid/owner/fci-consumer-trial", options...)
			if (err == nil) != (mode == "valid") {
				t.Fatalf("%s: %v", mode, err)
			}
		})
	}
}

func TestBaseLifetimeFreshPostCleanupAuthenticationAndRetirement(t *testing.T) {
	for _, mode := range []string{"retain", "finish", "expired", "no capture", "tag deleted", "digest replaced", "signature deleted", "retirement failed"} {
		t.Run(mode, func(t *testing.T) {
			lifetime := baseLifetimeFixture()
			digest := "sha256:" + strings.Repeat("b", 64)
			registry := map[string]string{lifetime.Expected.Repository + ":" + lifetime.Expected.Inputs[0].BaseInputID + "-base": digest}
			resolve := func(_ context.Context, ref string) (string, error) {
				if digest, ok := registry[ref]; ok {
					return digest, nil
				}

				return "", errors.New("missing tag")
			}
			verified := lifetime.Expected
			verified.Parents = map[string]baseimages.BaseImageParent{"base": {Ref: lifetime.Expected.Repository + "@" + digest, InputID: lifetime.Expected.Inputs[0].BaseInputID}}

			verifier := &warmEvidence{contract: verified}
			if mode != "no capture" {
				if err := lifetime.Capture(t.Context(), "key.pem", resolve, verifier); err != nil {
					t.Fatal(err)
				}
			}

			verifier.checks = 0

			switch mode {
			case "expired":
				lifetime.CleanupBy = time.Now().Add(-time.Hour)
			case "finish", "retirement failed":
				lifetime.Disposition = "finish"
			case "tag deleted":
				clear(registry)
			case "digest replaced":
				for ref := range registry {
					registry[ref] = "sha256:" + strings.Repeat("c", 64)
				}
			case "signature deleted":
				verifier.failure = errors.New("signature missing")
			}

			removed := 0
			retained, err := lifetime.Complete(t.Context(), "key.pem", resolve, verifier, func(context.Context) error { return nil }, func(context.Context) error {
				removed++

				if mode == "retirement failed" {
					return errors.New("delete failed")
				}

				clear(registry)

				return nil
			})

			wantErr := mode == "no capture" || mode == "expired" || mode == "tag deleted" || mode == "digest replaced" || mode == "signature deleted" || mode == "retirement failed"
			if (err != nil) != wantErr {
				t.Fatalf("%s: retained=%v err=%v", mode, retained, err)
			}

			if (retained != nil) != (mode == "retain") {
				t.Fatal("incorrect retention receipt")
			}

			if mode == "retain" && (verifier.checks != 3 || removed != 0) {
				t.Fatal("retention lacks fresh signature, SBOM and lineage verification")
			}

			if (mode == "expired" || mode == "finish" || mode == "no capture" || mode == "retirement failed") && removed != 1 {
				t.Fatal("campaign retirement not attempted")
			}
		})
	}
}

func TestBaseLifetimeTeardownFailurePreventsRetainedReceipt(t *testing.T) {
	for _, failure := range []string{"sweep", "consumer delete", "layer delete", "inventory 404", "linked base", "auxiliary t.Errorf"} {
		t.Run(failure, func(t *testing.T) {
			l := baseLifetimeFixture()
			// An earlier successful capture cannot override a failed teardown.
			l.observed = &l.Expected
			cause := errors.New(failure)

			retained, err := l.Complete(t.Context(), "unused", func(context.Context, string) (string, error) {
				t.Fatal("authentication after failed teardown")

				return "", nil
			}, nil, func(context.Context) error { return cause }, func(context.Context) error {
				t.Fatal("independent deletion after teardown refusal")

				return nil
			})
			if retained != nil || !errors.Is(err, cause) {
				t.Fatalf("retained=%v err=%v", retained, err)
			}
		})
	}
}

func TestBaseLifetimeRetirementOutlivesAuthenticationDeadline(t *testing.T) {
	l := baseLifetimeFixture()
	l.Disposition = "finish"
	id, digest := l.Expected.Inputs[0].BaseInputID, "sha256:"+strings.Repeat("b", 64)
	l.Expected.Parents = map[string]baseimages.BaseImageParent{"base": {Ref: l.Expected.Repository + "@" + digest, InputID: id}}
	l.observed = &l.Expected
	verifier := &warmEvidence{contract: l.Expected}

	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()

	retired := false

	retained, err := l.Complete(ctx, "key.pem", func(ctx context.Context, _ string) (string, error) { return "", ctx.Err() }, verifier,
		func(ctx context.Context) error {
			if ctx.Err() != nil {
				t.Fatal("teardown inherited expired auth deadline")
			}

			return nil
		}, func(ctx context.Context) error {
			if ctx.Err() != nil {
				t.Fatal("retirement inherited expired auth deadline")
			}

			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("unbounded retirement")
			}

			retired = true

			return nil
		})
	if !retired || retained != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("retired=%t retained=%v err=%v", retired, retained, err)
	}
}
