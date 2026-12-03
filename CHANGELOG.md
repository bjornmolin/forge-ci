# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.95.0] - 2026-12-03

### Added

- Add a capped exponential backoff
- Add advisory restricted-profile checks
- Support scoped Medium preflight
- Add forge-ci pin to move a consumer's pin

### Changed

- Temporarily skip the self-release gate
- Require the published suite for releases
- Regenerate checksums for rebased retries
- Give hello-go-service a GitLab release build
- Take event=lifecycle in just demo
- Complete the Contract v8 Kubernetes cutover
- Refresh checksums after live fixes
- Configure the rootless Buildah job image
- Pin the suite matching the CLI surface
- Record checksums after the non-root default
- Drop the forced 65532 user from GitLab self-build and trials
- Run as a non-root user by default
- Give GitHub container jobs the runner's user
- Record checksums after the restricted-pool fixes
- Fill a Forgejo consumer's runtime images
- Run on OpenShift restricted pools
- Run the build jobs on the container pool
- Derive the settings from Checks
- Record checksums for the shared-path cleanup
- Check CI calls and one forge-ci pin
- Let --working-dir alone choose the project

### Fixed

- Discover GitLab-only consumer pins
- Revoke GitLab demo comment credentials
- Cancel an interrupted run only once its next job runs
- Build again when a base image registry is unreachable
- Wait out a minute-long outage in tool downloads
- Retry GitHub job log fetches and name lost evidence
- Read the GitLab release include on tags only
- Scope a lab demo to its own forge
- Run the Forgejo lifecycle as a demo
- Run the GitLab and GitHub lifecycles as demos
- Reject null GitLab routing job entries
- Verify the exact GitLab Kaniko registration
- Carry the admitted GitLab builder tag into release policy
- Adopt Contract v8 and route GitLab Kaniko by profile
- Honor digest-pinned Buildah job images
- Clean incomplete archives and report blocked runs
- Check lab headroom before image preparation
- Build rootless in the Buildah job image
- Build with umask 022
- Build Java and Go releases in the runtime images
- Build with the image's Go when go.mod names it
- Let profiled pools decide the demos' job user
- Send image builds to the build pool
- Run ssh without a passwd entry
- Work on non-root pools
- Run as any UID in group 0
- Link compares on the repository's own forge
- Port the ledger scenarios to release-images
- See the GitLab release script and signer in RUN BY
- Give each pinned checkout its pin's object format
- Scrub every credential the GitLab layer guards

### Removed

- Delete container build --mode push-by-digest
- Delete 29 commands the shared paths replaced

## [0.94.8] - 2026-12-01

### Changed

- Dispatch preflight modes from one switch and a table
- Record checksums for the lint fixes
- Split the bump plan into its steps
- Split preparing a live directory into its steps
- Split resolving and publishing a live image
- Split the GitHub cells run into its steps
- Name repeated strings by what they mean
- Separate statements as wsl requires
- Gofmt the files the format gate refuses
- Record checksums for the refactors on the new main
- Run the hosted GitHub cells from Go
- Prepare a live directory from Go
- Publish the live job images from Go
- Create the GitHub trial evidence directory in Go
- Leave forge package type checks to the deploy command
- Write and join the version patches in the engine
- Refresh suite coverage and pin guidance
- Use standard cloning and parsing helpers
- Use the domain platform parser directly
- Share Go and Cargo artifact discovery
- Share operation defaults and name resource limits
- Record checksums for the runtime layer order
- Copy the templates and engine after the tools
- Record checksums for the attempt and tool-failure fixes
- Pin the black-box suite to its release-readability tests
- Fold release promotion and changelog calls
- Open release summaries with the verdict
- Name release jobs by one stage vocabulary

### Fixed

- Settle the remaining small golangci findings
- Log the web address of each awaited Forgejo run
- Let the live harness read the embedded default
- Accept a server URL with a trailing slash in every preflight
- Run package retention on the layer's verified engine
- Drop the blob-stage tree check on an unreachable commit
- Standardize test names by area and behavior
- Name runtime signing failure cases
- Simplify helpers and compare restored blob contents
- Install jq where the bootstrap runner has none
- Drop conflict leftovers from the 0.94.7 section
- Class an unread tool failure as a tool failure
- Publish layouts of any attempt of the run
- Drop an unused gosec directive from the headroom test
- Refuse a full round without disk headroom
- Give the snapshot diagnostic its registry password
- Refuse a lane run its credential cannot last
- Ask GitLab again for a pipeline list it left unanswered
- Read an unset admin setting from the embedded policy

### Removed

- Remove redundant export forwarding
- Remove redundant image plan forwarding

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


<!-- generated by git-cliff -->
