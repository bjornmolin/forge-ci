// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/diggsweden/forge-ci/internal/app/baseimages"
)

func TestWarmCampaignGateBeforeEffects(t *testing.T) {
	git, root := newConsumerCheckout(t, consumerSHA256)

	consumer, err := openConsumer(t.Context(), git, root, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	originalCommit := consumer.Commit

	trusted := consumer.WithRequestTrust(t, trustTestPath, trustTestSigners)
	if trusted.Commit == originalCommit || mustLayerGit(t, git, root, "rev-parse", "HEAD") != originalCommit {
		t.Fatal("request trust must create a private commit without changing admitted source")
	}

	writeLayerFile(t, root, "foreign.txt", "different original source\n")
	mustLayerGit(t, git, root, "add", "foreign.txt")
	mustLayerGit(t, git, root, "commit", "-m", "test: distinct original consumer")

	foreignCommit := mustLayerGit(t, git, root, "rev-parse", "HEAD")
	for _, mode := range []string{"valid", "synthetic-consumer", "foreign-original", "missing", "failed", "interrupted", "exit-code", "skipped", "verdict-source", "native-failed", "foreign-run", "campaign", "repository", "generation", "source", "consumer", "dependency", "old-engine", "old-consumer", "receipt-substitution", "lifetime-mismatch", "malformed", "unknown", "duplicate", "unpinned", "missing-evidence", "signature", "wrong-digest", "no-authenticator"} {
		t.Run(mode, func(t *testing.T) {
			lifetime := baseLifetimeFixture()
			digest := "sha256:" + strings.Repeat("b", 64)
			lifetime.Expected.Parents = map[string]baseimages.BaseImageParent{"base": {Ref: lifetime.Expected.Repository + "@" + digest, InputID: lifetime.Expected.Inputs[0].BaseInputID}}
			contract := lifetime.Expected
			receipt, _ := json.Marshal(contract)
			write := func(name string, body []byte) WarmEvidenceFile {
				p := filepath.Join(t.TempDir(), name)
				if err := os.WriteFile(p, body, 0600); err != nil {
					t.Fatal(err)
				}

				return WarmEvidenceFile{Path: p, SHA256: warmSHA(body)}
			}
			// Original source identity survives actual public request-trust staging.
			// Run/evidence fixtures remain inert; old f30/622 handoffs are foreign.
			selected := WarmCampaignIdentity{Campaign: lifetime.Campaign, Generation: "generation-current", EngineCommit: "134575257c9c3b69dc245f462f5775f805da0380", ConsumerCommit: originalCommit, SourceSHA256: strings.Repeat("c", 64), DependencySHA256: strings.Repeat("d", 64), RunID: 407, RepositoryID: 900}

			verdict := LiveRunVerdict{Verdict: "passed", Run: LiveRunHeader{SourceCommit: selected.EngineCommit, Provider: "forgejo", Inputs: map[string]string{"forge_ci_live_consumer_event": "release", "forge_ci_live_consumer_visibility": "public"}}, Tests: []LeafTestResult{{Name: "TestForgejoLayer_ConsumerTrial/public", Package: "./test/live/conformance", Result: "pass"}}}
			if mode == "failed" || mode == "interrupted" {
				verdict.Verdict = mode
			}

			switch mode {
			case "exit-code":
				verdict.ExitCode = 1
			case "skipped":
				verdict.Tests[0].Result = "skip"
			case "verdict-source":
				verdict.Run.SourceCommit = strings.Repeat("f", 40)
			}

			vb, _ := json.Marshal(verdict)

			handoff := WarmCampaignHandoff{Version: 1, Identity: selected, NativeRun: WorkflowRun{ID: selected.RunID, Status: "success"}, Repository: contract.Source, RepositoryID: 900, Verdict: write("verdict.json", vb), NativeEvidence: write("native.log", []byte("retained native identity evidence")), Retained: write("retained.json", receipt)}
			if mode == "synthetic-consumer" {
				selected.ConsumerCommit = trusted.Commit
			}

			if mode == "foreign-original" {
				selected.ConsumerCommit = foreignCommit
			}

			switch mode {
			case "campaign":
				handoff.Identity.Campaign = "foreign"
			case "repository":
				handoff.Repository = "https://forge.invalid/owner/other"
			case "native-failed":
				handoff.NativeRun.Status = "failure"
			case "foreign-run":
				handoff.NativeRun.ID++
			case "generation":
				handoff.Identity.Generation = "other"
			case "source":
				handoff.Identity.SourceSHA256 = strings.Repeat("e", 64)
			case "consumer":
				handoff.Identity.ConsumerCommit = strings.Repeat("e", 40)
			case "old-engine":
				handoff.Identity.EngineCommit = "f30af54a4bed78e8f5fc026dd50b5bfe36ddee30"
			case "old-consumer":
				handoff.Identity.ConsumerCommit = "622eab45d3a8a95f05b64aabdf3d12efdb5ab538b987212c7656fde6507e5ee5"
			case "dependency":
				handoff.Identity.DependencySHA256 = strings.Repeat("e", 64)
			case "receipt-substitution":
				receipt = append(receipt, ' ')
			case "lifetime-mismatch":
				lifetime.Expected.Workflow = "other.yml"
			case "missing-evidence":
				if err := os.Remove(handoff.Verdict.Path); err != nil {
					t.Fatal(err)
				}
			}

			envelope, _ := json.Marshal(handoff)

			switch mode {
			case "missing":
				envelope = nil
			case "malformed":
				envelope = []byte("{")
			case "unknown":
				envelope = append([]byte(`{"unexpected":true,`), envelope[1:]...)
			case "duplicate":
				envelope = append([]byte(`{"version":1,`), envelope[1:]...)
			}

			pin := warmSHA(envelope)
			if mode == "unpinned" {
				pin = ""
			}

			verifier := &warmEvidence{contract: contract}
			if mode == "signature" {
				verifier.failure = errors.New("invalid signature")
			}

			authenticate := func(ctx context.Context, c WarmReuseContract) error {
				return AuthenticateWarmReuse(ctx, c, "key.pem", func(context.Context, string) (string, error) {
					if mode == "wrong-digest" {
						return "sha256:" + strings.Repeat("c", 64), nil
					}

					return digest, nil
				}, verifier)
			}
			if mode == "no-authenticator" {
				authenticate = nil
			}

			var mutations atomic.Int32

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					mutations.Add(1)
				}

				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			// This is the actual error-returning gate, not a mocked boolean. The
			// continuation represents reset/create/push on an inert HTTP forge.
			err := AdmitWarmCampaign(t.Context(), envelope, pin, selected, &lifetime, receipt, contract, authenticate)
			if err == nil {
				for _, method := range []string{"DELETE", "POST", "PUT"} {
					r, _ := http.NewRequestWithContext(t.Context(), method, server.URL, nil)

					response, e := server.Client().Do(r)
					if e != nil {
						t.Fatal(e)
					}

					if err := response.Body.Close(); err != nil {
						t.Fatal(err)
					}
				}
			}

			if mode == "valid" {
				if err != nil || mutations.Load() != 3 || verifier.checks != 3 {
					t.Fatalf("positive control: err=%v effects=%d verification=%d", err, mutations.Load(), verifier.checks)
				}
			} else if err == nil || mutations.Load() != 0 {
				t.Fatalf("%s reached effects: %v %d", mode, err, mutations.Load())
			}
		})
	}
}

