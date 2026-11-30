# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- [Reading a release run](docs/reading-a-release-run.md): the job names,
  their order on each forge, and where to look when a job fails.
  [Verification](docs/verification.md#three-kinds-of-signing) has one table
  of the three kinds of signing: the release request, the bot's release
  commit and tag, and the release's files and images.

### Changed

- The live launcher keeps run logs for 5 days, not 30.
- `just test-live-github-cells` takes `visibility=public` or `private` to run
  that visibility of each cell alone.
- The live prepare refuses a `job-image=` not in local storage before it
  builds anything; it failed at the image's publication after every build.
- **Breaking:** an image build input is refused before the build when its
  upload holds no output with content: a JAR or WAR for Maven and Gradle, a
  file for Go and Cargo, a package for npm. A `--context-inputs-json` mapping
  now names each input's `type`, which replaces `unpack-npm`.
- **Breaking, GitHub:** `publish-container` refuses to publish from a branch
  or tag named like a release alias (`v1`, `v1.2`, `2`) or `latest`, also
  with an image suffix, which overwrote the tag a stable release moves.
  Rename such a branch, for example to `v1-maintenance`.
- **Breaking:** signing with a GPG key where memory can be swapped out
  warns and signs by default; it refused before. Set
  `enforce-swap-protection: true` to keep refusing.
- **Breaking:** the image promotion ladder moves `:stage-<stage><suffix>`
  pointers, such as `:stage-dev` and `:stage-production-go`, instead of
  `:dev` and `:staging`. Deployments that pull the old pointers switch to
  the new names.
- **Breaking:** removed CLI commands: `container base-images
  authenticate-parent`, `container build-push-oci-image`, `container
  extract-npm-tarball` (now `artifact extract-npm-tarball`), `container
  ledger rollback`, `ledger sign`, `ledger validate-digests`, `container
  materialize-build-secrets`, `container multiarch-image` with `assemble`
  and `build-arch`, `container platform-plan`, `container release-images
  build-prepared` and `validate`, `container runtime-images
  download-digests` and `matrix`, and `container validate artifacts`,
  `containerfile` and `release-context`. Added: `artifact
  extract-npm-tarball`, `container base-images authenticate-promoted`,
  `container release-images describe` and `direct-plan`, and `setup
  parent-pull`.
- The GitHub release summary lists image signing and the final image
  promotion, so a failure there names its step. `report release` takes
  `--sign-images-result` and `--promote-final-result`.
- **Breaking, GitHub:** `release-publish-stage.yml` no longer declares
  `RELEASE_COSIGN_PRIVATE_KEY` or `RELEASE_COSIGN_PASSPHRASE`; none of its
  jobs signs. A direct caller that passes them drops them.
- The base images example planner includes the platforms in each input ID,
  so adding a platform builds new bases instead of reusing the old ones.
  Every base is rebuilt once. Projects with a copy of `base-plan.sh` apply
  the same change.
- **GitHub:** the image promotion journal artifact is named
  `release-image-promotion-<stage>-<run_id>-<run_attempt>-<checkpoint>`. Two
  promotions of one stage in one run shared a name, and the second failed
  after moving its tags, losing its rollback record.
- GitHub keeps the run's Forge CI CLI for 2 days instead of 1, so an
  environment approval of an image promotion may come up to 2 days after the
  run started.
- GitHub image releases upload each container scan to Code Scanning again,
  as `container-scan-<name>-<arch>`, when `CODE_SCANNING_TOKEN` is passed.
  A refused upload is a warning: the scan has already gated the release.
  The SARIF files are kept in the `<artifact-name>-scan-reports` artifact.
- An image build context handed over on Forgejo (`context-artifact`) or
  GitLab (`image-context/`) is refused when no file in it has content.
  GitLab now verifies `image-context/` by digest and refuses links in it, as
  Forgejo does.
- Image release tags only move forward. A promotion that runs, or is rerun,
  after a newer release's no longer moves a major alias or channel tag such
  as `:v1` or `:latest` away from the newer release. To move one back on
  purpose, see [flows](docs/flows.md#moving-release-tags-only-move-forward).
- **Breaking, Forgejo:** `setup-toolchain` no longer runs the consumer's
  dev-tools installer (`scripts/dev/install-dev-tools.sh`, or
  `install-go-dev-tools.sh`) by default: `install-dev-tools` is now `false`.
  A job gets the tools its mise config installs, as on GitHub and GitLab.

  Migration: a job that runs a tool its installer builds sets
  `install-dev-tools: 'true'`. A job that already sets `'false'` behaves as
  before.
- GitHub release and snapshot jobs are named `Stage: what (name, arch)`,
  with the stages Check, Prepare, Build, Images, Sign, Publish, Promote and
  Summary. Renamed:
  - `Setup: check pinned inputs` in a release, snapshot, build, publish or
    SBOM workflow: `Check: <workflow> pins`, such as `Check: release pins`,
    `Check: Go build pins` and `Check: production promotion pins`.
  - `Build: <artifact> (Go)` and its Maven, npm, Gradle, Cargo, Android and
    Xcode siblings: `Build: Go`, `Build: Maven` and so on. `Build:
    <artifact> SBOM`: `Build: Go SBOM`, `Build: Cargo SBOM`.
  - `Publish: <artifact> to GitHub Packages`, `to Maven Central`, `to the
    App Store`, `to Google Play`, `to Central snapshots`: `Publish: GitHub
    Packages`, `Publish: Maven Central`, `Publish: App Store`, `Publish:
    Google Play`, `Publish: Maven Central snapshots`.
  - `Build and publish all release image candidates`: `Images: build and
    publish`. The unnamed `plan`, `fetch-inputs`, `build`, `public-sbom`,
    `publish` and `validate-only` jobs of `release-images-build.yml`:
    `Images: plan`, `Images: fetch registry inputs`, `Images: build`,
    `Images: public SBOM`, `Images: publish`, `Images: check without
    publishing`.
  - `Sign: images after verified release checkpoint`: `Sign: images`; its
    `checkpoint` and `sign` jobs: `Sign: verify release checkpoint` and
    `Sign: image (<image>)`. `Sign: release files (GPG)`: `Sign: release
    files with GPG`.
  - `Publish: immutable image release and moving aliases`: `Promote:
    immutable release`. `Publish: images to dev`, `to staging`, `to
    release`: `Promote: dev`, `Promote: staging`, `Promote: production`.
    The `gate` and `promote` jobs of `release-images-promote.yml`: `Check:
    <stage> promotion event`, `Promote: images to <stage>`.
  - `validate-test-selections` of the build stage: `Check: test
    selections`.
  - Forgejo examples: `Build: release images` is `Images: build`.

  Migration: only display names changed. Job IDs, `needs:`, stage names
  (`release` stays the reserved immutable stage), artifact names and the
  pull request orchestrator's job names are unchanged. Update any ruleset,
  script or dashboard that matches a release job by its old name; a copied
  Forgejo release workflow may keep its old name. The full table is in
  [GitHub release job names](docs/github.md#release-job-names).
- A refused release check says what it expected, what it got and what to
  do next: the canonical engine identity gates, the pin checks, the
  release-commit checks of the image workflows, a non-Cosign
  `sign.method` for images and an immutable image tag that already serves
  another digest. Each refuses exactly what it refused before.
- The runtime images install yq, publiccode-parser, cyclonedx-gomod and
  cargo-cyclonedx from their SHA-256-pinned upstream releases instead of
  compiling them. A scan now reports the Go standard-library findings of
  each upstream build, a CRITICAL one in publiccode-parser among them; with
  `enforce-vulnerabilities: true` an unapproved CRITICAL finding blocks.

### Fixed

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

[0.94.5]: https://github.com/diggsweden/forge-ci/compare/v0.94.4..v0.94.5
[0.94.4]: https://github.com/diggsweden/forge-ci/compare/v0.94.3..v0.94.4
[0.94.3]: https://github.com/diggsweden/forge-ci/compare/v0.94.2..v0.94.3
[0.94.2]: https://github.com/diggsweden/forge-ci/compare/v0.94.1..v0.94.2
[0.94.1]: https://github.com/diggsweden/forge-ci/compare/v0.93.2..v0.94.1

<!-- generated by git-cliff -->
