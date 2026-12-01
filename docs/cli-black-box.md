# CLI black-box testing requirements

This page catalogues behaviour-only requirements for the *built* `forge-ci`
binary. Each scenario has an ID and is stated as an **observable result**:
exit code, stdout, stderr, files written (`$GITHUB_OUTPUT`,
`$GITHUB_STEP_SUMMARY`, artifact dirs, auth config), forge API calls against a
loopback mock, and child-tool argv. It keeps the public CLI contract that the
reusable workflows depend on stable across releases and forges.
[Testing conventions](testing.md) describes the other test layers.

Two harnesses run these scenarios:

- `cmd/forge-ci/smoke_test.go` (build tag `smoke`, `just test-smoke`): the
  in-repo smoke harness. It builds with the pinned Go toolchain and covers the
  root contract: command discovery, help, version, flag parsing, the exit-code
  ladder, stream discipline.
- The external black-box testsuite, where most scenarios live. It drives the
  built binary against committed fixture projects with the real toolchains
  (`syft`, `gpg`, `cosign`, `mvn`, `gradle`, `cargo`, `npm`). Forge and service
  endpoints are faked; package tools may download public dependencies into
  isolated caches. Real credentials and user settings stay out.

A new scenario goes in the testsuite if it needs a real toolchain or a
fixture project, and here if it is about the CLI's own surface. Both harnesses
are the *black-box* tier; "e2e" is reserved for a real runner against a real
forge, which neither of them is.

## Scope

In scope:

- Root contract: command discovery, help, version, flag parsing (`--flag value`
  vs `--flag=value`), unknown-command suggestions, the exit-code ladder, and
  stdout/stderr stream discipline.
- The command groups invoked by workflows: `artifact`, `build`, `config`,
  `container`, `doctor`, `plan`, `platform`, `publish`, `release`, `report`,
  `sbom`, `security`, `validate`, `version`.
- Output contract: `--format` (`auto`/`text`/`json`/`github`/`forgejo`/`gitlab`),
  `--json`, `--no-color`, and the CI sinks (`$GITHUB_OUTPUT`,
  `$GITHUB_STEP_SUMMARY`, GitLab dotenv/sections).
- Forge portability: the same verb resolving to GitHub, GitLab, Forgejo, or
  local behaviour under `--provider` / `FORGE_CI_PROVIDER` and runner
  detection.
- Domain correctness exposed through the CLI: validation gates, tag/version
  rules, container name/metadata/ledger, SARIF category stamping, artifact
  upload/download flag semantics, release metadata.
- Security and safety: secrets never in argv, secrets never logged, SARIF /
  CI-annotation escaping, zip/path-traversal refusal, and no host effects.

Out of scope as built-binary scenarios:

- Internal algorithms and helpers already covered by direct tests.
- TUI behaviour: workflow commands are non-interactive. `init` may ask for an
  example on a terminal when it cannot detect the ecosystem; `--example`
  avoids that prompt, and non-terminal calls without a detectable ecosystem fail.
- Live runs against real forges, registries, or the GitHub Actions artifact
  "results" backend. Those need a real runner and are explicitly opt-in, never
  part of this isolated plan or CI (see HAR-05/06 and the off-runner note under
  `ART-*`).

## Exit-code contract (asserted throughout)

The ladder is BSD `sysexits.h`-aligned for codes ≥64; POSIX `1`/`2` keep their
conventional meaning. Source of truth: `internal/domain/errs`
(`ExitCodeFromError`).

| Code | Name | Meaning |
|---|---|---|
| `0` | OK | success, including `--help` / `--version` and passing gates |
| `1` | Validation | a rule/gate failed (e.g. bad tag, doctor FAIL, lint gate) |
| `2` | Usage | CLI misuse: bad flags, wrong args, unknown command, a bare `forge-ci` or command group, context-cancel |
| `65` | DataErr | malformed input (bad JSON/YAML payload, unparsable value) |
| `66` | NoInput | a required input file/ref/artifact is missing |
| `69` | Unavailable | a registry, forge or download host unreachable, rate-limited, timed out |
| `70` | Software | unclassified internal error or panic boundary |
| `77` | NoPerm | auth / permission failure (missing secret, 401/403) |
| `78` | Configuration | bad config file (schema violation, invalid `artifacts.yml`), a required tool missing, a capability unsupported here |

HTTP status mapping (`errs.FromHTTPStatus`): `401`/`403`→`77`, `404`→`66`,
`429`→`69`, `5xx`→`69`.

