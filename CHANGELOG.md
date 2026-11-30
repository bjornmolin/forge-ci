# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed

- **Breaking:** release jobs on every forge follow one pattern, `Stage:
  what (name, arch)`, with the stages Check, Prepare, Build, Images, Sign,
  Publish, Promote and Summary, held by `test/lexiconguard`. Renamed:
  - GitHub, the jobs inside the called workflows: `Build Go Project` and its
    Maven, npm, Gradle, Cargo, Android and Xcode siblings: `Build: Go`,
    `Build: Maven` and so on, the signed ones `Build: signed Android` and
    `Build: signed Xcode`. `Go SBOM`, `Cargo SBOM`: `Build: Go SBOM`,
    `Build: Cargo SBOM`. `Publish to Maven Central`, `to GitHub Packages
    (<type>)`, `to App Store Connect`, `to Google Play`: `Publish: Maven
    Central`, `Publish: GitHub Packages`, `Publish: App Store`, `Publish:
    Google Play`. `Build & Publish Snapshot NPM Package`: `Publish: npm
    snapshot`. `Generate`: `Prepare: changelog`. The jobs of
    `snapshot-images.yml`, until now shown by their IDs: `Images: plan`,
    `Build: artifact`, `Build: files`, `Images: build context`, `Images:
    build`, `Images: publish` and `Summary: snapshot images`.
  - GitHub, the calls of the pin check and of the engine build in release
    and snapshot workflows are named `Check` and `Setup`, so they read
    `Check / Check: Go build pins` instead of `resolve-bootstrap / ...`.
    `generate-changelog.yml` takes `pin-check-name`, so each call names
    its own pin check: `Check: changelog pins`, `Check: release notes
    pins`.
  - GitLab: `Images: build amd64`, `arm64`: `Images: build (amd64)`,
    `(arm64)`. `Build: export amd64`, `arm64`: `Build: export (amd64)`,
    `(arm64)`. `Prepare: version <family>`: `Prepare: version (<family>)`.
    `SBOM: <family>`: `Build: <family> SBOM`. `Publish: images`: `Promote:
    images`. The base stage jobs `Base: plan <stage>`, `Base: parent
    <stage>`, `Base: build <arch> <stage>`, `Base: publish <stage>`, `Base:
    sign and promote <stage>` and `Base: all promoted`: `Images: base plan
    (<stage>)`, `Images: base parent (<stage>)`, `Images: base build
    (<stage>, <arch>)`, `Images: base publish (<stage>)`, `Images: base sign
    and promote (<stage>)` and `Images: bases promoted`.
  - Forgejo and Arbinel: in `release-images.yml`, `Check: plan`, `Fetch:
    registry inputs`, `Build: image` and `Publish: image candidates`:
    `Images: plan`, `Images: fetch registry inputs`, `Images: build` and
    `Images: publish`. In `sign-and-publish-release.yml`, `Publish: images`:
    `Promote: images`. In `sign-container-images.yml`,
    `promote-base-container-images.yml` and
    `verify-base-container-images.yml`, `Validate helper trust
    coordinates`: `Check: signing coordinates`; `Sign container images`:
    `Sign: images`; `Promote base container images`: `Promote: base
    images`; `Verify base container images`: `Check: verify base images`.
    The examples' `Sign and publish: release` is `Publish: signed release`,
    and the base images example's `Plan:`, `Base:` and `Flavors:` jobs are
    `Images:`, `Sign:` and `Promote:` jobs.
  - A build's refused `working-directory` says what it expected and where
    to set it.

  Migration: only display names changed; job IDs, `needs:` keys, artifact
  names and the pull request jobs are unchanged. On GitLab, `needs:` and
  retries name jobs, so a policy or script that names a renamed release job
  (for example to retry `Publish: images`, now `Promote: images`) uses the
  new name; the pinned template's own `needs:` follow. A copied Forgejo
  release workflow may keep its old caller names, or take the examples'.
  Update any ruleset, dashboard or script that matches a renamed job.
