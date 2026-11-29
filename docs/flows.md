# Artifact and image flows

How a thing you declare becomes a thing you release. This page explains the
two flows that carry build output through the pipeline: **run artifacts**,
which move files between jobs, and the **image ledger**, which moves container
images from build to signature to final tag.

## Orientation

Two things are called "artifact":

- the **declared artifact**: what you list in `.forge-ci/artifacts.yml`, such
  as a JAR, a binary or a container image;
- the **run artifact**: the temporary storage that carries files between the
  jobs of one run. `forge-ci artifact upload` and `download` handle it. The
  forge's retention policy decides how long it lives.

Container images do not travel as run artifacts. Each image goes to a registry
as soon as it is built, and the jobs pass a **ledger** instead
(`release-images.json`): a note that the image at digest `sha256:abc...` should
become `v1.2.3`. Where a separate job signs, the signer checks the ledger
against the registry and against the release tag it was given, so a note
asking for `v9.9.9` during the `v1.2.3` release is refused. Promotion moves
tags; it never rebuilds an image.

## How it works

### The artifact inflow

The chain is **declare, plan, build, upload, download, consume**.

1. You write `.forge-ci/artifacts.yml`. If it is absent and the repository has
   exactly one root ecosystem manifest (`pom.xml`, `go.mod`, and so on), an
   equivalent declaration is derived in memory.
2. The declaration is parsed strictly, so an unknown key or a typo fails,
   and turned into a JSON plan.
3. Every later job reads the plan, not the YAML. The plan names each run
   artifact once, so a build job and a publish job agree on its name.
4. Build jobs upload their output under those names. Downstream jobs, such as
   container build, SBOM, sign, release and publish, download them.

The transport depends on the forge:

| Forge | How run artifacts move |
|---|---|
| GitHub | One ZIP blob per artifact, in the run's artifact store |
| Forgejo | Each file on its own, through Forgejo's artifact API |
| GitLab | The runner's native `artifacts:` and `needs:` in the job YAML |

On GitHub and Forgejo, `forge-ci artifact download` refuses absolute paths,
`..`, backslash separators and symlinks, and files over 5 GiB. On GitLab the
runner extracts the files itself.

### Two kinds of image, two lifecycles

`container` groups image commands under three names:

| Group | Images | Addressed by | Lifecycle |
|---|---|---|---|
| `release-images` | what a release publishes | the release tag | staging → final + moving, with rollback |
| `base-images` | what those are built **FROM** | a content hash, `base-input-id` | staging → immutable final, plus retention |
| `ledger` | the record of the above | — | add, merge, validate |

A "base image" here is your project's own base layer, not the
`forge-ci-runtime-*` images that CI jobs run in. Its `base-input-id` is a
SHA-256 value your project computes from the inputs it chooses; forge-ci
checks that it agrees with the signed evidence but does not recompute it.

### The image ledger

The lifecycle is **add, merge, sign, promote, cleanup**, with **rollback**
beside it.

- **add**: the build job records one entry per image it pushed. `ledger add`
  either resolves the digest with `--capture-digest` or accepts an explicit
  `--ref`/`--digest` pair. Parallel build jobs can write the same file, and
  adding an identical entry again changes nothing.
- **merge**: for multi-container releases, each container's job writes its own
  small ledger and the promotion job joins them into one.