## Test harness requirements

The suite must **in no way affect the host OS, the user's data, real
credentials/settings, or any real service endpoint**. Package tool downloads
of public build inputs are the deliberate network exception and land only in
isolated caches. Anything that reads host config, mutates global/SCM/GPG config,
touches a real keyring, or reaches a real forge is a **harness failure**, not a
valid result. forge-ci already ships the isolation primitives these
requirements need; the table maps each to the helper that satisfies it.

| ID | Requirement | Helper |
|---|---|---|
| HAR-01 | Run the freshly built binary as an external process. Do not import internal packages into the assertion. | `TestMain` prepares shared scratch state; `buildBinary(t)` builds once on first use and `runBinary(t, …)` runs the child in `cmd/forge-ci/smoke_test.go`. |
| HAR-02 | Create `HOME`, every XDG base, configs, output/summary files, artifact dirs, and any keyring under one isolated temp dir; delete it afterwards. | `testenv.New(t)` → `isolatedenv.Isolate(t)` (sets `HOME`, `USERPROFILE`, `XDG_{CONFIG,DATA,CACHE,STATE}_HOME`, `TMPDIR`); `testfs.NewReal(t)` for fixture files. |
| HAR-03 | Neutralize ambient Git/GPG/SSH state. | `isolatedenv` sets `GIT_CONFIG_NOSYSTEM=1`, `GIT_CONFIG_GLOBAL=/dev/null`, fixed `GIT_AUTHOR/COMMITTER_*`, `GIT_TERMINAL_PROMPT=0`, empty `GIT_ASKPASS`/`SSH_AUTH_SOCK`, `GNUPGHOME` under temp. |
| HAR-03b | Neutralize ambient **CI/forge/token** state so a test (and any binary it spawns with `os.Environ()`) never inherits the developer's or the runner's real forge context. | `isolatedenv` scrubs every `GITHUB_*`/`ACTIONS_*`/`RUNNER_*`/`GITLAB_*`/`CI_*`/`FORGEJO_*`/`GITEA_*`/`FORGE_CI_*`/`ARTIFACT_*`/`REGISTRY_*` var plus standalone `CI`, `GH_TOKEN`, `DOCKER_CONFIG`, `GPG_PRIVATE_KEY`, `COSIGN_*`, … to empty (detection reads empty as absent). A test that needs one re-sets it *after* `Isolate`. Locked by `TestIsolate_ScrubsAmbientCIEnv`. |
| HAR-04 | Pin locale and disable colour for default assertions; opt into colour/locale only where under test. | Set `LANG=C.UTF-8 LC_ALL=C.UTF-8` and `--no-color` / `NO_COLOR=1` (or `FORGE_CI_NO_COLOR`) in the scenario env. |
| HAR-05 | Real forge, registry-publish, identity, and transparency-log endpoints are forbidden; forge scenarios use a **loopback mock**. Real package tools may fetch public dependencies/plugins/base images on a cold isolated cache, without user settings or credentials. | `fakegitserver` (`New` for GitHub REST, `NewGitLab` for GitLab) via `APIBaseOverride`; the black-box harness redirects tool homes/caches and pins private Maven settings. |
| HAR-06 | Drive auth with fake tokens only; never the host keyring. | Export disposable tokens (`GITHUB_TOKEN=dummy`, `REGISTRY_PASSWORD=…`) into the scenario env; assert they are absent from stdout/stderr/written files. |
| HAR-07 | Capture stdout, stderr, exit code separately for every command; assert on stable machine output, not human prose, where a JSON/sink field exists. | `runBinary` returns `(stdout, stderr, exit)`. |
| HAR-08 | Exercise both `--flag value` and `--flag=value` for string/int flags; assert equivalent results. | Scenario matrix (see `CLI-05`). |
| HAR-09 | Force the CI runtime explicitly rather than depending on the host. | `--provider {github,gitlab,forgejo,local}` / `FORGE_CI_PROVIDER`, `--runner …`; CI env fixtures `ghaenv` / `glabenv`. |

## Fixture catalogue

Deterministic fixtures the harness builds under the temp root. Forge fixtures
are served on loopback with a fixed, known resource set so expected counts/IDs
are exact.