- **Breaking:** the release summaries open with the verdict: the result,
  the first job that failed, the next step and a link to its section of
  [Failed release recovery](docs/failed-release-recovery.md). The jobs,
  release details and links are folded under it, and a target the plan
  does not run is no longer listed. On GitHub the release summary names
  the plan, the release request and final tag checks too, and the failed
  job is also an `::error` annotation; a stage call that ended before its
  summary job reported is a failed row of its own, `Prepare`, `Build` or
  `Publish`, so the verdict never reads success over a failed call. The
  release request has one report:
  `validate prerequisites --checks-file` hands its checks' outcomes to
  `report status prerequisites --checks-file`, which lists them first,
  instead of each writing a table of its own. GitLab adds `Summary: release
  failed`, a `.post` job that runs `when: on_failure` and points at the
  pipeline's first failed job. Its rows read the stage names: `Version
  Bump` is `Prepare: version, release commit and tag`, `Containers` is
  `Images: build and publish`, `Forge Release` is `Publish: release`,
  `Sign Images` is `Sign: images`, `Promote Image → final`, `dev`,
  `staging` and `release` are `Promote: release`, `dev`, `staging` and
  `production`, the names of the promotion jobs.

  Migration: a script that reads the summary text, such as the `# Release
  Summary` heading, the `## Job Status` table or `# 📋 Release
  Prerequisites Validation Report`, reads the new headings. `validate
  prerequisites` without `--checks-file` writes its table as before, under
  `## Release request checks`. A GitLab policy that lists the release jobs
  adds `Summary: release failed`.
- **Breaking, GitHub:** the release has fewer calls, so a Go service's run
  lists 58 rows instead of 66. The four calls of
  `release-images-promote.yml` are one, `Promote`: its new `ladder` input
  runs `dev`, `staging` and `production` in turn after the first stage,
  each its own job with its own environment, rollback and journal, after
  one `Check: promotion event`. Its pin check is `Check: image promotion
  pins`, its first stage `Promote: <stage>`. A rung that ended before its
  steps, such as one whose environment approval was rejected, is named in
  the release summary as the rung that failed. The changelog and the
  release commit message come from one `Prepare: changelog` call:
  `generate-changelog.yml` takes `commit-message-file` and writes both. The
  summary jobs say whose they are: `Summary: release`, `Summary: prepare`,
  `Summary: build`, `Summary: publish`, `Summary: snapshot`, `Summary:
  snapshot build`, `Summary: snapshot publish`, and on Forgejo and Arbinel
  `Summary: release` and `Summary: snapshot images`.

  Migration: the orchestrator's inputs are unchanged. A ruleset or
  dashboard that matched `Promote: immutable release / Promote: images to
  release`, `Promote: dev` and the other rungs, `Prepare: commit message`
  or a bare `Summary` matches the new names.
  The journal artifacts keep their names. A copied Forgejo release workflow
  may keep `Summary`, or take the examples' `Summary: release`. A direct
  caller of `release-images-promote.yml` needs no change: without `ladder`
  it promotes its one stage as before.

### Fixed

- The runtime image publication refused every layout an earlier attempt of
  its run built, so re-running only a run's failed jobs always failed
  publication. It now admits a layout of any attempt of the same run and
  commit, under that attempt's own tag; another run or commit is refused.
  A failed runtime image build no longer needs re-running whole.
- A child tool that failed for a reason its own error does not name, such
  as a `buildah build` whose download step failed, ended `validation
  failed`. It now ends `tool failed`. The exit code stays 1; a status,
  checksum or signature the tool refused is still a validation failure.

## [0.94.7] - 2026-11-30

### Added

- Add the final GitHub stage and hosted image evidence
- Add resolved image plans and private parent fetch

### Changed

- Record checksums for the trivy and signing fixes
- Pin the black-box suite to its 2026-11-29 main
- Let GitHub cells take the lint images the prepare pulled
- Order and space the engine rerun report for lint
- Record checksums for the layout metadata error
- Record checksums for the GitHub kaniko path fix
- Build each GitHub cell's settings in one helper
- Run one visibility of the GitHub cells
- Record checksums for the layout help fix
- Keep run logs for 5 days
- Record checksums for the GitLab scan report fix
- Record checksums for the GitLab export fix
- Record checksums for the npm SBOM fix
- Record checksums for the review fixes
- Record the swap, stage pointer and command changes
- Build bootstrap images for the pool's architectures
- Install image tools from release binaries
- Update mise to 2026.11.14
- Post the PR check results comment by default
- Record checksums for the two small fixes
- Name the current contract and how to prepare it
- Pin forge-lab-contract v0.95.2
- Show how to add a scenario and recover a killed run
- Update forge-lab-contract to v0.95.0
- Check engine checksums in Forgejo and GitLab self-builds
- Record checksums for the rewritten tip
- Make release runs readable
- Build the Forgejo signer and job images as custom images
- Retire record-release-image
- Run GitHub release images through build, sign and promote
- Describe and plan GitHub release image jobs
- Publish runtime images through the shared publisher
- Sign release images under per-image evidence controls
- Build every forge's images on the shared path
- Restore producer artifacts and plan image contexts
- Build base stages per lifecycle call and architecture
- Pass opt-in build secrets to release image builds
- Admit a scan severity threshold on every forge
- Promote release images to named stages with aliases
- Leave base layers out of layouts and mount them at push
- Record the trivy databases in scan evidence
- Move Forgejo release images onto shared build and publish
- Retire the legacy plan, ledger and validate paths
- Update nanolinter to 0.94.16
- Update gommitlint to 0.94.5

