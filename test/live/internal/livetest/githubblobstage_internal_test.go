// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/google/go-github/v91/github"
)

func TestBlobStageLifetime(t *testing.T) {
	for _, mode := range []string{"success", "create-error-with-id", "create-unacknowledged", "stage-error", "consumer-error", "cancel", "cleanup-error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var events []string

			owned := blobStageRepository{Name: "fci-blob-engine-test", ID: 123}
			failure := errors.New("fixture failure")
			ops := blobStageOperations{
				create: func(context.Context) (blobStageRepository, error) {
					events = append(events, "create")

					if mode == "create-unacknowledged" {
						return blobStageRepository{}, failure
					}

					if mode == "create-error-with-id" {
						return owned, failure
					}

					return owned, nil
				},
				stage: func(context.Context, blobStageRepository) error {
					events = append(events, "stage")

					if mode == "stage-error" {
						return failure
					}

					return nil
				},
				remove: func(ctx context.Context, got blobStageRepository) error {
					if got != owned || ctx.Err() != nil {
						t.Fatal("cleanup lost identity or detached context")
					}

					if _, ok := ctx.Deadline(); !ok {
						t.Fatal("unbounded cleanup")
					}

					events = append(events, "delete-123")

					if mode == "cleanup-error" {
						return failure
					}

					return nil
				},
			}
			err := withBlobStage(ctx, ops, func(blobStageRepository) error {
				events = append(events, "consumer")
				defer func() { events = append(events, "consumer-cleanup") }()

				if mode == "cancel" {
					cancel()

					return ctx.Err()
				}

				if mode == "consumer-error" {
					return failure
				}

				return nil
			})
			want := []string{"create", "stage", "consumer", "consumer-cleanup", "delete-123"}

			switch mode {
			case "create-unacknowledged":
				want = []string{"create"}
			case "create-error-with-id":
				want = []string{"create", "delete-123"}
			case "stage-error":
				want = []string{"create", "stage", "delete-123"}
			}

			if !reflect.DeepEqual(events, want) || (err == nil) != (mode == "success") {
				t.Fatalf("%v %v", events, err)
			}
		})
	}
}

func TestBlobStagePreCancelledCreatesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := withBlobStage(ctx, blobStageOperations{}, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBlobStageSeedCommitPayloadProof(t *testing.T) {
	seed := "a2899ede22ef9a0371253c39658d27b2e966ddbd"

	for _, mode := range []string{"valid", "sha-missing", "sha-wrong", "tree-missing", "tree-null", "tree-array", "tree-sha-missing", "tree-sha-wrong", "parents-missing", "parents-null", "parents-nonempty", "http-404", "http-409", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			// Git commits schema: tree is an object containing sha, not the
			// tree endpoint's entry array. Root parents must be an explicit [].
			payload := map[string]any{"sha": seed, "tree": map[string]any{"sha": blobStageEmptyTree, "url": "https://example.invalid/tree"}, "parents": []any{}, "message": "PRIVATE-body-must-not-be-logged"}

			switch mode {
			case "sha-missing":
				delete(payload, "sha")
			case "sha-wrong":
				payload["sha"] = "PRIVATE-sha"
			case "tree-missing":
				delete(payload, "tree")
			case "tree-null":
				payload["tree"] = nil
			case "tree-array":
				payload["tree"] = []any{}
			case "tree-sha-missing":
				payload["tree"] = map[string]any{}
			case "tree-sha-wrong":
				payload["tree"] = map[string]any{"sha": "PRIVATE-tree"}
			case "parents-missing":
				delete(payload, "parents")
			case "parents-null":
				payload["parents"] = nil
			case "parents-nonempty":
				payload["parents"] = []any{map[string]string{"sha": "PRIVATE-parent"}}
			}

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.Method != http.MethodGet || request.URL.Path != "/repos/hanklankorg/fixture/git/commits/"+seed {
					t.Error("unexpected readback route")
				}

				switch mode {
				case "http-404":
					writer.WriteHeader(http.StatusNotFound)
				case "http-409":
					writer.WriteHeader(http.StatusConflict)
				case "malformed":
					_, _ = writer.Write([]byte("PRIVATE-invalid-json"))

					return
				}

				_ = json.NewEncoder(writer).Encode(payload)
			}))
			defer server.Close()

			client, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil))
			if err != nil {
				t.Fatal(err)
			}

			commit, response, readErr := client.Git.GetCommit(t.Context(), "hanklankorg", "fixture", seed)

			err = blobStageSeedReadback(commit, response, readErr, seed)
			if (err == nil) != (mode == "valid") {
				t.Fatalf("mode=%s err=%v", mode, err)
			}

			if err != nil {
				text := err.Error()
				if strings.Contains(text, "PRIVATE") || len(text) > 180 {
					t.Fatal("unbounded/private diagnostic")
				}

				want := "http=200"

				switch mode {
				case "http-404":
					want = "http=404"
				case "http-409":
					want = "http=409"
				case "tree-missing", "tree-null", "tree-sha-missing":
					want = "tree_sha=missing"
				case "tree-sha-wrong":
					want = "tree_sha=mismatch"
				case "parents-missing", "parents-null":
					want = "parents=missing"
				case "parents-nonempty":
					want = "parents=nonempty"
				case "malformed", "tree-array":
					want = "read_error=true"
				}

				if !strings.Contains(text, want) {
					t.Fatalf("%s: %s", want, text)
				}
			}
		})
	}

	if err := blobStageSeedReadback(nil, nil, errors.New("PRIVATE-transport"), seed); err == nil || !strings.Contains(err.Error(), "http=0 read_error=true") {
		t.Fatal(err)
	}
}