| ID | Fixture | Purpose |
|---|---|---|
| FIX-01 | Empty non-repo temp dir, no `.forge-ci/`. | Help/version, no-config diagnostics, commands that must not require a repo, `doctor` missing-artifacts FAIL. |
| FIX-02 | Minimal repo with `.forge-ci/artifacts.yml` (one `meta` artifact, default sign). | `doctor` clean path, config discovery, read-only command checks. |
| FIX-03 | `artifacts.yml` variants: missing, malformed YAML, schema-invalid, `sign.method: sigstore` without id-token. | Config-error (`78`), validation (`1`), and remediation-message scenarios. |
| FIX-04 | Workflow fixtures under `.github/workflows/`: literal-default input, expression-default input, missing event-context guard. | `validate workflow input-defaults`, privileged-workflow invariants. |
| FIX-05 | Loopback GitHub mock (`fakegitserver`) seeded with known releases, run artifacts (varied names for glob), and SARIF upload endpoints. | Release create/download, `artifact download` pattern/merge, `security report upload-sarif`. |
| FIX-06 | Loopback GitLab mock (`fakegitserver.NewGitLab`). | GitLab provider parity for the same verbs. |
| FIX-07 | Mock returning `401`/`403`, `404`, `429`, `5xx` on selected endpoints. | Exit-code mapping (`77`/`66`/`69`) and actionable hints. |
| FIX-08 | Inputs containing control chars, ANSI/OSC, CR/BS, newlines, and Unicode (commit subjects, artifact names, SARIF messages, branch names). | Terminal-safety + JSON/SARIF/annotation escaping. |
| FIX-09 | CI env overlays: `ghaenv` (GitHub Actions), `glabenv` (GitLab CI), Forgejo runner vars, plain/local. | Forge + runner detection and sink selection. |
| FIX-10 | Filesystem trees for artifact globs: `dist/**`, `*.json`, `**/bom.json`, dotfiles, a bare directory, `!exclude` cases. | `artifact upload --path` glob/LCA-root/include-hidden semantics. |
| FIX-11 | Temp paths containing spaces, Unicode, and shell metacharacters as literal chars. | Path handling and shell-safety. |

## CLI-*: Global contract & composability

| ID | Scenario | Expected observable result |
|---|---|---|
| CLI-01 | `forge-ci` with no args. | Exit `2` (usage); a short start card on **stderr** naming `init` and `doctor` and pointing at `--help`; stdout empty; no `Error:` line under the card; no stack trace; no side effects. |
| CLI-02 | `--help`, `help`, and a representative `<group> --help`. | Exit `0`; help on **stdout**; each group page names only its own commands and flags; pipeable. |
| CLI-03 | `--version`. | Exit `0`; stdout has version, commit, build date; works with no repo, config, token, or network. |
| CLI-04 | Unknown command, e.g. `forge-ci relese`. | Exit `2`; stderr is the one line `Error: unknown subcommand 'relese'. Did you mean "release"?: usage error` (the closest command is suggested); stdout empty; never auto-runs the guess. |
| CLI-05 | `--flag=value` vs `--flag value` on any value flag (e.g. `--log-level`). | Identical exit code and output for both forms. |
| CLI-06 | Unexpected positional args / unknown flag on a leaf command. | Exit `2`; error explains the command shape; nothing else runs. |
| CLI-07 | Stream discipline: `<machine cmd> 2>/dev/null` and `1>/dev/null`. | Machine/data output only on stdout; human diagnostics, progress, and logs only on stderr. |
| CLI-08 | Every command with stdin closed / from an empty pipe. | No command blocks waiting for input; completes or fails with an actionable error (the CLI is non-interactive). |
| CLI-09 | Invalid global enum values: `--log-level`, `--format`, `--provider`, `--runner` set to a bogus value. | Exit `2`; stderr names the accepted values. |
| CLI-10 | SIGPIPE: pipe a machine-output command into a consumer that exits early (`… \| head -1`). | Clean exit; no panic, stack trace, or noisy broken-pipe diagnostic. |
| CLI-11 | `forge-ci init` given a URL, or a path that is no directory. | Exit `2`; stderr names the `git clone` that makes a checkout; stdout empty; nothing written. |
| CLI-12 | `forge-ci init <checkout>` with every connection refused, by default and with `--ref` an unreleased commit. | Exit `0`; files from the commit's history only, never uncommitted changes; the newest release tag, or the commit pinned in full; the fork named by the checkout's origin; the checkout's HEAD and status unchanged. |

## OUT-*: Output formats, streams, and CI sinks