- **sign**: the trust boundary. See below.
- **promote**: retags the recorded image and checks the destinations. Never a
  rebuild. An immutable destination already serving the same digest is skipped;
  a different digest is refused. Moving tags are set to the recorded digest:
  on a stable release the minor and major aliases the engine derives from each
  final tag, in its style (`v1.2-go` and `v1-go` for `v1.2.3-go`), then the
  plan's channel tag such as `latest` or `go`. A prerelease moves none; the
  ledger refuses moving tags on one. [A moving release tag only moves
  forward](#moving-release-tags-only-move-forward).
- **cleanup**: deletes the temporary `staging-` tag, but only after confirming
  the promoted tags really serve the digest. A moving tag a newer release
  holds is not one of them.
- **rollback**: undoes a promotion by replaying a journal written before
  anything moved. It returns each moving tag to the digest the journal
  recorded for it, or deletes the tag when the promotion created it.

Each entry names its `final_tag`, which must be the release tag or
`<releaseTag>-<suffix>`, and its `candidate_tag`, which must be exactly
`staging-<final tag>`. So a release promotes exactly the image staged for it.

CLI release archives include `docs/schemas/release-images.schema.json` from the
same source revision as the binary. Validate ledgers with that bundled schema.

A release without images passes `--allow-missing-ledger` to
`container release-images sign`, `promote` and `cleanup`: a missing default
ledger is then not an error. An existing ledger is checked in full either way;
see the [CLI reference](cli-reference.md).

#### Moving release tags only move forward

A release request for a version below the latest stable tag is refused: the
tag is superseded (`release validate-tag`). Two releases can still overlap.
When `v1.2.4`'s promotion runs, or is rerun, after `v1.3.0` was promoted, it
moves `:v1.2` and leaves `:v1` and `:latest` on `v1.3.0`. The release still
publishes `:v1.2.4`.

Promotion decides this when it runs, which may be long after planning. It
reads the `org.opencontainers.image.version` label of what each moving tag
serves and leaves the tag when that version is later than the release. The job
log names every tag it leaves:
`<repository>:v1 stays on the newer release v1.3.0`. The ledger and the
journal still list it, and rollback does not touch it.

A tag moves as before when it does not exist, when it serves this release or an
older one, and when its image carries no version label written like the release
tag (with `v` when the tag has one). Forge CI's release builds set the label;
an image built elsewhere is held only if its build sets it too.

The rule covers the `release` stage's aliases and channel tags, through
`container release-images promote` and
`container ledger promote --release-tags-from-ledger`. `stage-` environment
tags can go back to an older release. It does not cover the forge's own
"latest release" marker or the tags of the `forge-ci-runtime-*` images.

To move a tag back on purpose, after withdrawing a bad release, copy the
version you want by its digest:

```sh
forge-ci container manifest tag \
  --image-ref <repository>@sha256:<digest of v1.2.4> \
  --tags <repository>:v1
```

#### Independent image evidence controls

The shared `ReleaseImage` plan preserves `enable-slsa` and
`enable-analyzed-container-sbom` independently. Resolved artifacts declarations
retain their derived values; omitted controls in direct plans default to true.
`sign-image` also defaults to true. These are caller policy, not ledger facts:
the trusted caller must carry them from its plan to the signer invocation.

For a GitHub shared-route integration, preserve these gates:

| push-image | sign-image | enable-slsa | enable-analyzed-container-sbom | Result |
| --- | --- | --- | --- | --- |
| false | any | any | any | Build/stage layouts only; skip publish, sign, promote and cleanup |
| true | false | any | false | Publish unsigned; no public analyzed SBOM |
| true | false | any | true | Publish unsigned; public analyzed SBOM, no attestations |
| true | true | false | false | Image signature only |
| true | true | true | false | Image signature and SLSA attestation |
| true | true | false | true | Image signature and SBOM attestations/output |
| true | true | true | true | Image signature and both kinds of attestation/output |

`sign-artifacts=false` explicitly selects the unsigned rows even when SLSA is
default-on. With signing enabled, a requested SLSA attestation still requires
a cosign-capable method.

Actual shared APIs and wiring:

- `container release-images build` stages local layouts. There is no
  `--push-image` flag on `release-images publish`: invoking it publishes.
  The workflow owns the build-only gate.
- `container release-images publish --prepublication-sboms` retains pinned
  platform inventories and an index BOM for internal admission and signer
  handoff. Keep this enabled for the pinned release signer regardless of the
  optional public SBOM switch. Do not expose those internal files as user SBOM
  artifacts when `enable-analyzed-container-sbom=false`.
- `container release-images sign` accepts `--sign-image`, `--enable-slsa`, and
  `--enable-analyzed-container-sbom`, each defaulting to true. Pass explicit
  `--flag=false` values. Unsigned mode returns before ledger, credentials or
  registry access. SLSA-off does not read `--provenance-envelope`; SBOM-off
  suppresses both index and child inventory attestations but still verifies
  internal inventory pins and index membership before signing.
- In Go, `SignLedgerImagesInput.ImageEvidenceControls` carries the same
  nullable booleans (nil means enabled). The controls apply to that whole
  invocation. Heterogeneous image policies need separate per-image ledgers
  and invocations; never collapse their switches into a single release-wide
  provenance switch.
- Preserve GitHub's recursive image-signing behavior by passing `--recursive`;
  the shared sign CLI defaults it to false. Existing public SPDX/CycloneDX
  generation remains `sbom assemble`, gated independently of signing. The
  internal shared inventories are CycloneDX and do not replace that public
  two-format output contract.

These primitives do not change the GitHub job graph. Promotion may follow a
successful signer or an explicit unsigned decision; it must never follow a
failed requested signature or attestation.

#### GitHub shared release integration boundary

`release-images-build.yml` is the orchestrator's shared image helper. It uses
canonical admission, exact producer context mappings, native image×architecture
builds, action-scoped blob uploads and one aggregate publisher. Its build jobs
have no package-write permission or signing authority. `push-image: false`
retains layouts and binary assets and skips the publisher. Reports survive a
failed publication gate. The publisher always requests internal inventories,
independently of optional public SBOM policy.

New shared seams:

- A build's `context-inputs` records exact producer upload names, the build
  type that produced each and relative destinations. Maven and Gradle retain
  their working directories; Go and Cargo artifact-first outputs go under the
  container context's `dist`; npm unpacks its own package paths.
  Container-first native artifacts request no nonexistent producer download.
  `artifact download --context-inputs-json` admits every mapping before
  transport, stages producer trees separately, refuses collisions, links and
  ambiguous npm tarballs, then installs a new context root and emits
  `context-digest` with manifest-root `.`. It also refuses a producer with no
  build output that has content: no non-empty JAR or WAR for Maven and Gradle,
  no non-empty file for Go and Cargo, no npm package. One empty file beside a
  good one passes.
- The `image-matrix` output resolves omitted evidence controls to explicit
  true values; explicit false survives. This output is trusted caller policy,
  not a field read back from an image ledger.
- `release-images publish --split-ledgers` retains the aggregate ledger and
  writes `<name>-release-images.json` only after checking every ledger member,
  candidate and moving tag against the complete plan. Each signer invocation
  must select that image's ledger and pass its three explicit evidence flags.
- `release provenance --image-ledger dist/release-images.json
  --image-repository ghcr.io/owner/app --ref-name v1.2.3 --source-sha <sha>`
  supports an image-only checkpoint with real immutable image subjects. It
  refuses empty, foreign-repository and wrong-release ledgers and conflicts
  with file-checksum/assembly sources. Authenticate the publisher artifact
  against its independently retained dist digest before this command.
- Binary assets use the existing `<name>-binaries-<arch>` upload names, outside
  layout roots, with the shared build's `<basename>-linux-<arch>` filenames.
  Extraction runs before parent omission; neither this upload nor primitive
  tests establish end-to-end release-file signing/provenance acceptance.

The orchestrator now connects release-file assembly/signing and verified
provenance checkpoints before per-image signing. Public SPDX/CycloneDX selection
is independent of mandatory internal inventories; failed requested signing
blocks all promotion. Final and named-stage helpers retain rollback journals
and use configured environments. External-registry credentials and the native
Kaniko host/action bridge are supported. Direct binary and non-release calls
use the same shared lifecycle; public promotion requires the verified checkpoint
and its independently retained digest. Registry layer caching is not exposed by
the direct entrypoint. Shared plans reject per-container repositories and
export-target extraction. See [the current shared API](github-release-images.md).
Hosted transport and full release acceptance remain unrun; offline guards are
not acceptance evidence.

#### Stage ladder and registry routing

The [image promotion ladder](workflows.md#image-promotion-ladder) moves one
recorded digest without rebuilding or re-signing it. The reserved `release`
stage comes first: it writes the immutable final tag and its moving tags in
the build repository. The named stages `dev`, `staging` and `production`
follow in that order, each moving its `stage-<stage><suffix>` pointer, such
as `:stage-production` or `:stage-production-go`. With `--stage-repo <prefix>`, the destination keeps the full
source path below the registry host, so `ghcr.io/owner/api` becomes
`<prefix>/owner/api`. A copy to another repository or registry carries the
signatures and attestations with the image, and is refused when it cannot.

### The trust boundary

The same ledger check runs twice: when the build job records an entry, and
again in the signer. The build job's own check only stops honest mistakes
early, since that job controls its own inputs. The signer re-runs it with a
release tag the signer controls, not one from the build output. So a
compromised or buggy build job cannot get an image signed and promoted under
a tag outside the release it was authorized for.

## Builder-neutral execution

Every forge uses the same build checks, scans, evidence formats and
publication rules; only the job that runs the image builder differs. Buildah
is the default everywhere, and Kaniko is the alternative. On GitHub, Kaniko
runs in a disposable Docker action; on Forgejo and GitLab it runs as a job
container. A capability a builder lacks fails the job; forge-ci never
switches to another builder on its own.

How the three delivery layers compare is in
[Delivery layers side by side](providers.md#delivery-layers-side-by-side).

## Base-image retention

`container base-images cleanup` removes staging tags whose final tag is
confirmed; it never removes promoted finals and has no age cutoff. A tag it
may not delete is logged and kept. It sweeps only the flavors of the images
it is given, so stages that build a graph's flavors in parallel into one
package leave each other's candidates, and the root's, alone. Cleanup is
idempotent, but two runs of the same flavor at the same input share one
staging tag, and one run's cleanup can remove it before the other promotes;
run base-building workflows one at a time (a `concurrency` group on Forgejo
and GitHub, a `resource_group` on GitLab).

`container base-images prune` keeps every base image that the signed
provenance of the releases you pass with `--release-images` names, and
removes the rest. Pass the complete set of releases you support, by digest:
the command checks what you pass but cannot notice a release you left out.
These guards limit a pass:

| Situation | Behaviour |
|---|---|
| Attestation does not verify, or names no base | **abort**; under-counting the keep-set deletes a live base |
| Nonempty inventory but empty keep-set | **refuse**; an empty inventory with an empty keep-set is a no-op |
| More unreferenced base-input IDs than `--max-delete` | **refuse**; the bound counts IDs, not tags. Every flavor tag of an eligible ID is selected; `0` disables the bound |
| Default invocation | **`--dry-run`**; read the list, then pass `--dry-run=false` |

Run it on a schedule, never in the release path: a failed retention pass must
not fail a release. `--local-registry` runs the same pass against a plain OCI
registry beside the runner. Tag deletion goes through the forge's package API,
because staging and final tags share one manifest and a plain OCI delete would
remove the release tag too.

## How each flow binds build to signature

The protocols below apply when build and signing run in separate jobs, as in
the Forgejo and GitLab release flows. The workflow has to set up that
separation. The default GitHub container workflow stages its builds before
publication, attests per-architecture SBOMs, then signs and attests the merged
index. Its [SLSA scope](verification.md#container-image-attestation--verification)
is documented separately.

The **image flow** relies on the registry. A registry is content-addressed and
independent of the CI run, so the signer re-resolves the digest from it using
a release tag the signer controls. The ledger is only a claim about it.

The **isolated artifact flow** has no such registry. The forge's run-artifact
store is the transport itself and is not content-addressed. A digest stored
beside the artifact would sit in the same trust domain as the bytes it
describes and would prove nothing. So the expected value travels over the
forge's control plane instead:

1. The producing job computes the digest with `release dist-digest` and emits
   it as a job output.
2. The caller passes that output into the signing workflow as an input.
3. The signing job computes the digest of what it downloaded and compares,
   with `release validate-dist --dist-dir … --expected-digest …`, which also
   rejects a `dist/` containing symlinks, non-regular entries, or control
   characters in a path.

The expected digest must never travel inside the artifact it protects. A
rewritten artifact does not rewrite the output of a job that already finished,
so the comparison binds the downloaded bytes to the build output. It does not
prove that the build itself was trustworthy.

`forge-ci validate isolation` (the `check-l3-isolation` action on Forgejo)
checks the release workflows it finds statically: the build output is passed
as a `needs` output the producing job declares, and checkout uses
`persist-credentials: false`. It does not prove that the signer runs
`release validate-dist`; the pinned signing workflow does that.

With `--single-pin-subject <owner>/<repository>`, which the action always
passes, it also holds the workflow directory to one engine: every reference to
that repository at one commit, every reference that writes a forge address
(`https://<host>/<owner>/<repository>/…`) at the address of the forge the job
runs on, and the sign job and every call of a signer workflow in that
repository. A reference without an address is resolved by the forge and is
held to the repository alone. Off a runner the forge is not known, so the
written addresses must agree and a note says the address was not compared. It
reads `uses:` references only: a GitLab `include: component:` is not checked.

Two consequences worth knowing:

- The forge's run-artifact store is still trusted for availability and for
  flows that do not bind, and it is named in
  [the threat model](threat-model.md#trust-boundaries).
- forge-ci's own GitHub release builds and signs in a single job, taking its
  provenance subjects from the checksums produced there, so it has no cross-job
  hand-off to bind.

`forge-ci artifact digest` is a separate command with a different scheme: it
covers each file's execute bit and size, which the sha256sum-compatible
`dist-digest` cannot. Use it for a strict content digest inside your own flow;
use `release dist-digest` for the hand-off.
