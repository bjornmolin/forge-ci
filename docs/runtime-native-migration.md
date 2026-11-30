# Native runtime and custom images

Runtime and custom-image policies project into the shared native image plan.
Release planning requires semantic release tags. Runtime plans bind the source,
checkout, run attempt, selected native architectures, repositories and aliases.
Custom plans independently bind the engine source and recipe identity.
Regenerating a plan proves consistency, not authenticity: build, publication and
promotion also require independent trusted expectations.

## Planning and native execution

`release-images plan --runtime-roster` selects runtime matrices without granting
publication authority. Runner inputs are admitted before any output. PR
verification keeps its local-build and smoke semantics.

`release-images build` writes retained OCI layouts and architecture metadata,
without registry writes. Declared executable paths are extracted from those
exact layouts with native-platform suffixes, executable permissions and collision
checks. Binary outputs and layout roots are separate. Consumers do not receive
publication or parent-fetch credentials.

Cargo fixtures use the release planner's build matrix and retain their layouts
for publication. The Rust development fixture uses the same build and extraction
contract with `release-images publish --digest-only`: every image passes local
admission and scanning before any upload, then native digests are published
without tags, an index or a release ledger. Each `<name>-image.json` binds its
repository, source, platform and served digest. The receipt binds these records
and the extracted executables. Its binary version is `0.1.0-dev.<source-prefix>`;
the OCI version label is the corresponding `v`-prefixed plan version.

## Publication, smoke, signing and promotion

Shared publication admits all independent layout roots and rechecks content pins
after scans before its first write. Runtime publication retains the shared
`release-images.json`, exact `index-<name>.json` bytes, canonical native inventories
and index inventory. Collection reads each target's evidence once and requires
the complete planned architecture set before emitting smoke jobs. Native smoke
receipts name the exact child digest and source commit.

Every attempt of a run builds the same commit from the same inputs, so
re-running only the failed jobs is enough. Publication admits a layout an
earlier attempt of the run built, under that attempt's own tag, once its
digest verifies. A layout of another run or commit is refused.

Runtime signing checks source labels, actual native platforms, index bytes and
retained inventories before using the shared ledger signer. It never regenerates
inventories. Promotion requires a re-admitted plan, the trusted branch/full-SHA
alias policy, signatures, attestations, current branch head, and exact digest
readback after the tag write.

The signer example resolves its destination once in the trusted engine job.
Build, login and publication consume that same output. An empty
`SIGNER_IMAGE_REPOSITORY` selects `<forge-host>/<owner>/forge-ci-signer`.

## Kaniko bootstrap runtime

`--kaniko-bootstrap-runtime-dir` admits a canonical, link-free directory named
`kaniko-bootstrap`, disjoint from the context and layout. It contains executable
`executor` and checksum-verified `forge-ci`; the executor path must match.
The adapter supplies `KANIKO_DIR` and the ignore path explicitly. Ambient
`KANIKO_DIR` remains filtered. Child-process tests exercise cleanup survival and
snapshot inclusion of the job image's `/kaniko` tools. Real Kaniko acceptance
remains outstanding.

## Optional public build cache

`--cache-repo` imports anonymously readable cache layers; it never exports them.
Admission uses an anonymous registry reader. Explicit inaccessible, private or
missing repositories fail before build execution. An accessible repository need
not contain a matching layer. Private authenticated materialization is not part
of this contract.

GitHub self-runtime opts in through `FORGE_CI_RUNTIME_BUILD_CACHE_REPO`.
Unset or empty means no cache argument and no remote cache prerequisite.
Selected caches are provisioned separately.
