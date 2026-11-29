# GitHub shared release images

The release orchestrator and `publish-container.yml` use one native lifecycle:
`release-images-build.yml` → `release-images-sign.yml` →
`release-images-promote.yml`. Builds export OCI layouts without registry-write
or signing authority. The aggregate publisher admits **all** declared layouts
before publishing any candidate. Mandatory internal inventories and vulnerability
reports are independent of optional public SPDX/CycloneDX output.

## Direct image API

`publish-container.yml` requires the full `release-sha`, original `source-ref`
and `source-ref-type` (`branch` or `tag`), exact `image-repository`, approved
`forge-ci-sha`, digest-pinned runtime images and `canonical-delivery-json`.
Canonical delivery carries the original successful producer's artifact ID/name,
run ID/attempt and engine repository/commit. It is verified before the CLI runs.

Build policy includes `container-file`, `context`, `target`, `platforms`, literal
`build-args`, explicit build-secret names and `binary-paths`. Binary paths name
regular files in the retained runtime image; extraction does not rebuild a stage.
Outputs use separate `<name>-binaries-<arch>` artifacts and disjoint layout roots.
Producer artifacts carry their names and working directories into the shared
context restorer. Explicit `context-artifact` requires its independently supplied
`context-digest`.

Linux amd64 and arm64 run natively with Buildah or admitted digest-pinned Kaniko.
Kaniko refuses build secrets. Parent-fetch credentials are confined to the fetch
job; consumer execution receives verified secret-free inputs, never registry
credentials. Publisher and signing credentials remain in their own jobs.

Semver tags use release planning. Other tags and branches use source-publication
planning: immutable `source-<full-commit>-<ref-identity>` finals and matching staging
candidates, with the sanitized original ref as the admitted moving pointer.
The plan retains source ref/type and full commit; each native consumer checks the
independently retained source SHA. Reserved release/staging/source pointer names
are refused, and so is a name shaped like a release alias, such as `v1`, `v1.2`
or `2`, or the `latest` channel, with or without an image's suffix: a stable
release moves those tags.
Publish from `v1-maintenance` or `release/v1` instead. Provenance retains the original git ref independently of ledger scope.

`push-image: false` still admits and scans the complete native layout set via
`release-images publish --validate-only`. It retains scan reports and separate
binaries without publication, a publication ledger, signing or promotion.

Current outputs are the planned `image-reference`, `publication-scope`, published
`image-digests`, and verified `checkpoint-artifact`/`checkpoint-digest`.
The planned reference does not imply publication; successful workflow completion
is required. Named promotion takes the checkpoint and independently retained
digest, source repository and scope (`release-tag`), and canonical delivery.

## Checkpoint and signing order

The orchestrator verifies the publication handoff and creates an image-subject
SLSA statement as a release attachment. File assembly, checksums and configured
file signing complete before image signing starts. The image signer verifies
independently retained publication and file-checkpoint digests, stages private
copies, and locates the statement through the verified assembly's declared
attachment path. It validates the exact subjects and source repository, ref and
commit against the admitted release and uses the original file-signed attachment
bytes without regenerating dependency metadata.

Each image has explicit signing, SLSA and analyzed-SBOM controls, including
recursive signing. Requested signing failures block promotion. Explicit unsigned
policy succeeds without loading a signing key. Direct image-only calls generate
provenance from their actual ledger and exact source commit timestamp; they do
not claim a file-signing checkpoint.

Producer-context digests computed after download prove copy integrity, not
independent producer authentication. Independently supplied context digests and
retained plan/publication/checkpoint digests are verified separately.

## Promotion and recovery

Final promotion uses reserved stage `release` in the build repository and its
release environment. This stage forbids a destination override. Named `dev`,
`staging` and `production` follow successful predecessors and their configured
environments. Named pointers use `stage-<alphanumericstage><image-suffix>` and
retain immutable destination tags and evidence. Destination hostname validation
precedes destination credentials.

Cross-repository copies include evidence for the index and all image/index
descendants, with deduplication and a bounded subject walk. Only a 404 while
discovering an optional source Cosign tag is absence; later blob or destination
write 404s fail promotion. Local registry tests cover all four source/destination
referrers-API modes and retry without advancing a failed pointer. Upstream
referrers pagination remains a limitation.

Each helper serializes its destination/stage, retains a promotion journal, and
attempts journal-bound rollback after failure. Safe deletion can be refused where
a registry only supports deleting a shared manifest; recovery retains the
immutable release. Journals are uploaded even after failure. Candidate cleanup
runs after the configured ladder succeeds.

## Cache status and validation

Registry layer caching is not exposed by this GitHub entrypoint. Private-cache
materialization is a deferred runtime feature. No cache credentials are forwarded
to builders and no private-cache support is claimed. An optional public read-only
cache policy requires an approved shared runtime primitive before integration.

Local unit, CLI, workflow-shell and registry checks are not hosted acceptance or
provider conformance evidence.
