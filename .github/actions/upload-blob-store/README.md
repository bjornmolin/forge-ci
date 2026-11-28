# GitHub blob-store action context

This dependency-free Node 24 action invokes the existing Go
`artifact upload --blob-store` implementation. It does not implement transport,
selection, digest validation, deduplication or retry policy. Those remain in Go.
No shipped workflow is migrated by this slice. Hosted transport acceptance is
still required before wiring it into release flows.

## Runtime and admission contract

Verified against upstream source on 2026-11-26:

- [Runner NodeScriptActionHandler](https://github.com/actions/runner/blob/main/src/Runner.Worker/Handlers/NodeScriptActionHandler.cs)
  injects `ACTIONS_RUNTIME_TOKEN` from SystemVssConnection and
  `ACTIONS_RESULTS_URL` from ResultsServiceUrl into JavaScript actions.
- [Artifact toolkit configuration](https://github.com/actions/toolkit/blob/main/packages/artifact/src/internal/shared/config.ts)
  consumes those same variables. The Go GitHub adapter accepts them and decodes
  the JWT's `Actions.Results:<run>:<job>` scope for its v4 results calls.

A composite action's ordinary shell step is not this runtime contract. This
action uses `runs.using: node24`; no toolkit package, bundler or npm dependency
is needed. It currently requires GitHub.com and native Linux, matching canonical
CLI admission. The runner must support Node 24 actions.

First run `consume-canonical-cli` from the fresh administrator-pinned engine
checkout, using its documented build or image admission and literal tool profile.
This action invokes only `$RUNNER_TEMP/forge-ci-canonical-bin/forge-ci`, never a
PATH binary or an input-selected executable. That launcher repeats
`trusted-bootstrap.sh`'s origin/commit/raw-byte checks on every invocation.
It rejects missing or symlinked launcher paths. The launcher and retained engine
checkout must remain trusted; this is not isolation from malicious code already
running as the same job user. Use the existing event-context gate where required
by workflow policy, and do not run untrusted consumer commands before a privileged
action. Pin the action and bootstrap to the same reviewed full engine commit.

After that admission, a future caller can use:

```yaml
- uses: ./_forge_ci_bootstrap/.github/actions/upload-blob-store
  with:
    name: images-layout-app-amd64
    dir: staged/app-arch-amd64
    blob-store: images-blob
    retention-days: '7'
```

The job needs `actions: read`: blob reuse lists artifacts and may download an
existing copy through REST. `token` defaults to `${{ github.token }}`; it is not
a substitute for the runner's results token. The action passes it to Go as
`GH_TOKEN`. It forwards the two results variables only to the canonical child,
along with a small explicit environment of run/repository/workspace coordinates.
The optional nonsecret `GITHUB_RETENTION_DAYS` is forwarded when present so Go
can cap requested retention to the runner's policy; it stays absent otherwise.
It does not forward unrelated secrets, shell startup hooks, PATH overrides,
OIDC credentials or command-file paths. It writes no environment, PATH, state,
summary or output files and exposes no action outputs. Child stdout/stderr are
discarded, including on failure, so transport messages, SAS URLs and input text
cannot become logs or runner commands. The tradeoff is generic failure diagnostics.
Nonzero child exit or missing context fails the step; cancellation signals are
forwarded to the child. Credentials are never copied to consumer steps or argv.

All files in `dir`, including hidden files, are selected; an empty selection
fails. Names and retention are passed literally for Go to validate. The existing
split threshold is 1 MiB. Each compressed artifact must fit the GitHub adapter's
256 MiB single-PUT limit; large incompressible blobs beyond that remain unsupported.
Reuse is current-run only, and concurrent producers may store duplicate copies
under different owner names. Download remains an ordinary run-step Go invocation
with `GH_TOKEN` and the same `--blob-store` prefix; Go verifies restored digests.

## Offline checks

```sh
node --test .github/actions/upload-blob-store/index.test.cjs
export GOROOT="$(mise where go@1.27.4)" GOTOOLCHAIN=local
export PATH="$GOROOT/bin:$PATH"
go version # must report go1.27.4
go test ./internal/adapters/github ./internal/app/artifact ./internal/cli/commands/artifact ./scripts/ci ./test/workflowguard
actionlint
```

The Node recorder tests literal argv, fixed executable selection, missing context,
failure propagation, credential allowlisting and absence of exports/log leakage.
They do not claim results-service acceptance. Existing Go tests cover canonical
admission, the mocked GitHub v4 protocol and blob-store behavior. Actionlint checks
workflows, not action metadata; the Node runtime checks are separate.

## Coordinated hosted acceptance still outstanding

Use only the authorized `hanklankorg` organization, with a disposable Forge Lab
hosted GitHub session following [live-runs.md](../../../docs/live-runs.md).
Use the existing PATs through Forge Lab's documented credential interfaces and
XDG-backed configuration; never print tokens, copy credential files or bypass
account locks. Do not launch until coordinated. This slice accesses no PATs.

Freeze the reviewed candidate and coordinate its canonical binary admission with
the binary-delivery slice before the run. Add a focused disposable workflow using
this action after canonical admission, not a broad workflow port. Record:

1. Node 24 execution through canonical bootstrap with the minimized child
   environment on the admitted runner architecture.
2. A real v4 results-service create/PUT/finalize and REST visibility, with only
   `actions: read` for the job token, on the admitted runner architecture.
3. Two layouts sharing a valid blob of at least 1 MiB, uploaded sequentially:
   reuse on the second upload, then exact restored paths/content, including hidden
   files, via Go download.
4. Concurrent producers, collision handling and a rerun using the same final
   layout name; record the observed final-layout name behavior.
5. Corrupt readback rejection and fallback behavior, plus the documented 256 MiB
   compressed single-PUT boundary.
6. Requested retention above `GITHUB_RETENTION_DAYS` is capped for layout and
   blob artifacts.
7. Cancellation and failure expose no SAS URLs or tokens in logs or exports.
   A subsequent ordinary run step has neither results credential and no persisted
   credential file; inspect without printing credential values.
8. Retained redacted native logs, artifact inventory and the lane's `verdict.json`
   before normal scratch-resource cleanup. Offline tests alone are not acceptance.