### Fixed

- Retry every failed tool download
- Keep the runner's OIDC token for keyless image signing
- Say why a trivy scan failed
- Log a GitLab without the findings API, not not-covered
- Keep a failed engine build's job logs before its rerun
- Rerun a failed engine build whole, not its failed jobs
- Say which layout metadata disagrees, and why
- Say why hosted image evidence could not be kept
- Give every hosted GitHub trial an evidence directory
- Give GitHub kaniko builds relative output directories
- Verify every GitHub release image with the checkpoint oracle
- Give the workspace demo GitHub tag variants
- Start no GitHub cell once the checkout moves
- Lint hello-ios with the core Nanolinter flavor
- Refuse a job image missing from local storage
- Say where release image layouts may go
- Write one GitLab scan report a publication
- Name the Forgejo cargo image repository without jq
- Hold the scratch default branch at main
- Build the Forgejo cargo layouts from the workspace
- Give the export commands the registry user
- Install the SBOM tool without install scripts
- Show image signing and final promotion in the summary
- Stop passing the Cosign key to the publish stage
- Include platforms in the base input id
- Name each promotion journal per publication
- Upload container scans to Code Scanning again
- Keep the run's CLI for 2 days
- Refuse branch names that are release aliases
- Refuse image contexts without build output
- Move image release tags only forward
- Write the stubs parallel tests run under ForkLock
- Write stubs under ForkLock to avoid ETXTBSY
- Skip consumer dev-tool installers by default
- Hold only called workflows to explicit needs gates
- Raise the release archive cap to 1024 MiB
- Read a consumer's release files at the consumer bound
- Seed a GitHub engine history before pushing HEAD
- Refuse GitHub container images without a Cosign signer
- Avoid overflow at the maximum backoff
- Bound cleanup and honor probe cancellation
- Select endpoints with LAB_ENDPOINTS on Contract v0.95.3
- Register every scenario one way
- Hold the lab contract lock for the run
- Create scratch repositories through the lab lifecycle
- Fail the checksum check without a build or record
- Run final sequence variants side by side
- Report preinstalled buildah without undefined helper
- Adopt final-engine blob stage regressions
- Adopt final-engine blob evidence regressions
- Drive the hosted final sequence from the entry tests
- Make hosted recovery acceptance rerun-aware
- Gate consumer trials on scope, auth and warm handoff
- Cover final stage roots, sequence and native evidence
- Cover final source, variables, release and artifacts
- Cover final cleanup and package cleanup
- Cover hosted image evidence, outputs and signatures
- Verify hosted image outputs and restore checkpoints
- Describe the hosted recovery workflow and its jobs
- Own base reuse campaigns and admin inputs in trials
- Require observed GitLab acceptance, reports and reuse
- Share one lab cosign key and base route across trials
- Explicitly write pinned promotion tags
- Keep promotion evidence when a transfer fails
- Validate combined lifecycle and publication fixes
- Check engine checksums in CI, not in unit tests
- Record the built engine in strict behaviour sandboxes
- Use scoped subjects in pin reachability fixtures
- Build the release signature helpers on Linux only

### Removed

- Remove a package version a killed run left before a release
- Remove the unused architecture cache
- Remove the commands the shared path replaced
||||||| parent of ce5b077fe (fix(container): publish layouts of any attempt of the run)
- On GitLab, `Images: publish` of more than one image or platform failed
  its artifact upload: GitLab takes one `container_scanning` report a job.
  The publication now writes every finding into one
  `gl-container-scanning.json`, each naming its image.
- On GitLab, a `container release-images plan` in the export commands
  refused the project's own registry for want of a registry user. The
  export jobs now set `REGISTRY_USER` to the job token's user, as
  `Images: plan` does.
- The npm Build SBOM tool installs without running its dependencies'
  install scripts. One of them downloaded a prebuilt native module from
  GitHub during the consumer's build.