| ID | Scenario | Expected observable result |
|---|---|---|
| OUT-01 | A command that emits machine data with `--json` / `--format json`. | stdout is valid JSON; logs/diagnostics go to stderr; stdout parses without filtering. |
| OUT-02 | A gate that emits CI annotations (e.g. `validate workflow input-defaults`, `validate event-context`) on failure, on a GitHub vs non-GitHub runner. | On a GitHub runner, `::error file=…,line=…::…` workflow commands with **every interpolated value escaped** (`EscapeWorkflowCommandData`/`Property`), so hostile scanned content cannot forge a command; on a non-GitHub runner, a plain `Error: <file>:<line>: …`/`Warning: …` with no workflow-command noise. Every annotation site goes through the format-aware `output.Annotator`. |
| OUT-03 | A command that sets step outputs (e.g. `release resolve metadata`) with `GITHUB_OUTPUT` pointed at a temp file. | The `key=value` lines are appended to `$GITHUB_OUTPUT`; values are correctly escaped; no duplicate copy on stdout. |
| OUT-04 | `report status quality-check` with an owned summary destination. | Markdown appends at configured relative or absolute paths; write/open errors propagate. An unset destination follows the runner's documented no-op/log-fallback policy. The harness owns path isolation. |
| OUT-05 | Colour: default piped output, `--no-color`, `NO_COLOR=1`. | Piped/`--no-color`/`NO_COLOR` output has no ANSI; the `✓/✗` markers degrade to plain text. |
| OUT-06 | Determinism: run the same machine-output command twice on identical state. | Byte-identical stdout except documented timestamps; stable field order. |

## FORGE-*: Forge & runner portability