func TestBlobStageTeardownObservationCannotSuppressDeletion(t *testing.T) {
	for _, mode := range []string{"clean", "engine-run", "observation-error", "approval-drift", "deletion-error", "missing-404", "receipt-error"} {
		t.Run(mode, func(t *testing.T) {
			deleted := false

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/repos/hanklankorg/fixture/actions/permissions/fork-pr-contributor-approval":
					if request.Method != http.MethodGet {
						t.Error("cleanup must not mutate approval policy")
					}

					policy := blobStageApprovalPolicy
					if mode == "approval-drift" {
						policy = "first_time_contributors"
					}

					_ = json.NewEncoder(writer).Encode(map[string]string{"approval_policy": policy})
				case "/repos/hanklankorg/fixture/actions/runs":
					if deleted {
						t.Error("observation happened after deletion")
					}

					if mode == "observation-error" {
						writer.WriteHeader(http.StatusServiceUnavailable)

						return
					}

					count := 0
					if mode == "engine-run" {
						count = 1
					}

					_ = json.NewEncoder(writer).Encode(map[string]any{"total_count": count, "workflow_runs": []any{}})
				case "/repositories/123":
					if !deleted {
						t.Error("404 proof before deletion")
					}

					if mode == "missing-404" {
						_, _ = writer.Write([]byte(`{"id":123}`))

						return
					}

					writer.WriteHeader(http.StatusNotFound)
				default:
					t.Error("unexpected cleanup request")
					writer.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer server.Close()

			client, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil))
			if err != nil {
				t.Fatal(err)
			}

			cleanupOutcome := ""
			api := &blobStageAPI{api: client, observe: func(event string, _ blobStageRepository, outcome string) error {
				if event == "cleanup" {
					cleanupOutcome = outcome
				}

				if mode == "receipt-error" {
					return errors.New("receipt unavailable")
				}

				return nil
			}}

			err = api.cleanup(t.Context(), blobStageRepository{Name: "fixture", ID: 123}, func(ctx context.Context, name string, id int64) error {
				if ctx.Err() != nil || name != "fixture" || id != 123 {
					t.Fatal("cleanup identity/context changed")
				}

				deleted = true

				if mode == "deletion-error" {
					return errors.New("delete refused")
				}

				return nil
			})
			if !deleted || (err == nil) != (mode == "clean") {
				t.Fatalf("deleted=%t err=%v", deleted, err)
			}

			want := "deleted-and-404-confirmed"
			if mode == "deletion-error" || mode == "missing-404" {
				want = "cleanup-failed"
			}

			if cleanupOutcome != want {
				t.Fatalf("cleanup receipt %s want %s", cleanupOutcome, want)
			}
		})
	}
}