// Pair the executable gate tests with the actual scenario's call ordering:
// moving admission behind Admitted/reset/create/push must fail this regression.
func TestWarmGatePrecedesNormalScenarioEffectsAndPreflight(t *testing.T) {
	path := filepath.Join("..", "..", "conformance", "layerconsumertrial_test.go")

	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}

	var body *ast.BlockStmt

	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "runForgejoConsumerTrial" {
			body = fn.Body
		}
	}

	if body == nil {
		t.Fatal("missing real scenario")
	}

	requireOriginalWarmConsumerCapture(t, body)

	var (
		gate    token.Pos
		effects []token.Pos
	)

	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}

		name := ""

		switch fn := call.Fun.(type) {
		case *ast.Ident:
			name = fn.Name
		case *ast.SelectorExpr:
			name = fn.Sel.Name
		}

		if name == "admitRequiredWarmReuse" {
			if len(call.Args) != 5 {
				t.Fatal("unexpected warm admission signature")
			}

			original, ok := call.Args[3].(*ast.Ident)
			if !ok || original.Name != "originalConsumerCommit" {
				t.Fatal("warm gate selected a transformed consumer instead of admitted original")
			}

			gate = call.Pos()
		}

		switch name {
		case "prepareBaseLifetime", "newConsumerRepos", "Push", "SetRepoSecret", "EnableActions":
			effects = append(effects, call.Pos())
		}

		return true
	})

	if gate == 0 || len(effects) < 5 {
		t.Fatal("missing gate/effect assertions")
	}

	for _, pos := range effects {
		if pos < gate {
			t.Fatal("provider effect before required-warm gate")
		}
	}
	// The main Admitted call is a top-level expression; cleanup-only has its
	// separately guarded early branch, which rejects required-warm selection.
	for _, stmt := range body.List {
		if expr, ok := stmt.(*ast.ExprStmt); ok {
			if call, ok := expr.X.(*ast.CallExpr); ok {
				if fn, ok := call.Fun.(*ast.SelectorExpr); ok && fn.Sel.Name == "Admitted" && call.Pos() < gate {
					t.Fatal("preflight returned before warm gate")
				}
			}
		}
	}
}

func requireOriginalWarmConsumerCapture(t *testing.T, body *ast.BlockStmt) {
	t.Helper()

	captured := false

	for index, statement := range body.List {
		assignment, ok := statement.(*ast.AssignStmt)
		if !ok || len(assignment.Rhs) != 1 {
			continue
		}

		call, ok := assignment.Rhs[0].(*ast.CallExpr)
		if !ok {
			continue
		}

		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "OpenConsumer" || index+1 >= len(body.List) {
			continue
		}

		captured = isOriginalWarmConsumerCapture(body.List[index+1])
	}

	if !captured {
		t.Fatal("warm selection must capture the original admitted consumer immediately after OpenConsumer")
	}
}

func isOriginalWarmConsumerCapture(statement ast.Stmt) bool {
	next, ok := statement.(*ast.AssignStmt)
	if !ok || len(next.Lhs) != 1 || len(next.Rhs) != 1 {
		return false
	}

	name, named := next.Lhs[0].(*ast.Ident)

	value, selected := next.Rhs[0].(*ast.SelectorExpr)
	if !named || !selected {
		return false
	}

	owner, owned := value.X.(*ast.Ident)

	return owned && name.Name == "originalConsumerCommit" && owner.Name == "consumer" && value.Sel.Name == "Commit"
}