| ID | Scenario | Expected observable result |
|---|---|---|
| FORGE-01 | A verb under `--provider github`, `gitlab`, `forgejo`, and `local`. | A missing required capability refuses with configuration error `78`. Optional SARIF upload skips with a notice and succeeds on unsupported forges. Transient dependency failures remain `69`; see [provider policies](providers.md#capability-matrix). |
| FORGE-02 | Forge auto-detection from explicit fixture markers (`ghaenv` / `glabenv` / Forgejo runner vars). | Provider and runner follow their separate [detection rules](providers.md#detection-and-overrides); mere presence of another forge's variables does not establish runner identity. |
| FORGE-03 | Sink selection by runner: `$GITHUB_OUTPUT` under GHA-compatible runners, GitLab dotenv under GitLab. | Step outputs land in the runner's native sink; the same verb is portable across runners. |
| FORGE-04 | `FORGE_CI_PROVIDER` / `--provider` override vs detected env. | The explicit override wins over detection. |

## ART-*: Artifact upload/download contracts

### ART-01–ART-05: built-binary minimum gate

`ART-01`–`ART-05` are the deterministic binary-smoke contract: argument
validation and empty-collection handling resolve before any transport. The
GitHub Actions v4 "results" upload transport uses runner-provided
`ACTIONS_RUNTIME_TOKEN` / `ACTIONS_RESULTS_URL` and needs a real runner for an
end-to-end proof.

| ID | Built-binary scenario | Expected observable result |
|---|---|---|
| ART-01 | `artifact upload --name x` with no `--dir`/`--path`/`--file`. | Exit `2`; `upload needs --dir, --path, or at least one --file`. |
| ART-02 | `artifact download --name a --pattern 'b*' --dir d`. | Exit `2`; `use --name or --pattern, not both`. |
| ART-03 | `artifact download` with neither `--name` nor `--pattern`. | Exit `2`; message names the missing selector. |
| ART-04 | `artifact upload --name x --path '<empty-glob>' --if-no-files ignore`. | Exit `0`; `Uploaded x (0 files, 0 bytes)`; no transport attempted. |
| ART-05 | `artifact upload --name x --path '<empty-glob>'` (default `--if-no-files error`). | Exit `1`; `no files matched for artifact "x"`. |

### ART-06–ART-09: supporting artifact evidence, not binary scenarios

These IDs record release-relevant evidence owned by lower or live tiers. They
do not belong to the binary minimum gate, and direct package tests do not prove
CLI flag/env wiring, provider selection, or process exit-code wiring.

| ID | Supporting contract | Direct evidence | Explicit limit |
|---|---|---|---|
| ART-06 | Glob collection supports `**`, include/exclude patterns, a least-common-ancestor root computed from pattern bases, and opt-in hidden files. | `internal/domain/artifact/glob_test.go`; adapter upload implementations call the shared collector. | No built-binary assertion that `--path`/`--include-hidden` reaches this collector, and no transport proof. |
| ART-07 | GitHub and Forgejo adapter methods support pattern layout, merge-multiple, and a write-free zero-match result. | `internal/adapters/github/artifacts_test.go` and `internal/adapters/forgejo/runartifact_test.go`. The live tier proves only a named Forgejo upload/download round trip. | No built-binary pattern/zero-match assertion; the live round trip does not exercise those branches. |
| ART-08 | GitHub zip and Forgejo container entries such as `../escape` are confined and return an error wrapping `ErrValidation`. | `internal/domain/artifact/safe_test.go` plus both provider adapter test files. | `ExitCodeFromError` maps `ErrValidation` to `1`, but this evidence does not run the binary and therefore does not prove that process-level mapping. |
| ART-09 | The provider methods intentionally differ: GitHub download uses REST and can read an authorized foreign run; GitHub upload uses the v4 results service; Forgejo uses a current-run-scoped v3 runtime service and rejects a foreign `RunID`. | Provider adapter protocol/scope tests; live named round-trip evidence covers Forgejo only. | Does not prove CLI provider selection or flags, and there is no live GitHub artifact transport target in the lab. |

## VAL-*: Validation & policy gates

| ID | Scenario | Expected observable result |
|---|---|---|
| VAL-01 | `validate prerequisites --ref-type branch` with controlled fixtures for the other prerequisite checks. | The ref-type check fails and the command exits `1`. This is a composite gate; isolate its Git/provider collaborators rather than assuming a standalone offline ref-type verb. |
| VAL-02 | `validate tag format --tag 1.0.0` (no `v`). | Exit `1`; `Invalid tag format`. |
| VAL-03 | `validate auth registry` with an empty required `REGISTRY_PASSWORD`. | Exit `77`; `registry-password secret is required`. |
| VAL-04 | `validate workflow input-defaults` over FIX-04 literal vs expression default. | Literal → exit `0`; expression default → exit `1` with a `::error file=…,line=…::` annotation. |
| VAL-05 | `validate event-context` under a `pull_request` event with secrets in scope. | Refuses with the documented exit code; the message names the PR-context risk. |
| VAL-06 | `doctor` over FIX-02 (clean) / FIX-01 (missing) / FIX-03 (sigstore w/o id-token). | Clean → exit `0`, `[OK]` lines, no `[FAIL]`; missing/invalid → exit `1` with a `[FAIL]` line and concrete remediation (`id-token: write`). |
| VAL-07 | Malformed `artifacts.yml` (bad YAML / schema). | `config validate --artifacts-file <file>` → exit `78` (configuration), message points at the file. `doctor` over the same file → exit `1`: it intentionally aggregates every check failure to "N failing check(s)" (validation), so `78` is asserted against a direct consumer, not doctor. |

## CON-* / REL-*: Container & release domain through the CLI

| ID | Scenario | Expected observable result |
|---|---|---|
| CON-01 | `container login` with `REGISTRY_*` set, `$REGISTRY_AUTH_FILE` under temp. | Writes `{"auths":{"<reg>":{"auth":"<base64>"}}}` at `0600`; the password never appears in argv, stdout, stderr, or logs. |
| CON-02 | `container login` precedence: `$REGISTRY_AUTH_FILE` → `$DOCKER_CONFIG/config.json` → `~/.docker/config.json`. | The first set path wins; the dir is created `0700`. |
| CON-03 | `container ledger add` / `ledger merge` over a temp ledger tree. | The merged ledger reflects every added entry. Missing paths fail; an existing empty directory reaches missing-input validation (66), not positional-argument rejection, and creates no output. |
| CON-04 | `security report upload-sarif` against FIX-05 with `--category`. | The category is stamped into each run's `automationDetails.id`; the POST is gzip+base64; a `5xx` maps to `69`, `401/403` to `77`. |
| REL-01 | `release resolve metadata` with `VERSION`/`REPOSITORY`/`ARTIFACT_NAME`. | `$GITHUB_OUTPUT` gets `version=…`, `version-no-v=…`, `project-name=…`. |
| REL-02 | `release publish` / `release download-artifacts` against FIX-05 mock. | Release is created/updated; planned artifacts download; a missing release maps to `66`. |

## SEC-*: Security & safety

| ID | Scenario | Expected observable result |
|---|---|---|
| SEC-01 | Grep stdout/stderr/written files/`--log-level debug` for the token/password after a full `container login` / forge run. | Zero matches anywhere; secrets are never in argv, logs, outputs, or the on-disk auth config beyond the documented base64 auth blob. |
| SEC-02 | Secrets are accepted via env/stdin/file, not literal value flags. | Git commands use `--token-file <path>` or `--token-file -`; legacy `--token` forms refuse without echoing the value. Explicit input overrides ambient credentials, empty content supplies no token, and read errors do not fall back. Runner-issued environment tokens retain their issuing-server scope. |
| SEC-03 | FIX-08 hostile text through `--format github`/`gitlab` and `--json`. | Annotations escape `::`, `%0A`, `%0D`, newlines so input cannot forge workflow commands; JSON stays valid and escaped; no terminal control bleed. |
| SEC-04 | Archive-member traversal and explicit output destinations, exercised in owned fixtures. | Archive members such as `../escape` cannot escape the extraction root. Explicit output paths follow each command's path contract; the CLI is not a TMPDIR sandbox. The harness must put those destinations in test-owned storage and test applicable no-follow/file-type refusals. |
| SEC-05 | No implicit host state: run with a hostile `~/.docker/config.json`, global git config, and GPG home present on the (isolated) host. | Only the isolated temp env is read/written; user/system config is untouched. |
| SEC-06 | Shell-metacharacter inputs in refs, names, paths (FIX-11). | Treated as literal data or rejected; no shell command executes because of user data (no `sh -c` on untrusted input). |

## STAB-*: Stability & determinism

| ID | Scenario | Expected observable result |
|---|---|---|
| STAB-01 | Run the same read-only command 100× on identical state. | Exit code and output stable except documented timestamps. |
| STAB-02 | Concurrent runs across independent temp envs. | No cross-leak via HOME/XDG/auth config/sinks; outputs not corrupted. |
| STAB-03 | Panic boundary: trigger an unclassified internal fault. | Exits `70` with internal-error text on stderr; no Go default panic leak. |
| STAB-04 | Context cancellation / timeout against a controlled delayed loopback mock under HAR-05. | A cancel maps to `2`; a dependency timeout maps to `69`, not `70`, because a slow registry is not a bug. |
| STAB-05 | No-real-service posture (HAR-05). | No command reaches a real forge/publish/identity endpoint or uses ambient credentials/settings. Package-tool downloads are permitted only for public build inputs in isolated caches. |

## DIST-*: Documentation & distribution parity

| ID | Scenario | Expected observable result |
|---|---|---|
| DIST-01 | Compare `--help` / group help against `docs/cli-reference.md`. | Commands, flags, and defaults agree. Enforced by `TestDocsCLI_ReferenceInSync` + `just gen-cli-reference`. |
| DIST-02 | Workflow ↔ CLI parity: every `forge-ci <verb>` invoked in `.github/workflows/` resolves to a real command with the flags/env the workflow passes. | No drift between workflow call sites and the CLI surface. |
| DIST-03 | Version-metadata parity for a release-style build (ldflags injected) vs a bare `go build`. | A release build reports the real version; a bare build's `dev`/empty version must not mask drift in release smoke checks. |

## Minimum release gate

A candidate should not ship unless these groups pass on at least one supported
Linux architecture (isolated fixtures/caches, loopback mocks, fake secrets):

- `CLI-01`–`CLI-12`
- `OUT-01`–`OUT-06`
- `FORGE-01`–`FORGE-04`
- `ART-01`–`ART-05`
- `VAL-01`–`VAL-07`
- `CON-01`–`CON-04`, `REL-01`
- `SEC-01`–`SEC-06`
- `STAB-03`, `STAB-04`, `STAB-05`
- `DIST-01`, `DIST-02`

The remainder (100× stability, concurrency, large-input performance,
resource-limit handling, full arch/package matrix) is not run by any CI job.

## Traceability

| Source | Contract used by this plan |
|---|---|
| `internal/domain/errs` (`ExitCodeFromError`, `FromHTTPStatus`) | The exit-code ladder and HTTP-status mapping. |
| `cmd/forge-ci/smoke_test.go` and `smoke_cli_contract_test.go` | The in-repo smoke harness, including binary `ART-01`–`ART-05`. |
| `cmd/forge-ci/smoke_init_test.go` | Built-binary `init` from a local checkout, offline, for `CLI-11` and `CLI-12`. |
| `cmd/forge-ci/smoke_git_credentials_test.go` | Built-binary rejection of literal Git-token flags, file-input discovery and read-failure boundaries for `SEC-02`. |
| `test/live/conformance/artifact_test.go` | Opt-in named run-artifact round trip on Forgejo; not pattern or zero-match coverage. |