func TestBlobStageActionsAdmission(t *testing.T) {
	for _, mode := range []string{"success", "disable-refused", "seed-push-failed", "tag-push-failed", "cancel-seed", "extra-ref", "paginated-extra-ref", "tag-wrong", "annotated-tag", "default-engine", "default-workflow", "missing-tree", "wrong-id", "wrong-pin", "unexpected-run", "pending-run", "missing-run-count", "changed-after-enable", "receipt-before-enable", "policy-set-403", "policy-set-404", "policy-get-403", "policy-get-404", "policy-missing", "policy-unknown", "policy-first-time", "policy-new-users", "policy-drift-before-enable"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			seed := strings.Repeat("a", 40)
			enabled, pushed, seeded := true, false, false
			policySet, policyRead := false, false

			var (
				events       []string
				observations []string
			)

			repo := blobStageRepository{Name: "fci-blob-engine-test", ID: 123}

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				path := request.URL.Path
				// Distinct anonymous client is mandatory for commit/pin/tag proof.
				public := strings.Contains(path, "/contents/") || strings.HasSuffix(path, "/commits/"+blobStageCommit) || strings.Contains(path, "/git/ref/")
				if public && request.Header.Get("Authorization") != "" {
					t.Error("credential in anonymous read")
				}

				var body any

				identity := map[string]any{"id": 123, "name": repo.Name, "private": false, "default_branch": blobStageBranch, "owner": map[string]any{"id": 341275058, "login": "hanklankorg"}}
				switch {
				case strings.HasSuffix(path, "/actions/permissions/fork-pr-contributor-approval"):
					if request.Header.Get("Authorization") != "Bearer inert-management" {
						t.Error("policy operation lost session credentials")
					}

					if request.Method == http.MethodPut {
						if enabled {
							t.Error("approval policy set while Actions enabled")
						}

						var input map[string]any
						if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
							t.Error(err)
						}

						if !reflect.DeepEqual(input, map[string]any{"approval_policy": "all_external_contributors"}) {
							t.Error("wrong policy schema/value")
						}

						if mode == "policy-set-403" {
							writer.WriteHeader(http.StatusForbidden)

							return
						}

						if mode == "policy-set-404" {
							writer.WriteHeader(http.StatusNotFound)

							return
						}

						policySet = true

						events = append(events, "policy-set")

						writer.WriteHeader(http.StatusNoContent)

						return
					}

					if request.Method != http.MethodGet || !policySet {
						t.Error("invalid policy read ordering")
					}

					if mode == "policy-get-403" {
						writer.WriteHeader(http.StatusForbidden)

						return
					}

					if mode == "policy-get-404" {
						writer.WriteHeader(http.StatusNotFound)

						return
					}

					policy := "all_external_contributors"

					switch mode {
					case "policy-unknown":
						policy = "unknown"
					case "policy-first-time":
						policy = "first_time_contributors"
					case "policy-new-users":
						policy = "first_time_contributors_new_to_github"
					case "policy-drift-before-enable":
						if pushed {
							policy = "first_time_contributors"
						}
					}

					body = map[string]string{"approval_policy": policy}
					if mode == "policy-missing" {
						body = map[string]string{}
					}

					policyRead = policy == "all_external_contributors" && mode != "policy-missing"

					events = append(events, "policy-read")
				case strings.HasSuffix(path, "/actions/permissions"):
					if request.Method == http.MethodPut {
						var setting sdk.ActionsPermissionsRepository
						if err := json.NewDecoder(request.Body).Decode(&setting); err != nil {
							t.Error(err)
						}

						if mode == "disable-refused" {
							writer.WriteHeader(http.StatusForbidden)

							return
						}

						enabled = setting.GetEnabled()
						if enabled {
							if !pushed || !seeded || !policySet || !policyRead {
								t.Error("early enable")
							}

							events = append(events, "enable")
						} else {
							events = append(events, "disable")
						}
					}

					body = map[string]bool{"enabled": enabled}
				case path == "/repositories/123" || path == "/repos/hanklankorg/"+repo.Name:
					if request.Method == http.MethodPatch {
						if enabled || !seeded || pushed {
							t.Error("default changed outside inert setup")
						}

						var patch map[string]any

						_ = json.NewDecoder(request.Body).Decode(&patch)
						if !reflect.DeepEqual(patch, map[string]any{"default_branch": blobStageBranch}) {
							t.Error("unexpected repository mutation")
						}

						events = append(events, "default")
					} else if request.Method != http.MethodGet {
						t.Error("unexpected identity method")
					}

					if mode == "wrong-id" {
						identity["id"] = 999
					}

					if mode == "default-engine" {
						identity["default_branch"] = "blob-engine"
					}

					body = identity
				case strings.HasSuffix(path, "/git/matching-refs/"):
					ref := func(name, sha, kind string) map[string]any {
						return map[string]any{"ref": name, "object": map[string]string{"sha": sha, "type": kind}}
					}

					target, kind := blobStageCommit, "commit"
					if mode == "tag-wrong" {
						target = seed
					}

					if mode == "annotated-tag" {
						kind = "tag"
					}

					refs := []any{ref("refs/heads/"+blobStageBranch, seed, "commit"), ref("refs/tags/"+blobStageTag, target, kind)}
					if mode == "extra-ref" || mode == "changed-after-enable" && enabled {
						refs = append(refs, ref("refs/heads/engine", blobStageCommit, "commit"))
					}

					if mode == "paginated-extra-ref" {
						if request.URL.Query().Get("page") == "2" {
							refs = []any{ref("refs/heads/engine", blobStageCommit, "commit")}
						} else {
							writer.Header().Set("Link", "<http://"+request.Host+path+"?page=2>; rel=\"next\"")
						}
					}

					body = refs
				case strings.HasSuffix(path, "/git/commits/"+seed):
					v := map[string]any{"sha": seed, "parents": []any{}, "tree": map[string]string{"sha": blobStageEmptyTree}}
					if mode == "missing-tree" {
						delete(v, "tree")
					}

					if mode == "default-workflow" {
						v["tree"] = map[string]string{"sha": strings.Repeat("b", 40)}
					}

					body = v
				case strings.Contains(path, "/git/ref/tags/"):
					body = map[string]any{"ref": "refs/tags/" + blobStageTag, "object": map[string]string{"type": "commit", "sha": blobStageCommit}}
				case strings.HasSuffix(path, "/commits/"+blobStageCommit):
					body = map[string]string{"sha": blobStageCommit}
				case strings.Contains(path, "/contents/"):
					if request.URL.Query().Get("ref") != blobStageCommit {
						t.Error("mutable pin read")
					}

					_, p, _ := strings.Cut(path, "/contents/")

					value := blobStagePins[p]
					if mode == "wrong-pin" {
						value = "wrong"
					}

					body = map[string]string{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(value))}
				case strings.HasSuffix(path, "/actions/runs"):
					count := 0
					if mode == "unexpected-run" || mode == "pending-run" {
						count = 1
					}

					v := map[string]any{"total_count": count, "workflow_runs": []any{}}
					if mode == "pending-run" {
						v["workflow_runs"] = []any{map[string]any{"id": 456, "status": "waiting", "event": "pull_request"}}
					}

					if mode == "missing-run-count" {
						delete(v, "total_count")
					}

					body = v
				default:
					t.Errorf("forbidden request %s %s", request.Method, path)
					writer.WriteHeader(http.StatusInternalServerError)

					return
				}

				_ = json.NewEncoder(writer).Encode(body)
			}))
			defer server.Close()

			client, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil), sdk.WithAuthToken("inert-management"))
			if err != nil {
				t.Fatal(err)
			}

			public, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil))
			if err != nil {
				t.Fatal(err)
			}

			api := &blobStageAPI{api: client, public: public,
				observe: func(phase string, got blobStageRepository, outcome string) error {
					if got != repo {
						t.Error("receipt lost exact repository identity")
					}

					observations = append(observations, phase)
					if strings.HasPrefix(phase, "layout-") && (!strings.Contains(outcome, "seed="+seed) || !strings.Contains(outcome, "target="+blobStageCommit)) {
						t.Error("layout receipt lost distinct identities")
					}

					if mode == "receipt-before-enable" && phase == "layout-before-enable" {
						return errors.New("evidence unavailable")
					}

					return nil
				},
				seed: func(context.Context, blobStageRepository) (string, error) {
					if enabled {
						t.Fatal("seed while enabled")
					}

					events = append(events, "seed")

					if mode == "seed-push-failed" {
						return "", errors.New("push refused")
					}

					seeded = true

					if mode == "cancel-seed" {
						cancel()
					}

					return seed, nil
				},
				pushTag: func(context.Context, blobStageRepository) error {
					if enabled || !seeded {
						t.Fatal("unsafe tag push")
					}

					events = append(events, "tag")

					if mode == "tag-push-failed" {
						return errors.New("push refused")
					}

					pushed = true

					return nil
				},
			}
			cleaned, consumed := false, false
			err = withBlobStage(ctx, blobStageOperations{
				create: func(context.Context) (blobStageRepository, error) { return repo, nil },
				stage:  api.stage,
				remove: func(cleanup context.Context, got blobStageRepository) error {
					if cleanup.Err() != nil || got != repo {
						t.Error("refusal cleanup lost detached context or exact ID")
					}

					cleaned = true

					return nil
				},
			}, func(blobStageRepository) error {
				consumed = true

				return nil
			})

			if !cleaned || consumed != (mode == "success") {
				t.Fatalf("cleanup=%t consumer=%t", cleaned, consumed)
			}

			if (err == nil) != (mode == "success") {
				t.Fatalf("%s: %v", mode, err)
			}

			if mode == "success" && !reflect.DeepEqual(events, []string{"disable", "policy-set", "policy-read", "seed", "default", "tag", "policy-read", "enable", "policy-read"}) {
				t.Fatal(events)
			}

			if mode == "success" && !reflect.DeepEqual(observations, []string{"actions-false", "approval-configured", "seed", "layout-before-enable", "before-enable", "approval-before-enable", "approval-after-enable", "actions-true", "layout-after-enable", "after-enable"}) {
				t.Fatal(observations)
			}

			if mode != "success" && mode != "changed-after-enable" && mode != "disable-refused" && mode != "wrong-id" && enabled {
				t.Fatal("unsafe enablement")
			}
		})
	}
}
