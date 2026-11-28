<!-- SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government -->
<!-- SPDX-License-Identifier: CC0-1.0 -->

# Live test ownership

- `internal/livetest` (relative to this directory): the code the live tests
  share, and the live tests that have no other home. `rawref` reads forge
  state straight from the forge's API, without the product's code, so a test
  can check the product against it. `probes` holds the scripts tests run
  inside forge jobs, and `testdata` the lab target files. Its commands:
  `preflight` checks a run's inputs before anything is built, `demoadmin`
  lists and deletes demos, `credentialproxy` limits a probe job to lab hosts,
  and `probejson` reads tokens and registry credentials inside a job, where
  there is no `jq`, and checks what they may write.
- `conformance`: shared provider scenarios and their layer fixtures.
- `githubconsumer`: hosted GitHub consumer scenarios.
- `fixtures/consumers`: consumer recipe projects.
- `fixtures/adapters/generic-cli`: actual-source adapters and their offline tests.
- `fixtures/oracles/maven-reactor`: downstream oracle of the reactor fixture.
- `fixtures/services`: installed-package oracle and inputs.
- `fixtures/development/rust-development`: four-role development receipt fixture.
- `fixtures/development/maven-reactor`: parent POM, library and application reactor.
- `fixtures/libraries/gradle-jvm`: Gradle library producer and its fresh
  downstream consumer build.
- `evidence.txt`: the hand-maintained evidence overlay of the testing matrices.

Ordinary `go test ./...` runs untagged support and fixture tests; the `live` tag
gates scenarios. To compile tagged owners without executing their TestMain or
scenarios, use this command from the repository root:

```sh
go test -tags=live -exec=/bin/true ./test/live/internal/livetest/... \
  ./test/live/conformance ./test/live/githubconsumer \
  ./test/live/fixtures/adapters/generic-cli/...
```

This is compilation evidence, not live proof.

Live execution stays behind the guarded launcher in `scripts/ci`; see
[testing](../../docs/testing.md) and [live runs](../../docs/live-runs.md).
Production planners, adapters and CLI remain under `internal` and `cmd/forge-ci`.

## Blob acceptance fixtures

The `internal/livetest/githubblob*` tests cover blob reuse, exact restored bytes,
retention, bounded failure evidence and staged repository lifetime guards.
From the repository root, run the provider-free regressions with:

```sh
node --test .github/actions/upload-blob-store/*.test.cjs
go test -race ./internal/adapters/github -run 'TestBlobActionRetention|TestUploadRunArtifact_Retention'
go test -race ./test/live/internal/livetest -run 'Test.*Blob'
```

The staged fixture binds only engine
`4dd846a274b6134e729bb130865e8a692de8c87d`, its recorded canonical checksums and
reviewed workflow event inventory. Its fixed canonical builder is
`ghcr.io/hanklankorg/cp2-forge-ci/forge-ci-runtime-go-1.27@sha256:af3cbd457e4ede021b83f67fc085f1fda6d591698501041fdc29bbc8fd34c7a3`.
This d02-derived tool image reproduced both final canonical files offline; it is
not a final-source runtime image. Live execution still requires public image
availability, fresh authenticated cold-module preparation for the exact root
locks, native artifact delivery, hosted lane release and parent launch approval.
No host-cache shortcut or engine/builder override is admitted. These offline
checks do not authorize a launch or establish hosted acceptance.

Historical hosted run `45961091699` proves its own f30 engine/action/controller
snapshot and requested one-day retention, not final4dd blob acceptance or hosted
repository-cap enforcement. The approved builder binding does not admit a later
live run; the compile-only command above is not a launch.