- `docs/flows.md` listed `:release` as the last image promotion rung. The
  reserved `release` stage writes the final tags first; the named stages
  `dev`, `staging` and `production` follow and move `stage-<stage>`
  pointers.
||||||| parent of 744e0b851 (fix(errs): class an unread tool failure as a tool failure)
- The runtime image publication refused every layout an earlier attempt of
  its run built, so re-running only a run's failed jobs always failed
  publication. It now admits a layout of any attempt of the same run and
  commit, under that attempt's own tag; another run or commit is refused.

## [0.94.5] - 2026-11-24

### Added

- Add release-policy fork:WORD for a fork's builds

### Changed

- Refresh binary sums
- Take a fork's release policy from its tags
- Write from a local checkout, by tag or commit
- Name the fork policies a tag list holds
- Name the parent fetch verbs fetch-inputs
- Fold setup-buildah into setup-image-builder
- Rename runtime-publication to runtime-images
- Call an organization's copy of Forge CI a fork
- Give a fork its defaults example
- Tell own pipelines by trigger, not a name list

### Fixed

- Never follow a link out of the exported tree
- Report a Forgejo Buildah trial without a build pool
- Let a fork release itself on Forgejo
- Write the borrowed-objects file through the stage root

### Removed

- Remove snapshot-images context
- Remove base-images freshness and import
- Remove the layout input commands
- Remove image push, manifest push and verify
- Remove ref canonical, name and platform
- Remove six helpers no workflow calls

## [0.94.4] - 2026-11-24

### Changed

- Refresh binary sums
- Record the checksums of this tree
- Skip a regex example in the link check
- Keep GitLab merge request runs as demos
- Match the isolation rules and token scope
- Let package-retention.yml delete when asked
- Say what a build's code can see of DEPENDENCY_ secrets
- Check the caller's release isolation in prepare
- Check the caller's release isolation in the orchestrator
- Say why an image should not rebuild the artifact
- Take the layer's binary from the runner's cache
- Cache verified crate downloads without Node
- Give each input one name on all forges
- License a mirror's mise.lock
- Take the release repository from the remote
- Run the black-box suite for pull requests
- Hold a mirror's own entry points to the examples
- Name the project's job Build and test
- Post PR check results as one comment
- Take Forge CI from the pinned runtime image on PRs
- Compact the overview and list the change's commits
- Post PR check results as a request comment
- Simplify pull request checks and report per forge
- Update gommitlint to 0.94.3
- Update nanolinter to 0.94.13
- Clear the linter findings in the existing code

### Fixed

- Separate releases with a blank line
- Close three ways past the secret job check
- Allow pinned third-party actions without secrets
- Shape release fixtures for the isolation check
- Clean staging in the lifecycle
- Tighten release job and image rules
- Hold release workflows to the isolation rules
- Rewrite only the CI wiring of a consumer
- Push a GitLab consumer's tree as committed
- List only consumer-callable units under RUN BY
- Keep the lint checkout's modes closed

## [0.94.3] - 2026-11-20

### Changed

- Consolidate verified native base lifecycles
- Update gommitlint to 0.94.1
- Bootstrap source builds and document opt-in self-release
- Fetch verified parents directly on native builders

### Fixed

- Retry artifact file uploads with bounded backoff
- Explain anonymous and scoped parent pull denials
- Strengthen release read-back and scenario admission
- Bind publication to reviewed full branch refs
- Validate author settings before release side effects
- Retain publication authority across builder cleanup
- Normalize helper URLs and bound artifact finalization

## [0.94.2] - 2026-11-18

### Fixed

- Publish runtime images on GitHub release publication

## [0.94.1] - 2026-11-18

### Changed

- Disable tests for initial rel
- Pin the squashed black-box main
- Initial commit

[0.94.7]: https://github.com/diggsweden/forge-ci/compare/v0.94.5..v0.94.7
[0.94.5]: https://github.com/diggsweden/forge-ci/compare/v0.94.4..v0.94.5
[0.94.4]: https://github.com/diggsweden/forge-ci/compare/v0.94.3..v0.94.4
[0.94.3]: https://github.com/diggsweden/forge-ci/compare/v0.94.2..v0.94.3
[0.94.2]: https://github.com/diggsweden/forge-ci/compare/v0.94.1..v0.94.2
[0.94.1]: https://github.com/diggsweden/forge-ci/compare/v0.93.2..v0.94.1

<!-- generated by git-cliff -->
