# Verification Guide

How to verify the artifacts these workflows produce (checksums,
signatures, SBOM attestations, and SLSA provenance), and how the
matching guarantees are generated on the producing side.

> **Which version to pin:** snippets here pin `v0.90.0`; replace it with the
> release you install, as [Which version to pin](README.md#documentation-index)
> describes. For unreleased changes, follow
> [Branch Testing](runtime-images.md#branch-testing).

## Verify the forge-ci CLI before you install it

Each forge-ci release signs its `checksums.sha256` keyless; the Sigstore bundle
is `checksums.sha256.bundle`. Verify the bundle with
[cosign](https://docs.sigstore.dev/cosign/system_config/installation/), then
check the archive against the verified checksums:

```bash
VERSION=v0.93.1   # the release you install
gh release download "$VERSION" --repo diggsweden/forge-ci \
  -p "forge-ci_${VERSION#v}_linux_amd64.tar.gz" -p checksums.sha256 -p checksums.sha256.bundle

cosign verify-blob \
  --bundle checksums.sha256.bundle \
  --certificate-identity "https://github.com/diggsweden/forge-ci/.github/workflows/release-binary.yml@refs/tags/release-request/${VERSION}" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository diggsweden/forge-ci \
  checksums.sha256

sha256sum --check --ignore-missing checksums.sha256
```

Both commands must succeed before you unpack the archive. Without `gh`,
download the same three files from the release page. The identity is the
workflow that built the release, at the signed request tag that started it,
and the repository is the one whose run signed. Keep both: GitHub names the
certificate after the workflow file, whichever repository calls it, so the
identity alone does not say that the run was forge-ci's own.
The binary's provenance is checked the same way; see
[Verify the binary SLSA provenance](#verify-the-binary-slsa-provenance-portable-cosign).

## GitHub CLI signing boundary

The shared GoReleaser configuration packages unsigned CLI archives and SBOMs.
GitHub's `build-cli.yml` and `release-binary.yml` explicitly verify the payload
and sign `checksums.sha256`, producing `checksums.sha256.bundle`, before uploading
the artifact handoff or release assets. Signed stable builds first compare the
archives against an independent final-tag rebuild. Unsigned pull-request builds
do not request OIDC signing.

The rolling CLI publisher requires the checksum bundle and provenance files;
their absence is a failed build, not a reason to bypass signature verification.
Key-based Forgejo/GitLab release boundaries keep their own signing contracts.

## Code Quality Verification

### Linting

PR linting runs through `lint-nanolinter.yml` (called automatically by the PR
orchestrator when `lint-engine: nanolinter`, the default). It runs `nanolinter
verify` inside the nanolinter flavour image for the project type (which bakes
nanolinter and one ecosystem's check toolchain) against your project's `nanolinter.toml` verify plan. Security
findings (SAST, dependencies, secrets) are uploaded to GitHub Code Scanning as
SARIF. Swift/iOS projects additionally run `lint-swift.yml` on macOS.

The caller selects the **mandated lint floor** through `required-lints`
(default `secrets`). For a nonempty value, the nanolinter job passes
`nanolinter verify --require "$REQUIRED_LINTS"`, forcing those checks to run
*and* block regardless of the project's `nanolinter.toml`. The scanned project's
plan can add checks but cannot remove that selected floor. The caller workflow
can change the input or set it empty to disable the floor. An organization that
mandates a floor must protect that caller workflow and its selected lint engine.

SAST is not in the default floor. A plan that lists `sast` under `[verify]`
runs the scan and reports its findings, and they fail the pull request only
when the project lists `sast` under `[policy] block` or the caller adds it to
the floor with `required-lints: secrets,sast`.

The same holds for every check of the plan under `enforce-lint: true`: the
lint gate counts the findings of the checks the plan blocks on and of the
floor, and reports the findings of a check the plan lists under
`[policy] warn`, or leaves out of `[policy] block`, without failing the pull
request. Dependency advisories are not the plan's to demote: they follow
`enforce-vulnerabilities`.

#### Advisories a pull request introduces

On a pull or merge request the gate judges the dependency-advisory checks
(`osv`, `trivy-fs`, `go-vulncheck` and `rust-audit`) by what the request
introduces. `forge-ci policy nanolinter` adds
`--baseline-ref origin/<target branch>` to `nanolinter verify` on all three
forges. Nanolinter then also scans the merge base of the request and its
target branch, and marks each advisory in the SARIF with the SARIF
`baselineState`: `unchanged` when the merge base has the same advisory on
the same package and version, with the same severity, `new` otherwise.
`go-vulncheck` findings name no module version, so there an upgrade to
another version with the same advisory stays `unchanged`.

- An `unchanged` advisory is not counted as a vulnerability finding and does
  not fail the pull request, whatever `enforce-vulnerabilities` says. It is
  still listed in the check's output and it stays in the security SARIF.
- A `new` advisory is counted as before. Adding a vulnerable dependency, or
  moving one to another vulnerable version, is a new advisory.
- Lint findings, secrets and SAST are counted as before.

A push to the default branch, a release and a snapshot pass no baseline and
report every advisory, so an advisory published against a dependency already
on the default branch is reported there.

Two requirements follow, and neither has a fallback:

- The nanolinter the job runs must know `--baseline-ref`: the image named by
  `nanolinter-image` on GitHub and GitLab, the job's own nanolinter on
  Forgejo. An older nanolinter refuses the unknown flag and the job fails as
  a lint run that could not complete. forge-ci does not probe the version.
- The checkout must hold `origin/<target branch>` and the history back to
  the merge base. The GitHub workflow and the GitLab component fetch them
  themselves. On Forgejo, `checkout-consumer` with
  `fetch-base: ${{ forgejo.base_ref }}` does; a checkout of your own needs
  the full history and that remote-tracking ref.

Your project needs a `nanolinter.toml` verify plan; the flavour image provides
the tools, so no `just`/`justfile` is required. (A local `.mise.toml` + `just`
recipe is optional, for running the same checks on a developer's machine.) The
alternative engine, `lint-engine: megalinter`, reads a `.mega-linter.yml`
instead. See the [examples](../examples/).

### Scan Report Lifecycle

The engine's container scan commands (`security scan container` and
`security scan container-json`) treat configured report paths as outputs of the
**current invocation**, not a last-success cache.
Refused engine configuration/path preflight leaves previous reports untouched. After preflight,
previous configured reports are retired and the scanner writes into private
run-owned scratch space. Only fresh, bounded, nonlinked reports are published;
JSON reports must be objects and pass the applicable domain parser.

A zero process exit without a report, or an empty/unrelated JSON object, is not
a clean scan. Trivy recognition requires a `Results` array (empty is supported)
or a nonblank `ArtifactName`. With a name, omitted and null `Results` remain
supported. Consumed fields must have the expected types; unknown fields are
allowed. Raw-container and image-evidence checks use the same parser. This is a
bounded recognition rule, not native-version schema certification or report
authentication; complete native-envelope validation remains separate from
freshness. Clean container scans publish fresh raw JSON but no secondary
reports. With findings, the derived SARIF and GitLab container-scanning reports
remain best-effort: failed, missing or malformed conversion output is not
published.

The gate names the Trivy databases in the cache its scan used. After the scan
it asks the same Trivy, with `trivy version --format json`, which databases that
cache holds: the vulnerability database and, when present, the Java database.
It records each one's schema version and build time (`UpdatedAt`) in the scan
log, in the SARIF `tool.driver.properties.databases` and in the GitLab report's
`scan.messages`. The vulnerability database is the one the scan read. A Java
database is listed whenever the cache holds one, so a cache kept from an
earlier scan lists it although this scan may not have consulted it: it says
which Java database a Java finding came from, not that the scan read one.
Trivy reports no database digest. A Trivy that scanned but cannot name its
vulnerability database fails the scan.

Reports are staged and installed individually, not as a transaction across the
report set or with guaranteed uninterrupted visibility or rollback after arbitrary
I/O failure. Consumers must honor the command outcome; do not treat files preserved
by a refused preflight as evidence from a new scan.

Standalone Trivy-to-GitLab/SARIF transforms validate paths and input before
opening their output. An input/path refusal preserves an existing destination
and does not create an absent one. Successful conversion replaces the selected
output; arbitrary later I/O failure is not covered by a rollback guarantee.

### Summary Metadata

Go, Android and Xcode build summaries, extracted-binary listings and Google Play
upload summaries render supplied metadata as literal inline data. Each Unicode
control character becomes one ASCII space, so CRLF becomes two spaces. Active
Markdown/HTML characters and automatic-link syntax are encoded in heading,
prose and table values; other Unicode and ordinary spaces are retained.

Artifact names and discovered paths use complete inline-code values. Simple
values retain Markdown backticks; empty values, boundary spaces, backticks and
table delimiters use HTML code with encoded content. Rendering does not change
raw-input branch decisions, artifact identity or selection. These protections
cover the named renderers and their inline contexts, not every report type,
arbitrary Markdown source, link destinations, HTML attributes or fenced blocks.

Extracted-file listings use the requested positive entry limit; zero and negative
limits default to 50. Fifty is not a maximum for explicit positive limits. The
listing selects globally sorted raw paths before rendering, with best-effort
discovery of empty or missing trees. Discovery still walks and retains the full
candidate set before sorting. The entry cap is not a traversal, memory, time or
report-byte budget, nor a guarantee that every resulting report is renderable.

### Summary Publication

Stage-result publication writes the manifest, canonical scalar outputs, and then
optional JSON output in that order. A collection or publication error stops later
calls and returns no stage envelope. Earlier writes remain, and a real failing
sink may itself have partially written. In particular, an optional-output failure
can leave the manifest and canonical success outputs while the command fails.
Consumers must honor the command outcome rather than infer success from those
partial outputs. Snapshot-summary completion is announced only after its summary
append succeeds. No cross-sink rollback is promised.

The file-backed result store treats stage/job names as flat filename stems, not
paths. It rejects empty/whitespace-only names, dot/parent names, separators,
controls and invalid UTF-8 before marshaling or filesystem effects. `job-result`
also validates before calling its store, retaining its existing outer-whitespace
trimming. Case, internal spaces, Unicode and safe punctuation are not sanitized.

Writes use checked directory roots and single-record staging. Existing linked
directory components, linked leaves and nonregular targets are refused. Regular
replacement preserves permission bits without changing an unrelated hardlinked
inode; new files use `0644` subject to the creation umask. Collection remains flat,
treats a missing jobs directory as empty, and reads only nonlinked regular JSON
files through the 64 MiB per-file reader. It returns no partial document list on
failure. Hardlinked regular inputs remain accepted; there is no aggregate
count/byte cap, hostile concurrent-leaf guarantee or whole-store transaction.

Within a selected job-map value, the consumed `result` member may appear at most
once. Stored job records apply the same rule to `version`, `job` and `result`,
including case-insensitive aliases recognized by the typed JSON decoder. Equal
duplicates and null-plus-value duplicates are ambiguous too. Repeated outer job
names remain separate records for conservative aggregation; additive unknown
members and nested metadata are not recursively subjected to this singleton
policy. Existing typed and status validation still applies.

Generic stage-plan stage and target names must already have their canonical
spelling; surrounding whitespace is rejected before result-source access.
Explicit result, Extra and active optional-JSON pair keys retain outer-whitespace
trimming. Validated copied keys are used for publication, preserving values,
Extra order and caller-owned slices. Extra and active optional-JSON key checks
precede collection or map parsing; inactive JSON fields remain ignored. This
does not change filename-stem rules, status normalization or adapter-specific
output-name mappings, and is not full stage-plan/envelope schema validation.

## Release Plan Preflight

Enabled version-bump plans check all declared engine-owned primary version files
against the full changelog input and every planned changelog destination before
mutation. Equal normalized paths and existing file identities, including
hardlinks and resolved changelog-input symlinks, cannot serve conflicting roles.
Cargo TOML and property writers cannot share a primary file. Repeated same-writer
targets, compatible distinct-property writers, and changelog-only sharing remain
supported, including the default root changelog serving as input and output.

These read-only checks assume one writer and stable paths. They do not enumerate
native Maven/npm-selected outputs, Cargo lock-refresh outputs or aliases beyond
the declared inventory, and do not promise rollback of later tool, filesystem or
sink failures.

## Runner Tool Exposure

Setup jointly checks runner PATH/ENV files, their identities, serialized entries
and planned directories before creating or appending. Changelog installation
also preflights run IDs, install/output/reset overlaps and archive URL syntax;
mirror base URLs are directory prefixes without queries or fragments. Only the
trusted OS-temp fallback is canonicalized through ordinary OS aliases. Explicit
linked destinations remain refused. Later failures can retain completed state;
append-only reruns are not transactions.

`toolchain expose-mise-tools` validates the combined mise/rustup selection before
publishing links or PATH entries. Absolute paths and legitimate source symlinks
are supported; their authority comes from the selected mise binary/configuration,
not from a claim that all tools must live inside the checkout.

Exposure is create-only. An existing destination resolving to the selected file
is a no-op. Conflicting basenames, unrelated regular files and different-target
links are refused rather than overwritten. This also means an old-version link
is not automatically replaced: its owner must resolve the conflict explicitly.
New links are created without clobbering an occupied leaf, and PATH remains
append-only. Later I/O failures may leave earlier newly created state; this is
not an all-files transaction or executable-content authentication mechanism.

The changelog renderer does not come through mise. `toolchain
install-changelog-renderer` downloads one release archive of git-chglog or
git-cliff from the project's release URL, verifies it against the SHA-256
pinned for the runner's architecture, and installs the one executable the
release layout names into the bin home, which it appends to the runner path
file. The pinned checksum is the only authority: no tool manager runs, no
forge API is called and no token is read. The executable is written beside its
destination and renamed over it, so a link left at that name is replaced and
never written through; a directory there is refused. Every local refusal
(backend, version, checksum shape, base URL, paths) precedes the download. A
failure after the download may leave the installed executable or the path
entry: this is not a transaction.

Its tests serve archives from a local HTTP server and run a shell fixture for
the version call. They do not download a real renderer, so they do not show
that the pinned checksums are those of the published archives; a wrong pin
fails the install closed, before the release signing key is loaded.

## Build Metadata

Integrated Android signing requires explicit keystore password, alias and key
password inputs, bound from the existing CLI environment names. Password bytes
are preserved; empty or NUL-bearing credentials and whitespace-only aliases
refuse before effects. Gradle build and SBOM calls receive the same scoped
signing overrides and selected project directory without changing parent
environment variables. Inherited JDK/SDK runtime settings remain available;
this is not an environment sandbox or a guarantee that an unsigned request
cannot inherit existing ambient credentials.

The integrated keystore lives in private owned scratch through build and SBOM.
Injected `secrets.properties` is create-only: an occupied destination refuses,
and cleanup preserves a caller's replacement rather than deleting it. Cleanup
errors join primary errors and may leave explicitly reported owned residue.
Standalone secret writers retain their replacement behavior. Signing scratch
and the independently selected SBOM temp parent are preflighted separately;
init-script cleanup failures are propagated, not silently treated as success.

Android Build SBOM summaries recognize both `build/reports/bom.json` and
`build/reports/cyclonedx/bom.json`, including module-local reports. Discovery of
these files does not establish freshness, native plugin compatibility or subject
identity; the command outcome and its other verification gates still apply.

Maven release builds load and check local POM coordinates before installation,
including supported parent group/version fallback and the XML document envelope.
Captured literals are retained, but native property evaluation deliberately stays
after install and remains CWD-bound; lifecycle CLI options are not forwarded to
the existing evaluator. This is not pre-effect effective-model validation or
Maven schema interpretation.

Npm release preflight rejects blank required identities and invalid selected
build-script values before installation. It does not inspect every unused script
as an early gate: postinstall repairs and script selection changes remain
supported. The existing later script-map check can still reject unrepaired
invalid entries. No additional npm version or native workspace grammar is imposed.

Xcode metadata selectors resolve relative to the metadata root, defaulting to CWD.
An explicit workspace must identify one project through the supported group-relative
XML subset, otherwise it refuses instead of using an unrelated repository project.
Selector-free discovery retains its historical first-project behavior. The emitted
values are source PBX metadata, not proof of effective scheme/configuration settings
or native archive contents; a build-number override remains a separate archive input.

Integrated Xcode release validation decodes required signing/export blobs and a
provided xcconfig through the bounded nonempty mobile-secret reader before
reporting or tool calls. Blank optional xcconfig remains a no-op, and unsigned
commands do not resolve unused signing password files. Standalone archive calls
check a supplied readable regular xcconfig before creating output or invoking
the tool. These are input checks, not native-format or cryptographic validation.

Xcode security-command failures render only a trusted stage description, not the
opaque dependency error that may include passwords or certificate/profile data.
Original causes remain available through Go error unwrapping for `errors.Is` and
`errors.As`; they are not sanitized for display. Render the outer error rather
than logging recovered causes. This protects ordinary app diagnostics, not the
process argument list: the current macOS security commands still receive signing
passwords in argv. When the build exits, it deletes the
run's keychain, restores the keychain search list and removes the staged
certificate and profile.

Xcode release outputs are create-only. `build/app.xcarchive` must be absent before
the build; signed `build/export` must be absent or an empty real directory.
Success requires a new archive directory and, for signed builds, exactly one
nonempty regular file directly under `build/export` with a lowercase `.ipa`
suffix, matching the shipped upload pattern. Nested/uppercase, multiple, missing
and linked results are refused before job-output publication. Unrelated build
siblings are preserved, and standalone informational listing is unchanged.
Archive internals and effective native bundle identity are not established by
this output gate; failed builds may leave their new
outputs for explicit owner cleanup before retry.

Canonical ConfigPlans used by assembly, artifact-SBOM generation, prerequisites
summaries and Cargo/JVM checks pass the same bounded projection validator used
by release/snapshot planning before consumption. Inactive/optional inputs retain
their documented no-op behavior; an invalid selected plan is not repaired or
replaced by a fallback. This does not establish a universal schema, duplicate-key
policy or provider/runtime transfer identity.

## Artifact Verification Methods

| Artifact Type | Verification Methods | What Verification Establishes | Required Trust / Limits |
|---------------|----------------------|-------------------------------|-------------------------|
| **Container Images** | Signatures, provenance and SBOM attestations | A verified signature binds the image digest or attested claims to the selected signing identity | Trust the key or constrained certificate identity and issuer; inspect provenance subject, source and builder. A signed claim alone does not establish builder isolation or dependency completeness. |
| **Maven JARs** | GPG signatures, checksums | Signature validity for the selected key and integrity of the checked bytes | Authenticate and authorise the public key independently; a checksum alone is not publisher authentication. |
| **NPM Packages** | npm registry integrity and package metadata | Registry-reported integrity and the selected package/version | Trust the intended registry and package identity; this is not independent signing-key verification. |
| **Release Assets** | GPG / Sigstore-keyless / KMS signatures, SHA256 checksums | Signature validity for the selected key or constrained certificate identity, covering the checked bytes | Authenticate the key or constrain identity and issuer. KMS key use alone does not prove an approved workflow or isolated build. |
| **Git Tags** | GPG/SSH signatures | Cryptographic validity of the signed tag object when verification succeeds | Signature presence is separate from verification; signer authorisation requires the trusted allowlist/policy. |
| **Git Commits** | GPG/SSH signatures | Cryptographic validity of the signed commit object when verification succeeds | Trust and authorise the key; author/committer fields alone are not authenticated developer identities. |

Signature presence, cryptographic verification and signer authorisation are
separate checks. Neither a signature nor an attestation automatically establishes
that an official or approved build produced the artifact; that conclusion needs
the expected identity, source and builder constraints as well as valid evidence.

## Three kinds of signing

A release involves three signatures, made by different people or jobs with
different keys. Configure and rotate them separately:

| | Release request signing | Bot git signing | Artifact signing |
| --- | --- | --- | --- |
| What is signed | The `release-request/vX.Y.Z` tag that asks for the release | The release commit and the final `vX.Y.Z` tag the release creates | Checksums, release files, SBOMs, provenance and container images |
| Who signs | A maintainer, on their own machine | The release, in the prepare stage | The release, in the sign stage |
| Key | The maintainer's own GPG or SSH key; Forge CI never holds it | `RELEASE_GPG_PRIVATE_KEY`, or `RELEASE_SSH_SIGNING_KEY` with `git-signing.method: ssh` | Per `sign.method` and `sign.files-method`: `RELEASE_GPG_PRIVATE_KEY`, Sigstore keyless, or a Cosign or KMS key such as `RELEASE_COSIGN_PRIVATE_KEY` |
| Configured by | `.forge-ci/allowed_signers`, `.forge-ci/allowed_gpg_keys.asc`, `release-require-allowlisted-signer` and `require-authorization` | `git-signing` in `artifacts.yml`, `bot-name` and `bot-email` | `sign` in `artifacts.yml` |
| Checked by | **Check: release request**, before anything is written | **Prepare: check the release tag** on GitHub, and anyone running `git verify-tag` | Anyone verifying a download or an image, as this page describes |
| Read more | [Release Authorisation](#release-authorisation) | [Signing the release commit & tag](#signing-the-release-commit--tag-git-objects) | [Signing Methods for Release Artifacts](#signing-methods-for-release-artifacts) |

A valid request signature from a key not in the allowlist still stops the
release when authorisation is required.

## Signing Methods for Release Artifacts

`forge-ci release sign` supports three signing backends. Pick one per repo via `--method` (or `sign.method` in `.forge-ci/artifacts.yml`). All three produce verification material the consumer reads via `forge-ci validate artifact-signature`, which auto-detects the method from the sidecar layout (`.asc` vs `.bundle`).

| | `--method=gpg` (default) | `--method=sigstore` | `--method=kms` |
|---|---|---|---|
| Private key lifetime | long-lived (operator-managed) | ephemeral (~10 min) | long-lived, never leaves the KMS/HSM |
| Identity claim | "someone holding key X" | "this workflow ran this commit" | "someone authorized to call KMS key Y" |
| External-service dependency | none | Fulcio + Rekor (Sigstore public infrastructure) | KMS provider (or self-hosted OpenBao) |
| Public Sigstore dependency | none | Fulcio + Rekor + TUF | configurable; `transparency: none` avoids public Sigstore but still requires the KMS endpoint |
| Sidecar file | `<art>.asc` | `<art>.bundle` (v3 Sigstore bundle) | `<art>.bundle` (v3 Sigstore bundle) |
| Consumer command | `gpg --verify` (universal) | `forge-ci validate artifact-signature --cert-identity-regexp=...` | `forge-ci validate artifact-signature --key=...` |
| Swap policy applies | yes (decrypted key in heap) | no | no |

The cosign methods share infrastructure: cosign 3.x is baked into the runtime image and emits the [Sigstore v3 bundle format](https://docs.sigstore.dev/cosign/key_management/overview/) (one JSON file containing signature, optional Fulcio cert, and Rekor proof) regardless of backend.

Which method signs a release's files depends on the forge's release:

- The GitHub release orchestrator signs them by `sign.method`. Without a
  `sign` block it uses the default, `gpg`. The provenance statement is one
  of the release files and gets the same signature.
- The Forgejo and GitLab releases sign the checksums and release files with their
  OpenPGP key for `sign.method: gpg` and for `sign.files-method: gpg`, and
  with the organization's Cosign key, `RELEASE_COSIGN_PRIVATE_KEY`, for any
  other method and for a declaration without a `sign` block. The provenance
  statement gets the same signature as the files; the evidence and the
  images are signed with the Cosign key either way
  ([Forgejo signing](forgejo.md#signing), [GitLab signing](gitlab.md#signing)).

One declaration often serves several forges, so neither release refuses a
`sign.method` or signing key it does not use. Where a declaration names one,
such as `sigstore` or a `sign.key` other than `env://COSIGN_KEY`, the
release plan warns in its job summary which key signs instead, and
`forge-ci doctor` warns about the sign block for that forge. Neither release
reads `sign.transparency` either: its `transparency-log` input decides, and
a declaration that sets it gets the same warning.

### Verify a Forgejo or GitLab release

A Forgejo or GitLab release carries the same files as a GitHub release:

- `checksums.sha256`, which lists every release file with its SHA-256;
- a signature beside the checksums file and beside each file it lists:
  `<file>.bundle` from the Cosign key, or `<file>.asc` when `artifacts.yml`
  says `sign.method: gpg` or `sign.files-method: gpg`;
- one SBOM bundle, `<project>-<version>-sboms.tar.gz`, when the release has
  SBOMs. It is listed in the checksums and signed like the other files;
- the provenance statement `slsa-provenance.intoto.json`, signed like the
  other files: `.bundle` from the Cosign key, or `.asc` with `gpg`
  ([verify the provenance statement](#verify-the-provenance-statement-of-a-release)).

A distro package signed with `sign-distro-packages` keeps its OpenPGP
`<package>.sig` and gets no second signature. A GoReleaser build publishes
the same files: forge-ci writes its `checksums.sha256` and bundles the SBOMs
GoReleaser wrote.

Download the release files into one directory and verify them in trust
order. With the Cosign key:

```bash
# 1. The checksums file comes from the release's key
cosign verify-blob --key cosign.pub --insecure-ignore-tlog \
  --bundle checksums.sha256.bundle --new-bundle-format checksums.sha256

# 2. Each downloaded file is the one the checksums list
sha256sum --check --ignore-missing checksums.sha256

# 3. One file's own signature
cosign verify-blob --key cosign.pub --insecure-ignore-tlog \
  --bundle app-1.2.3.tar.gz.bundle --new-bundle-format app-1.2.3.tar.gz

# 4. The SBOMs
tar -xzf app-1.2.3-sboms.tar.gz
```

Leave `--insecure-ignore-tlog` out for a release signed with
`transparency-log: public`. With GPG, and the release's public OpenPGP key
imported, steps 1 and 3 are:

```bash
gpg --verify checksums.sha256.asc checksums.sha256
gpg --verify app-1.2.3.tar.gz.asc app-1.2.3.tar.gz
```

The SBOM bundle holds each SBOM under the file name the build gave it. The
bundle is reproducible: the same SBOMs give the same bytes.

For a release with container images the bundle also holds the image SBOMs:
`<image>-<version>-<short-sha>-analyzed-container-index-sbom.cyclonedx.json`,
the index SBOM of a multi-platform image, and
`<image>-<version>-<short-sha>-analyzed-container-<os>-<arch>-sbom.cyclonedx.json`,
the inventory of each platform. They are not release files of their own. The index SBOM names each platform's
image by digest and its inventory by that file name with the inventory's
SHA-256:

```bash
jq -r '.components[] | [.name, .externalReferences[0].url,
  .externalReferences[0].hashes[0].content] | @tsv' \
  app-1.2.3-abcdef0-analyzed-container-index-sbom.cyclonedx.json
sha256sum app-1.2.3-abcdef0-analyzed-container-linux-amd64-sbom.cyclonedx.json \
  app-1.2.3-abcdef0-analyzed-container-linux-arm64-sbom.cyclonedx.json
```

The same documents are attested in the registry: the index SBOM on the image
index, each inventory on its platform's digest
([verify and inspect the SBOM](#verify--inspect-the-sbom)). The signer
attests an inventory only on a child of the signed index, with the platform
the index gives it. Base images are build inputs: their SBOMs are attested
on the image, not in the bundle.

The bundle is complete before the checksums file lists it, and the
provenance statement and the signatures are made after that, so each covers
the bundle that is published.

### Verify the provenance statement of a release

A signed release with files carries `slsa-provenance.intoto.json` on every
forge: an in-toto statement with a SLSA v1.0 provenance predicate. Its
subjects are the files the checksums file lists, with the same SHA-256
digests. It names the repository, the release tag and commit, the workflow
and the run that signed the release.

The signing job writes the statement from the checksums it signs, before it
loads a key, and the signer of the release files signs it with them. On
every forge the statement has the signature the other release files have:
`slsa-provenance.intoto.json.asc` for `sign.method: gpg` and for
`sign.files-method: gpg`, `slsa-provenance.intoto.json.bundle` otherwise:
for `sigstore` and `kms` on GitHub, and from the Cosign key on Forgejo and
GitLab.

A release without files, and a GitHub release with `sign-artifacts: false`,
has no statement.

Verify the signature first, then read the statement. A keyless signature
(`sign.method: sigstore` on GitHub) is verified like that of any other
release file, with the identity and issuer constraints of
[`--method=sigstore`](#--methodsigstore-sigstore-keyless-via-oidc--fulcio--rekor):

```bash
# 1. The statement comes from the release's key (GPG)
gpg --verify slsa-provenance.intoto.json.asc slsa-provenance.intoto.json

#    or from the Cosign key
cosign verify-blob --key cosign.pub --insecure-ignore-tlog \
  --bundle slsa-provenance.intoto.json.bundle --new-bundle-format \
  slsa-provenance.intoto.json

# 2. The downloaded files are its subjects
jq -r '.subject[] | "\(.digest.sha256)  \(.name)"' slsa-provenance.intoto.json |
  sha256sum --check --ignore-missing

# 3. The source and the run it names
jq '.predicate.buildDefinition.resolvedDependencies[0], .predicate.runDetails' \
  slsa-provenance.intoto.json
```

The statement is a claim by whoever holds the signing key. With a GPG, KMS
or Cosign key it says what the signing job recorded about its own run. With
`sign.method: sigstore` the certificate names the workflow identity as
well, so constrain it to the one you expect. The statement of a GitHub
release lists the source commit as its only resolved dependency; the
Forgejo and GitLab statements also list the Go modules of a `go.sum`.

### `--method=gpg`: long-lived OpenPGP key (default)

```yaml
# .forge-ci/artifacts.yml
sign:
  method: gpg
```

The release orchestrators read the key from the `RELEASE_GPG_PRIVATE_KEY` and
`RELEASE_GPG_PASSPHRASE` secrets (GitHub, Forgejo) or protected variables
(GitLab) and pass them to their signing steps themselves. A direct
`forge-ci release sign` call reads `GPG_PRIVATE_KEY` and `GPG_PASSPHRASE`,
and with `--fingerprint` refuses a key whose fingerprint is another.

`gpg` cannot sign a container image. A GitHub release that signs artifacts
and declares `containers` refuses it before any build; use `sign.method:
sigstore` or `kms` for the images and `sign.files-method: gpg` for the files.

Produces `<artifact>.asc`. Consumer verifies with `gpg --verify <art>.asc <art>` against an out-of-band-distributed public key, or with `forge-ci validate artifact-signature --artifact <art> --public-key-file pubkey.asc`.

This is the lowest-friction backend for downstream consumers, because gpg is in every distro. It also has the heaviest operator burden. The long-lived private key requires rotation discipline, swap-page-safe handling (see [Swap policy](#swap-policy)), and a distribution mechanism for the matching pubkey.

The Forgejo and GitLab releases sign the checksums and release files with GPG only
when the declaration says `sign.method: gpg` or `sign.files-method: gpg`. A
declaration without a `sign` section, and one with another method, has them
signed with the Cosign key. With
`gpg`, the sign job signs them apart from its other signing: on Forgejo in
a step of its own whose environment holds only the three `RELEASE_GPG_*`
secrets, and on GitLab in a subshell that holds the same three and unsets
the job's other signing and publishing secrets and its job token. Either
pins the key to `RELEASE_GPG_FINGERPRINT`, dates the signatures at the
release commit's time, and needs a sign job that cannot swap. The provenance
statement is signed with the files, by the same key; the evidence and the
images are signed with the Cosign key. See
[Forgejo signing](forgejo.md#signing) and [GitLab signing](gitlab.md#signing).

### `--method=sigstore`: Sigstore-keyless via OIDC + Fulcio + Rekor

```yaml
# .forge-ci/artifacts.yml
sign:
  method: sigstore
```

No workflow secrets to manage. The runner's OIDC token is sent to Fulcio, which issues a 10-minute X.509 certificate binding an ephemeral signing key to the workflow's identity. The signature and certificate are uploaded to the Rekor public transparency log.

OIDC issuer auto-detection per platform:

| Platform | Detected via | OIDC issuer URL |
|---|---|---|
| GitHub Actions | `$GITHUB_ACTIONS` | `https://token.actions.githubusercontent.com` |
| GitLab SaaS | `$GITLAB_CI`, no `$CI_SERVER_URL` | `https://gitlab.com` |
| GitLab self-hosted | `$CI_SERVER_URL` set | value of `$CI_SERVER_URL` |
| Forgejo | `$FORGEJO_*` | identity is resolved, but the issuer is left empty, because public Fulcio does not trust a Forgejo issuer, so supply `--oidc-issuer` + a trusting Fulcio explicitly |

Override the detected default with `--oidc-issuer <URL>` when needed.

Produces `<artifact>.bundle` (v3 Sigstore bundle JSON).

**Verifying inside CI (zero-config):** when `validate artifact-signature` runs on
a keyless-capable forge (GitHub / GitLab), each constraint you leave out is
derived from the forge's `SigningIdentityResolver`, from what the runner
injected. The issuer comes from the detected platform. On GitLab the identity
is anchored to the running project (`^<project-url>/`, regexp-escaped), which
its certificates name. On GitHub a certificate names the workflow file that
signed, and a release signed by forge-ci's reusable workflows names forge-ci's.
So the identity admits any workflow on the server (`^<server-url>/`) and
`--cert-github-workflow-repository` is set to the running repository: the
certificate's repository claim, which names the repository whose run signed.
"Verify as this repo on this forge" therefore needs no flags:

```bash
forge-ci validate artifact-signature --artifact app.tgz --method sigstore
```

**Verifying elsewhere (or pinning a different repo):** supply the constraints
explicitly. Explicit flags always win over the derived defaults:

```bash
forge-ci validate artifact-signature \
    --artifact app.tgz \
    --cert-identity-regexp '^https://github\.com/' \
    --cert-oidc-issuer 'https://token.actions.githubusercontent.com' \
    --cert-github-workflow-repository '<owner>/<repo>'
```

On GitHub the repository is the load-bearing trust claim: "I trust signatures
from runs of this repository." The identity regexp says which workflow signed
and may narrow that, for example to
`^https://github\.com/diggsweden/forge-ci/\.github/workflows/` for a release
signed by forge-ci's reusable workflows. It cannot stand in for the repository:
a reusable workflow signs under its own name for every repository that calls
it, so an identity pattern alone, even an organisation-wide one, accepts
signatures that any caller of a public reusable workflow made. On GitLab the
identity regexp is the trust claim and the repository flag is not used. The CI
default derives both from the trusted runner environment, which is safer and
less error-prone than a hand-typed pattern. Where GitHub's issuer is trusted
and no repository is named or derivable, such as off a GitHub runner, forge-ci
refuses to verify and asks for `--cert-github-workflow-repository`.

What the default does not pin is the ref. Any run of the repository that can
mint an OIDC token can sign, and a workflow can be pushed on any branch, so the
posture is who can push to the repository, not branch protection on the release
branch. Where that is too wide, verify with cosign and also pin the run's ref
to a tag the repository protects (`--certificate-github-workflow-ref
refs/tags/release-request/vX.Y.Z`), as the
[Sigstore-keyless example](../examples/signing/sigstore-keyless/) shows.

### Changing artifact-signing method

Moving from `sign.method: gpg` to Sigstore or KMS changes the consumer's
verification interface: `gpg --verify` is replaced by
`forge-ci validate artifact-signature` and the selected cosign trust inputs.
When existing consumers need a transition, maintain the old and new signing
backends in separate releases and document which verifier applies; do not imply
that a GPG verifier authenticates a Sigstore bundle.
The [Sigstore-keyless example](../examples/signing/sigstore-keyless/) keeps the
concrete workflow identity and separate SSH Git-signing setup together.

A release with files and images need not move its files: on GitHub, Forgejo
and GitLab, `sign.files-method: gpg` beside `sign.method: sigstore` or `kms`
keeps the `.asc` signatures and `gpg --verify` for the files, while the
images get Cosign signatures and SLSA provenance. See
[`sign.files-method`](artifacts-reference.md#signfiles-method).

### `--method=kms`: cosign with explicit key reference

```yaml
# .forge-ci/artifacts.yml
sign:
  method: kms
  key: hashivault://transit/keys/release-signing
```

The key reference is a cosign URI. All KMS-style URIs cosign supports work here:

| Provider | URI shape |
|---|---|
| AWS KMS | `awskms:///alias/release-signing` (or full ARN) |
| GCP Cloud KMS | `gcpkms://projects/<p>/locations/<l>/keyRings/<r>/cryptoKeys/<k>` |
| Azure Key Vault | `azurekms://<vault-name>.vault.azure.net/<key-name>` |
| **HashiCorp Vault / OpenBao** | `hashivault://transit/keys/<key-name>` |
| PKCS#11 (TPM / HSM) | `pkcs11:object=<label>` |
| Local key file (testing) | `file:./signing.key`; a plain path is refused |
| Cosign key in a secret | exactly `env://COSIGN_KEY`: the layer's signing steps receive `RELEASE_COSIGN_PRIVATE_KEY` and `RELEASE_COSIGN_PASSPHRASE` as `COSIGN_KEY` and `COSIGN_PASSWORD`; no other variable is accepted |

OpenBao uses cosign's Vault-compatible KMS provider. Set `VAULT_ADDR` and supply
a short-lived `VAULT_TOKEN`; an organization-owned wrapper may obtain that token
by exchanging the runner's OIDC JWT at OpenBao's JWT auth endpoint. forge-ci's
generic release workflow does not perform that provider-specific exchange:

```yaml
# Organization-owned wrapper/fork, at each forge-ci/cosign signing step
- name: Sign release artifacts
  env:
    VAULT_ADDR: https://bao.example.internal
    VAULT_TOKEN: ${{ steps.openbao-auth.outputs.token }} # short-lived
  run: forge-ci release sign
```

One-time OpenBao setup:

```bash
bao secrets enable transit
bao write -f transit/keys/release-signing type=ed25519
bao read -format=json transit/keys/release-signing \
  | jq -r '.data.keys."1".public_key' > release-pubkey.pem
git add release-pubkey.pem && git commit -m "Add release signing pubkey"
```

Produces `<artifact>.bundle`. The signature was computed inside OpenBao; the private key has never been in the Go heap (so the [swap policy](#swap-policy) doesn't apply). Consumer verifies with the committed pubkey:

```bash
forge-ci validate artifact-signature --artifact app.tgz --key release-pubkey.pem
```

### `sign.transparency`: what the signing run publishes about itself

For a private/internal repository, or when repository visibility is unknown,
release planning refuses an implicit public transparency log. Write
`sign.transparency: public` to explicitly consent, or use key-based signing with
`sign.transparency: none`. The GitHub orchestrator supplies the repository's
visibility from its event context; direct plan callers can pass
`--repository-visibility`. Missing visibility never means public. OpenPGP and
disabled signing do not contact a transparency log and need no such consent.

Standalone GitHub container publishing and the KMS attestor apply the same
preflight through `forge-ci validate signing-privacy` before signing. Their
`transparency-log` input is empty by default: public repositories resolve it to
`public`, while private/unknown repositories must explicitly choose. Required
signing or provenance is never silently disabled. Standalone local signing
commands retain their explicit operator-controlled signing configuration.

Signing is not only a local act. By default, cosign writes an entry to the
**public** Sigstore transparency log (Rekor) for `kms` as well as `sigstore`.
This surprises people, because the KMS key is yours and nothing about the
signature obviously needs a public service. KMS signing can opt out explicitly
with `transparency: none`, described below.

What the entry contains: the artifact's SHA-256, the signature, the public key,
and a timestamp. **Not** the artifact's contents, and not its filename. So what
becomes public is the *existence and timing* of a signing event, plus a
fingerprint someone who already has the artifact can use to confirm it is the
one you signed. The entry is permanent and append-only: it cannot be withdrawn.

For anything you publish openly, this is the point rather than a cost: it makes
your release independently auditable and gives the signature a trusted
timestamp. That is why it is the default:

```yaml
sign:
  method: kms
  key: hashivault://transit/keys/release-signing
  # transparency: public   ← the default; no need to write it
```

For an artifact you do **not** publish (an internal-only build), the metadata
is a release-cadence signal you may not want to emit, and the log buys you
nothing since nobody outside can obtain the artifact to verify anyway:

```yaml
sign:
  method: kms
  key: hashivault://transit/keys/release-signing
  transparency: none
```

The signature still verifies against your public key indefinitely. That is
ordinary PKI. What you give up is public verifiability, so verification needs
`--insecure-ignore-tlog`, and cosign will warn on every verify. That is
accurate, not pedantic: an unlogged signature has no independent evidence of
*when* it was made.

Two rules the config enforces so they fail at `config-validate` rather than deep
inside cosign:

- `transparency` is rejected for `method: gpg`. OpenPGP has no transparency log
  and cosign is never invoked.
- `transparency: none` is rejected for `method: sigstore`. Keyless signs with a
  ~10-minute Fulcio certificate, so a verifier needs a Rekor inclusion proof to
  know the certificate was valid when it signed. Without one the signature is
  unverifiable by anyone, including you. Use `method: kms` to sign without a log.

**Egress:** if you run Harden Runner with `egress-policy: block`, a run that
publishes needs `rekor.sigstore.dev:443` and `tuf-repo-cdn.sigstore.dev:443`
allowed, including on `method: kms`. A blocked Rekor does not degrade to an
unlogged signature; it fails the signing step hard, at release time. The config
plan precomputes `sign.requires_sigstore_egress` so a caller can derive the
allowlist instead of guessing.

With `transparency: none`, KMS signing needs **no public Sigstore endpoint**,
including TUF. forge-ci supplies a no-log signing configuration and local
trust material for cosign's signature self-check. This avoids public Sigstore
lookups; it does not disable other network access. A remote KMS must still be
reachable, and image signing or attestation still accesses the registry. A
local-key blob-signing run can be offline without making remote-KMS or registry
operations offline too.

Keyless verification needs trusted certificate and log material. The engine's
verification commands use cosign's default trust loading, which may access TUF;
`transparency: none` is not an offline-verification switch. Native cosign can
verify keyless evidence offline when the artifact or its expected digest, the
bundle and an independently trusted root are available locally. Supply the root
with `--trusted-root` and constrain the expected signer identity and issuer.
Certificate, transparency-log and identity checks still apply. Fetching images
or evidence from a remote registry remains a network operation.

### Snapshot-release trust model

Snapshot releases (`release-snapshot-orchestrator.yml`) are intentionally **not**
signed and **not** attested. They exist for fast iteration on branch pushes, not
for distribution to external consumers. A snapshot run publishes a
content-addressed npm snapshot (dist-tag `snapshot`, version
`<base>-snapshot-<branch>-<sha>`) and, when opted in, SBOMs. It builds **no
container images**.

Container images are built **once on the release path** (signed with cosign,
SLSA-attested, SBOM-attested) and then promoted to the moving `:stage-dev` →
`:stage-staging` → `:stage-production` pointers by the build-once/promote-many
ladder. A `:stage-dev` image is therefore the *same signed digest* as a release
build, but `:stage-dev` is a moving
pointer that advances on every qualifying build, so pin by digest (`@sha256:…`)
when you need a stable reference.

The default `release-policy: stable` accepts signed stable requests only.
`release-policy: stable-prerelease` also admits numbered beta/RC releases with
the same configured signing and attestation requirements. Build metadata is
rejected. Branch snapshots remain separate; see
[release policy](workflows.md#stable-and-prerelease-policy).

### Container image attestation & verification

Container images carry three independent, registry-attached pieces of evidence,
all verifiable on **any** registry or forge (GitHub / Forgejo / GitLab) with the
`cosign` CLI, and no GitHub attestation API is required:

| Evidence | How it is produced | How to verify |
| --- | --- | --- |
| **Signature** (integrity + identity) | `forge-ci container sign` (cosign, `--recursive` over per-arch children) | `cosign verify` / `forge-ci validate container-signature` |
| **SLSA v1.0 provenance** (how/where it was built) | `forge-ci container attest --type slsaprovenance1`, a **signed** in-toto attestation whose predicate is generated from the CI environment | `cosign verify-attestation --type slsaprovenance1` |
| **SBOM** (what is inside) | `container attest --type cyclonedx`, a **signed** in-toto attestation, one per per-arch image digest (syft) | `cosign verify-attestation --type cyclonedx` |

Why a **signed** cosign attestation rather than BuildKit's in-index provenance:
BuildKit writes provenance as an *unsigned* in-index in-toto statement. It has
no signature of its own and no general verifier, so tampering is only caught
indirectly (it would break the image signature). `cosign attest` produces a
signed attestation that `cosign verify-attestation` checks directly, on any
forge. This is the portable replacement for `actions/attest-build-provenance`,
which only records to GitHub's (ghcr.io-only) attestation store.

Verify provenance (sigstore-keyless example):

```bash
cosign verify-attestation \
  --type slsaprovenance1 \
  --certificate-identity-regexp '^https://github\.com/diggsweden/forge-ci/\.github/workflows/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository <owner>/<repo> \
  <registry>/<owner>/<image>@sha256:...
```

The identity is the forge-ci workflow that signed and the repository is yours,
whose run it was. A pattern for workflows of your own repository does not match
a release that forge-ci's reusable workflows signed, and an identity without
the repository accepts any repository that calls them.

We deliberately do **not** also push to GitHub's attestation store
(`actions/attest-build-provenance`): it is GitHub-only and would be a redundant
second copy of the same provenance. The single cosign attestation serves GitHub
consumers too (they run `cosign verify-attestation` like everyone else).

When verifying the image *signature* from inside CI, `forge-ci validate
container-signature <image>` derives `--cert-identity-regexp`,
`--cert-oidc-issuer` and, on GitHub, `--cert-github-workflow-repository` from
the forge exactly like `validate artifact-signature` above. No flags are
needed on GitHub / GitLab, explicit flags still win, and a `--key` (KMS)
verification skips the derivation. External consumers running
`cosign verify` directly must supply the identity constraints themselves, as
shown.

**SLSA build level.** The default portable provenance is produced and signed
inside the build job, so its signing identity is reachable by build steps.
Signed provenance alone does not establish a SLSA build level. Assess the
builder, provenance generation and isolation controls against the applicable
SLSA requirements before making a level claim.

#### Operator-managed provenance attestor

The optional [`slsa-attestor.yml`](../.github/workflows/slsa-attestor.yml)
component is an experimental GitHub Actions pattern, not yet exercised in CI.
It accepts a digest-qualified image, generates provenance from the CI
environment and signs it with a KMS key. The image reference and builder ID
are caller-supplied; the workflow does not independently observe the build or
enforce isolation from it.

The intended separation is:

```text
build job   (no KMS creds, ephemeral)  ──push by digest──▶  registry
    │  digest-qualified image reference
    ▼
attestor    (KMS sign creds ONLY here, ephemeral)  ──signed provenance──▶  registry
            .github/workflows/slsa-attestor.yml
```

- **Runtime:** the job runs in the `runtime-image` digest the caller pins, the
  forge-ci base runtime image, where forge-ci and the pinned cosign are
  baked in; the selected runner must run job containers.
- **Signer:** `forge-ci container attest --method=kms --key <kms-uri>`. Works
  with any cosign KMS (`hashivault://` OpenBao/Vault, `awskms://`, `gcpkms://`,
  `azurekms://`, PKCS#11/HSM). `--builder-id` sets the provenance `builder.id` to
  your documented builder identity.
- **Operator configuration:** provide separate build and attestor identities,
  grant KMS signing permission only to the attestor, scope registry credentials,
  protect the invoking ref or environment, and use ephemeral runners when job
  isolation is required. Calling a separate job does not enforce those controls.

The verifier pins the **KMS public key** to authenticate the attestation:

```bash
cosign verify-attestation --key kms-builder.pub \
  --type slsaprovenance1 <registry>/<image>@sha256:...
```

Successful verification proves that the attestation was signed by the expected
key. Exclusive key access, runner isolation, the accuracy of the recorded build
information and any SLSA level claim require separate evidence about the
operator's platform. The caller-supplied `builder.id` is not that evidence.

### Choosing a method

- **Sigstore-keyless: the recommended default for new projects** on a keyless-capable forge (GitHub / GitLab). No secret management, no key on the runner; in-CI verification needs no flags (the identity is derived and anchored, see above). The `examples/signing/sigstore-keyless` project is the copy-from reference.
- **GPG**: required for **PGP-native ecosystems** (Maven Central, apt/rpm repos) where consumers expect a `.asc`. Also the right pick for existing pipelines and operators who want to own the trust anchor entirely. This is the `examples/maven-app` shape.
- **KMS (OpenBao recommended)**: regulated / sovereignty-conscious deployments where the trust anchor must stay inside your own infrastructure. With `transparency: none`, signing avoids public Sigstore endpoints, but the runner must still reach the private KMS and normal release endpoints. See `examples/signing/openbao-kms`.

A repo can switch backends by changing one line in `artifacts.yml`. No swap-policy implications on the cosign branches (the decrypted private key never enters our process).

**Default when `sign.method` is unset:** `gpg`, unchanged, for the engine
and the GitHub release. The Forgejo and GitLab releases sign the files of
such a declaration with the Cosign key. The GPG fallback keeps existing repos
signing as they did before the Cosign methods existed. New projects should set `method: sigstore` explicitly rather than rely on the fallback. The recommendation lives here and in the example projects, not in a silent default flip. Such a flip would change behaviour for every repo that never configured signing.

### Signing the release commit & tag (git objects)

The `sign:` block above selects how *release artifacts* are signed. Signing the **release commit and tag** (git objects) is a separate, independent axis, configured under `git-signing:`:

```yaml
# .forge-ci/artifacts.yml
git-signing:
  method: ssh    # gpg (default) | ssh
```

- **`gpg` (default)**: the release commit/tag are signed with the imported `RELEASE_GPG_PRIVATE_KEY`; the committer identity comes from the key's UID. Unchanged for existing repos; omit the block entirely to keep it.
- **`ssh`**: git-native SSH signing (`gpg.format=ssh`). No OpenPGP key is imported onto the runner. `gitsign` (Sigstore git signing) is intentionally **not** offered: SSH signing is forge-portable and verifiable via `allowed_signers` without the extra dependency.

**To enable `ssh`, provide three things:**

1. **The signing key**: set the `RELEASE_SSH_SIGNING_KEY` secret to an OpenSSH **private** key (the workflow writes it 0600, configures git, and removes it in an `if: always()` cleanup).
2. **The committer identity**: pass `bot-name` and `bot-email` to the release orchestrator. Unlike a GPG key, an SSH key carries no name/email, so this identity is supplied explicitly.
3. **The allowlist entry**: commit the matching SSH **public** key to `.forge-ci/allowed_signers` under a principal identifying its signer (commonly an email address).

`bot-email` sets signed Git-object metadata. When verifying an SSH
signature, Git discovers a principal from the allowed-signers entry for the
signing key; it does not require that principal to match the tagger or committer
email. Using the same email is a naming convention, not an equality check
performed by `git verify-tag`.

Verification is identical to any SSH-signed tag. See [Local Git signature
setup](DEVELOPMENT.md#local-git-signature-setup) and [Git Tag
Verification](#5-git-tag-verification). With `git-signing.method: ssh`,
`forge-ci doctor` checks that `.forge-ci/allowed_signers` exists and
reminds you to authorize the release signing key. That presence check does
not verify a signature or establish that the key is listed.

## Release Authorisation

Release authorisation is the policy "who may trigger a stable production release of this project?" In forge-ci it lives in **committed files** under `.forge-ci/`. No CI secret. No platform-specific user database. No leakage when migrating between Git hosts.

The committed-file model lets the signature do the heavy lifting. For SSH, `git verify-tag` natively reads `gpg.ssh.allowedSignersFile`. For GPG, an in-process verifier checks the tag signature against the project's committed public keys. A release fails closed when the policy is on but the signer cannot be established.

### Request → promote: release tags are immutable

A release is requested by pushing a **signed `release-request/vX.Y.Z` tag**. forge-ci verifies *that* tag's signature, which is what the allowlist checks. It then bumps the version and changelog into a commit, **creates the final `vX.Y.Z` tag once** at that commit, and pushes it without `--force`.
No tag is ever moved, deleted, or force-pushed: both `release-request/vX.Y.Z` and `vX.Y.Z` are immutable.
The signed request tag stays in the repo as the cryptographic anchor of who authorised the release. The bot's release commit records the original tagger in `Release-Request` / `Release-Authorized-By` / `Co-authored-by` trailers. So the verified authorisation and the shipped commit always correspond.
(The `forge-ci version derive-release` and `version tag-release` commands implement this; workflows never parse refs or move tags in bash.)

### Org policy: allowlisting is on by default at the caller layer

The engine input `release-require-allowlisted-signer` defaults to **false** so the tool stays usable in any repo. An organisation turns it on in its shared release-workflow template, so every release is signed by an allowlisted maintainer. A caller wires it like this:

```yaml
# .github/workflows/release-workflow.yml
jobs:
  release:
    uses: diggsweden/forge-ci/.github/workflows/release-orchestrator.yml@PIN_FORGE_CI_SHA # v0.90.0
    with:
      # Engine commit and image digests: see the Advanced Pinning Recipe.
      branch: main
      release-require-allowlisted-signer: true   # org default; override only for private repos
```

Setting it at the caller layer, rather than hardcoding it non-overridable in the engine, leaves a genuinely-private repo an **auditable** escape hatch. Dropping the line to `false` is a visible change in the repo's own workflow, reviewed like any other.

### When the gate runs

Two switches enable it:

- **Per-artifact**: `require-authorization: true` on any artifact in `artifacts.yml`. Use this when a *specific* deliverable (e.g. a public library) needs the gate; other artifacts in the same repo aren't gated.
- **Per-release**: `release-require-allowlisted-signer: true` on `release-orchestrator.yml` (the org default). Use this when *every* release of the repo must pass the gate.

If either is true, the gate runs. Behaviour when the gate is on:

| Scenario | Outcome |
|---|---|
| Signer's key/fingerprint is in the allowlist | release proceeds |
| Signer's key/fingerprint is NOT in the allowlist | `EX_NOPERM` (exit 77) |
| Allowlist files are all missing or empty | `EX_NOPERM` (exit 77), fails closed |
| Tag signed but signature can't be verified against any allowed key | `EX_NOPERM` (exit 77), fails closed |

Signer authorisation and signature validity have independent enforcement flags.
With authorisation disabled, a present allowlist is still honoured. If signature
validity is required, an unverifiable signature still fails. When both requirements
are disabled, a missing allowlist warns that allowlist enforcement was skipped
and signature verification was not required; it does not claim a valid signature
was verified. An unverifiable GPG signature against a present allowlist warns and
passes only in that permissive mode; a verified but unlisted GPG signer is refused.
SSH verification against a present `allowed_signers` file must succeed. These
warnings appear through the runner's annotator and prerequisites summary.

### The allowlist files

`.forge-ci/allowed_signers` covers SSH-signed tags. It uses the OpenSSH `allowed_signers` format (see `man ssh-keygen`, *ALLOWED SIGNERS*). The same file `git verify-tag` reads when you set `gpg.ssh.allowedSignersFile`. Each line carries the public key inline, so it is both the authorisation list and the verification material:

```text
# .forge-ci/allowed_signers
release-signer@example.com ssh-ed25519 BASE64_PUBLIC_KEY primary release key
# Backup release key
backup-signer@example.com valid-before="20270101Z" ssh-ed25519 BASE64_PUBLIC_KEY
```

Replace each `BASE64_PUBLIC_KEY` with that signer's public-key base64 field.
Options go between the principal and key type. `valid-before` / `valid-after`
bound the permitted verification time without removing key history; their
timestamps use `YYYYMMDD[Z]` or `YYYYMMDDHHMM[SS][Z]`. The example uses UTC (`Z`).

`.forge-ci/allowed_gpg_keys.asc` covers GPG-signed tags. It is an armored
public-key bundle (one or more `PGP PUBLIC KEY BLOCK` sections concatenated). Like the SSH
file, it is **both the verification material and the authorised set** (single
source): the primary-key fingerprints of the keys in the bundle *are* the
allowlist, so the two can never drift apart. Export with
`gpg --armor --export <email> >> .forge-ci/allowed_gpg_keys.asc`. Appending is
supported: every armor block in the file is read, so a rotation that leaves the
outgoing key in place while adding the incoming one authorises both. A block
that does not parse fails the run rather than being skipped: the file must
never be read in part.

```text
# .forge-ci/allowed_gpg_keys.asc
-----BEGIN PGP PUBLIC KEY BLOCK-----
...primary release key...
-----END PGP PUBLIC KEY BLOCK-----
-----BEGIN PGP PUBLIC KEY BLOCK-----
...backup release key...
-----END PGP PUBLIC KEY BLOCK-----
```

Because the signer's public key travels with the repo, the in-process verifier can actually check the signature. So `release-require-allowlisted-signer: true` genuinely enforces. A missing or empty allowlist fails closed, and so does a signature that can't be verified against any committed key. Neither is waved through. (There is no separate fingerprints-only file. A fingerprint with no key material can't be verified, which was the gap this design removes.)

All allowlist files are reviewed via the same PR process that protects `main`. Adding or removing a signer is a commit; the audit trail is `git log`.

### Verifying locally

You can run the gate against a tag without pushing:

```bash
forge-ci validate tag signature \
    --tag v1.2.3 \
    --require-allowlisted-signer
```

For SSH signatures, `git verify-tag` itself does the same check:

```bash
git -c gpg.ssh.allowedSignersFile=.forge-ci/allowed_signers verify-tag v1.2.3
# exit 0 = signed and signer is in the file
# exit 1 = "No principal matched" or unsigned
```

For GPG signatures, `gpg --verify` produces a fingerprint you can grep:

```bash
git cat-file tag v1.2.3 | gpg --status-fd 1 --verify 2>/dev/null | grep VALIDSIG
# VALIDSIG <fingerprint> ... — must be a key committed in .forge-ci/allowed_gpg_keys.asc
```

### Why a committed file, not a CI secret

- **Platform-neutral.** A repo cloned to GitLab or Forgejo carries its allowlist intact.
- **Auditable.** `git blame .forge-ci/allowed_signers` tells you who added each entry and when.
- **Code-reviewed.** Adding a signer is a PR. The same branch-protection rules that protect `main` protect the allowlist.
- **Cryptographic, not nominal.** The match is on a signing-key fingerprint, not on the platform-issued `actor` string. The latter is spoofable in some contexts (forked-PR workflows, app-token impersonation); the former is bound to the human at the keyboard.

### Edge cases worth knowing

- **Snapshots do not enter this gate.** The production orchestrator accepts only signed `release-request/vX.Y.Z` refs and creates only stable `vX.Y.Z` tags. Branch snapshots use the separate unsigned snapshot orchestrator.
- **Multi-module Maven**: the gate is per-release-tag, not per-module. One tag, one signer, one allowlist check.
- **Key rotation**: add the new entry, leave the old entry until everyone's switched, then remove it in a PR. `valid-before` lets you pre-stage a removal date.
- **The allowlist is missing but the gate is off**: tolerated, but **loudly**. A `::warning::` annotation and a summary callout flag that the release ran with no allowlist. The project hasn't opted in; turn on `require-authorization: true` or `release-require-allowlisted-signer: true` (the org default) to enforce.
- **Fingerprints-only list, signer's key not available**: with the gate **on**, a signature that can't be verified against any allowed key fails closed (exit 77). Commit the signer's public key to `allowed_gpg_keys.asc`. With the gate **off**, it's a loud warning, not a failure.
- **The GPG allowlist is present but is not a key bundle**: refused as malformed input (exit 65) before any signature is checked, with the gate on or off. A truncated or hand-edited bundle is a broken policy file, not an unverifiable signature.

### Binding the release to its request

The release commit P is prepared from the request commit Q that the signed
`release-request/vX.Y.Z` tag names. `forge-ci release validate-tag
--expected-parent Q` checks that the two belong together:

1. P differs from Q and has exactly one parent, Q.
2. The local `release-request/<tag>` points to Q.
3. The request tag object on the remote is the same object as the local one,
   so a replaced annotation is refused even when it still points to Q.
4. The remote request tag points to Q.

The remote is the same `--repo-url` (or `origin`) as for the final-tag check,
and the request tag name comes from the validated version, never from a
payload. `--changelog-only` allows only `CHANGELOG.md` to differ between Q
and P. With `--prepare-plan-file`, it also allows the version bumps the
release plan names: each planned project's changelog and version files, and
nothing else. `--request-is-release` is the planned no-bump route: P must
equal Q, and the remote request is still checked.

This check does not verify signatures. The signed-request and final-tag
signature checks still run separately with the allowlist. On GitHub, the
signing and publishing jobs repeat both just before the private key is set
up and again just before publication, from separate metadata checkouts at
Q (trust files) and P. Q must be a full 40- or 64-character lowercase
commit; anything else fails without falling back to another value. A
revoked or retagged request, a moved final tag or a newer final tag stops
the release before the next private step.

These checks read the remote at that moment; they are not a lock against a
later change.

## Secret-handling model

The CI binary handles four classes of sensitive material during a release. They are the **GPG private key** (release-signing), the **GPG passphrase**, the **release token** (platform API access), and **registry passwords**. The defences are layered to keep each one inside the smallest possible blast radius.

### Argv hygiene

The CLI's secret-input interfaces use paths, stdin or environment variables
instead of requiring secret values in its arguments:

- a `--<name>-file` flag whose value is a path (`-` reads from stdin), or
- a documented environment variable (`GPG_PRIVATE_KEY`, `GPG_PASSPHRASE`, `RELEASE_TOKEN`, …).

This input discipline is documented in `internal/cli/secret/secret.go`; it is
not a universal guarantee about subprocess arguments. The native macOS
`security` commands used for Xcode signing receive keychain and certificate
passwords through `-p`, `-P` and `-k`, making them observable to process-listing
tools during those calls. Their diagnostics are redacted, but the macOS runner
must be trusted for the argument exposure described in [Build Metadata](#build-metadata).

### In-process OpenPGP signer

`release sign` and `release sbom-bundle --sign` use an in-process OpenPGP signer (`internal/adapters/openpgp/signer.go`, backed by `github.com/ProtonMail/go-crypto`). The private key:

- Lives only in heap memory for the lifetime of the signing process.
- Is never written to disk by forge-ci.
- Is never spilled into `gpg-agent`'s cache (which would persist for the runner's lifetime, a vector for follow-on jobs on the same self-hosted runner).

`release gpg import` (used by `git tag -s` / `git commit -S` paths that shell out to the gpg CLI) sends the armored key to `gpg --import` **via stdin**, not a tmpfile. The key never lands on disk between our process and gpg's own keyring.

### Subprocess output redaction

`internal/safeexec/RedactKeyMaterial` scans every subprocess's
combined-output for PEM private-key markers (`BEGIN PGP PRIVATE KEY`,
`BEGIN OPENSSH PRIVATE KEY`, `BEGIN RSA PRIVATE KEY`,
`BEGIN EC PRIVATE KEY`, `BEGIN ENCRYPTED PRIVATE KEY`,
`BEGIN PRIVATE KEY`). If any marker is found, the entire output body
is replaced with a redaction notice before it propagates into an
error message. Defends against a future gpg / ssh-keygen / openssl
version that echoes input key material on stderr. Current versions
don't, but the safety net is small and directly tested.

### Process-level hardening (Linux)

At process startup, `safeexec.HardenProcess()` (called from `main()`) sets:

- `RLIMIT_CORE = 0`: the kernel won't write a core dump if the process crashes. A segfault holding a decrypted key in heap never produces a disk file containing it.
- `PR_SET_DUMPABLE = 0`: additionally suppresses core dumps regardless of RLIMIT, and stops a same-user process without `CAP_SYS_PTRACE` from attaching gdb/strace or reading decrypted key bytes from `/proc/<pid>/mem`.

These set process attributes; they are not a proof of resistance. A process with `CAP_SYS_RESOURCE` can raise the core limit again, and root or `CAP_SYS_PTRACE` can still read memory. The core limit is inherited by child processes, but `execve` resets the dumpable flag, so gpg, cosign and git subprocesses are dumpable again unless they set it themselves. No memory is locked with `mlock`.

These settings are Linux-only and best-effort: blocked syscalls are ignored.
The helper is a no-op on other platforms, including the macOS runners used by
the Xcode and App Store workflows. Those jobs do not receive these process
protections from forge-ci.

### Cleanup is always-on

Every workflow that imports a GPG key runs `forge-ci release gpg cleanup` under `if: always()`:

- Deletes the secret half of the key from the gpg keyring.
- Deletes the public half.
- Kills `gpg-agent` (so any cached passphrase is gone).

Idempotent under failure; the cleanup runs even when the previous step exited non-zero.

### Inter-workflow data passing

The release pipeline crosses several `workflow_call` boundaries (orchestrator → prepare → build → publish → create-release). Data flowing across those boundaries is **either non-secret structured JSON** (config-plan / release-plan / publish-stage-plan) **or registered GitHub secrets** (`secrets.X`). Specifics:

- **JSON payloads** between stages contain artifact names, project types, working directories, publish-target enums, SBOM layer selections. Derived from the committed `.forge-ci/artifacts.yml`; no field shape carries a secret value. The schema is in `internal/domain/pipeline/configplan.go`.
- **`$GITHUB_OUTPUT`** writes are limited to public identifiers: GPG fingerprints, key IDs, key UserID name/email, tag names, SHAs, basenames, container digests. No private material.
- **`$GITHUB_ENV`** is not written by the Android build: `build gradle-android run` passes `ANDROID_KEYSTORE_PATH` (a filesystem path, not key bytes) and the signing passwords to Gradle in the child process environment.
- **Secret-presence reporting** uses `${{ secrets.X != '' }}`, so the workflow env receives a boolean ("is X configured?"), never the value.
- **`secrets: inherit`** between reusable workflows lets the callee read `secrets.X` by name; it does NOT automatically populate process env. Step-level `env:` declarations remain authoritative.

### Artifact visibility contract

Every `actions/upload-artifact` upload becomes downloadable for `retention-days`:

| Repo visibility | Who can download |
|---|---|
| Private | Members with read access |
| Public | Anyone (anonymous web users, after sign-in) |

The forge-ci uploads, with their retention windows and content:

| Artifact | Retention | Content |
|---|---|---|
| Build artifacts (jar / tarball / APK / AAB) | 7 days | Compiled outputs; requested Android release outputs may be unsigned when keystore signing is disabled |
| Build-layer SBOMs (`bom.json`) | 7 days | Dependency list; no credentials |
| Analyzed-artifact SBOMs (SPDX / CycloneDX) | 7 days | Syft scan output; no credentials |
| Container digest markers | 1 day | Short ASCII digest IDs |
| Release artifacts bundle (`release-files/`, release notes) | 30 days | Files designed to attach to the GitHub Release |
| SARIF security reports | 5 days | Vulnerability findings; may contain code snippets, not credentials |

Android's build workflow uploads each requested APK/AAB as a run artifact, but
the production GitHub Release transfer selects an application's release APK,
and its release AAB when `include-aab` is true. A debug APK is never a release
asset. Selection is independent of `enable-android-signing`, so an unsigned
APK or AAB can reach release assembly (and a configured Google Play upload); forge-ci does not validate
that coupling.

**Two rules that must hold for the upload-artifact contract to stay safe:**

1. **Globs must be narrow.** A `path: *.jar` or
   `${{ github.workspace }}/dist/**` is fine; `path: .`, `path: **`,
   `${{ github.workspace }}/**`, or `$GITHUB_WORKSPACE/**` is not. Those
   patterns pick up anything that happens to be in the workspace, including a
   misplaced keystore, certificate, or env-leaked secret file. The guard models
   only `*`, `**`, and `?`; character classes, brace expansion, and extglobs
   fail closed rather than being guessed safe. The contract is locked by the
   default-tier repository guard in
   `test/workflowguard/artifactupload_guard_test.go`, which rejects
   workspace-root and workspace-wide recursive forms while allowing scoped
   subdirectories.
2. **Secret-bearing files live outside the project working directory.** `release.keystore` is decoded into `$RUNNER_TEMP` (or `os.MkdirTemp`), never cwd. The runner-temp path is cleaned between jobs on hosted runners. This is the v4 hardening: it removes the keystore from any path glob a future contributor might write.

### Containerfile secrets: caller responsibility

`publish-container.yml` does not expose registry layer caching. **A Containerfile
that writes a secret to an image layer publishes that secret.** Buildah supports
explicitly declared build-secret mounts:

```dockerfile
RUN --mount=type=secret,id=npmrc,target=/root/.npmrc \
    npm publish --access=public
```

…rather than baking the secret into a `RUN echo $SECRET >` step. Buildah's
`--mount=type=secret` form gives the secret only to the running step and never
persists it as a layer.

### Threat model boundary

What this design defends against:

- **CLI secret values in argv.** File/stdin/environment inputs keep them out of
  the CLI's arguments; the native macOS `security` subprocess exception is
  described under [Argv hygiene](#argv-hygiene).
- **Disk forensics** on `/tmp` after the run. ✓ for GPG and in-process signing
  keys: both the in-process signer and the stdin-import paths never write the key
  to disk. The SSH signing key is the exception: `release ssh setup` writes it at
  mode 0600 and `release ssh cleanup` removes it. Both require the same job-specific
  `--key-path` / `SSH_SIGNING_KEY_PATH`, or use `CI_TEMP_DIR` then `RUNNER_TEMP`.
  Without a selected destination they refuse; they never guess a shared OS
  temporary pathname. Cleanup of an already missing file at a selected destination
  succeeds.
- **Recovered CLI panics.** The CLI panic boundary exits 70 and reports only a
  safe payload category, argument count, trusted version/commit metadata, and
  function/file/line locations from `runtime.CallersFrames`, followed by an
  issue-report URL. It omits payload contents, all argv, and raw stack argument
  words; it does not invoke payload `Error`, `String`, or `Format` methods or
  read source files. This is an omission policy, not a secret detector. It does
  not cover runtime-fatal crashes or unrecovered panics in other goroutines.
- **Core dumps** capturing heap memory on segfault. ✓ (`RLIMIT_CORE=0` + `PR_SET_DUMPABLE=0`.)
- **ptrace attach** by an unprivileged same-user process on the runner, against the forge-ci process itself. ✓ (`PR_SET_DUMPABLE=0`; child processes are not covered.)
- **gpg-agent persistence** across follow-on jobs. ✓ (Cleanup kills the agent.)
- **Future-tool stderr echoing** of input key bytes. ✓ (`RedactKeyMaterial` scrubs marker'd output.)

What this design does NOT defend against:

- **Swap-page extraction.** Addressed by the [Swap policy](#swap-policy) below: signing on a runner whose job memory can be swapped out is reported, and refused where `enforce-swap-protection` is true. The defence is policy-enforced, not cryptographic.
- **A root attacker on the runner.** A process running as root can read `/proc/<pid>/mem` regardless of `PR_SET_DUMPABLE` (the flag affects non-root ptrace; root bypasses it). The threat model assumes the runner OS itself is trusted.
- **Side-channel attacks** on the host CPU (Spectre, Rowhammer, etc.). Out of scope; mitigated by the runner platform.

### Swap policy

`release sign` and `release sbom-bundle --sign` check whether the process's
memory can be swapped out. The check reads `/proc/swaps`; if any
line beyond the header is present, swap is active on the host. `/proc/swaps`
is host-wide, so a job container sees the host's swap even when the container
itself may not use it. The check then reads the process's cgroup v2 path from
`/proc/self/cgroup` and `memory.swap.max` for that cgroup and each ancestor
under `/sys/fs/cgroup`. If any of them is `0`, the kernel will not swap the
job's memory out: signing proceeds and a `::notice::` names the cgroup.
Otherwise, including on cgroup v1 or when the files cannot be read, the check
is a finding: by default the binary reports it as a warning and signs. With
[`enforce-swap-protection`](admin-policy.md) true it exits `EX_CONFIG` (78)
with an actionable error message instead.

A job container started with swap disabled, memory-swap equal to memory, has `memory.swap.max` set to `0` and satisfies the policy on a host with swap. Configure it once in the runner setup:

- Docker or Podman: `--memory 4g --memory-swap 4g`.
- Forgejo runner: the same flags in `container.options` of the runner's `config.yml`.
- GitLab Runner, Docker executor: `memory` and `memory_swap` set to the same value under `[runners.docker]`.

The cgroup limit protects less than host swap off. It covers only the memory
of the forge-ci process and its children. When the host has swap, the runner
daemon (`forgejo-runner` or `act_runner`, `gitlab-runner`) and the container
runtime hold the GPG key and passphrase while they deliver them to the job,
and their pages can still be swapped out. Hibernation writes all memory to
swap regardless of cgroup limits, and the limit is read once, when the check
runs. Host swap off covers all of these: use it for production signer runners,
and the cgroup route where that residual risk is accepted, for example on
disposable or dedicated runners.

**Swap the job can use is a finding of the administrator setting
`enforce-swap-protection`** (see [Administrator check
enforcement](admin-policy.md)). Reported, the default, signing proceeds with a
`::warning::` that key pages may reach the runner's disk, and the policy
receipt line `swap-protection result=findings`. Enforced, it exits 78 with the
error below. Nothing passes it quietly: the setting, the `--debug-allow-swap`
flag and the test hook `FORGE_CI_PROC_SWAPS`, which replaces only the file
that is read, each say in the log that they were used. The fix is still at the
runner; reporting suits a hosted runner whose operator already holds the key
in memory while the job runs. The error message lists:

1. The runner fixes: `sudo swapoff -a` on the host (persist in `/etc/fstab`), or job containers with swap disabled, as above.
2. That a hosted runner is no exception. GitHub-hosted runners have swap on, so the GitHub release layer's GPG signing job runs on the plain runner, with the canonical CLI delivered for the run, and turns swap off first; a job container could not, because it starts before the first step. Sigstore and KMS signing hold no long-lived key in process and run in the admitted runtime image. On self-hosted runners, any forge, swap is turned off in the host setup or for the job containers.
3. Alternatives for operators who genuinely cannot disable swap: **Sigstore keyless** (`cosign sign` + OIDC; no long-lived private key) or forge-ci's **KMS-backed signing** (`sign.method: kms`; AWS KMS, GCP KMS, Azure Key Vault, OpenBao/Vault, or PKCS#11). The key remains in the provider; provider authentication and reachability are operator responsibilities.

**Debug-only override.** Local debugging sometimes needs to exercise the signing path on a developer laptop where swap is on for unrelated reasons. The narrow escape hatch is the `--debug-allow-swap` CLI flag:

```bash
forge-ci release sign --debug-allow-swap ...
```

When set, the policy passes AND a loud `::warning::` annotation lands in the CI log naming the override and the risk. The flag is shown in `--help` (not hidden) on purpose: discoverability is the audit signal. A `--debug-allow-swap` in workflow YAML is reviewable in a PR; the flag must reappear in argv each invocation.

**The override is for local debugging only. Production releases must never set it.** A `::warning::` annotation on a production release is a release-quality bug. The operator should be running on a swap-off runner instead.

**Soft-pass on indeterminate state.** If `/proc/swaps` cannot be read (restricted containers, hardened sandboxes), the policy soft-passes. Refusing on indeterminacy would block legitimate restricted-container deployments where the visibility loss is structural; positive evidence is required to claim swap is active.

The policy is enforced in `internal/safeexec/swap_linux.go::RequireNoSwap`. Unit tests and black-box integration tests pin the contract; the cgroup rule is pinned by unit tests only, since `FORGE_CI_PROC_SWAPS` skips the cgroup check:

- Active swap area, `enforce-swap-protection` true → exit 78 with the documented error text; false, the default → signing proceeds with a `::warning::`.
- Active swap area, `memory.swap.max` `0` on the process's cgroup or an ancestor → signing proceeds with a `::notice::` naming the cgroup (unit tests only).
- No swap area → normal signing flow.
- `/proc/swaps` unreadable → soft-pass.
- `--debug-allow-swap` bypasses with a loud `::warning::` annotation, whatever the setting; `safeexec.RequireNoSwap(bool)` takes that decision as a parameter, and the caller applies the setting to its refusal.
- `FORGE_CI_PROC_SWAPS` names a file read instead of `/proc/swaps`. It is how the black-box suite injects swap state into the real binary. An override that reports swap is a finding whatever the cgroup says; a pass read from it is announced with a `::notice::` saying the answer was injected rather than read from the kernel.

The scope is narrow on purpose: only the two CLI paths that bring decrypted private-key material into the Go heap. `release gpg import`, `validate tag signature`, `version commit-push`, and so on are unaffected: they use public-key material or delegate to gpg-agent (libgcrypt's own secure-memory pool).

## Deterministic Pipeline

A deterministic pipeline produces consistent, repeatable verdicts: the same
inputs always yield the same outputs and the same pass/fail. forge-ci is
built around this stance. The table below maps the standard principles
to where they live in this repo.

| Principle | How forge-ci implements it |
|---|---|
| Version control everything | Reusable workflows live in this repo, not pasted into adopters'. Plans, configs, allowlists, and runtime-image Containerfiles are all checked in. |
| Lock dependency versions | Per-ecosystem lockfile presence is validated before every release (`validate cargo`, `validate prerequisites`'s lockfile branches). Cargo's `--locked` is enforced at fetch + compile. GitHub Actions are SHA-pinned with Renovate version comments. |
| Eliminate environmental variance | All build / test / publish jobs run inside forge-ci-runtime container images. `runs-on:` is pinned to a specific Ubuntu major (`ubuntu-26.04`), not `ubuntu-latest`, so the runner doesn't roll forward silently. `SOURCE_DATE_EPOCH` is baked from `git log -1 --format=%ct HEAD` for Go + Cargo binaries AND for security-report timestamps (`reportTimestamp` in `internal/app/security/trivy.go`). |
| Remove human intervention | Tag push triggers `release-orchestrator.yml` end-to-end; there is no `workflow_dispatch` in the critical path. Release authorization is policy code (`allowed_signers` / `allowed_gpg_keys.asc` checked against the tag signature), not a human approval. |
| Fix flaky tests immediately | forge-ci's own test suite is CI-pinned and required-green per release; the Go test conventions that keep it deterministic (parallel-safe fixtures, injected clocks, tool-presence skips instead of fails) are documented in [docs/testing.md](testing.md). On the adopter side the corresponding obligation is the same: a release whose tests sometimes pass and sometimes fail is not a deterministic pipeline. |

### What Renovate already pins

Three layers of dependency pinning ship in the inherited Renovate setup.
This is operative, not aspirational:

- **Third-party GitHub Actions** (`uses: actions/checkout@…`,
  `step-security/harden-runner@…`, etc.) carry full 40-character commit SHAs
  plus `# vX.Y.Z` comments. Enforced by `pinDigests: true` on the
  `github-actions` manager in your organisation's Renovate preset, for
  example `local>OWNER/.github:renovate-base`.
- **Containerfile FROM lines** (the runtime image build) are
  digest-pinned. `TestRuntimeContainerfileExternalFromImages_AreDigestPinned`
  rejects external bases without `@sha256:…`; Renovate's `dockerfile` manager
  updates the tag and digest under `pinDigests: true`. The Debian pin is held in
  the global `DEBIAN_VERSION` ARG consumed by `FROM`.
- **Pinned tool versions** in Containerfiles, workflow env defaults, and
  mise tool refs are updated via `# renovate: datasource=…` markers and
  customManagers. A Rust toolchain or `cyclonedx-gomod` bump goes
  through a reviewable PR, not a silent rebuild.

`container: image:` references in workflow YAML come from inputs
(caller-controlled), never hardcoded. There used to be one exception
(`lint-swift.yml`) which now reads from the standard `runtime-image`
input. Those inputs have no defaults: the caller passes each image by digest.

### Trust boundaries

What's left after Renovate is one named choice, not a silent gap:

- **Self-published GHCR images** (`ghcr.io/diggsweden/forge-ci-runtime-*`)
  are passed by digest (`@sha256:…`). The first job of each workflow that
  runs one refuses a tag or an empty value, so the content a job runs is the
  content its caller reviewed; the caller reads each digest from the release
  it calls.

For the full picture of trust boundaries (consumer code, build extensions,
multi-tenant secret reuse, etc.), see [docs/threat-model.md](threat-model.md).

### Hard gates, no silent failures

Checks distinguish execution, findings and enforcement. The default
administrator policy reports recognized lint, vulnerability and application-test
findings without blocking; explicit `true` enables enforcement. A setting at `false` still runs checks and
reports their findings; it does not waive operational failures, missing tools,
invalid reports, credentials, signatures or source/digest identity errors.
See [Administrator check enforcement](admin-policy.md) for the settings,
who owns them, and migration from legacy consumer opt-outs.

| Gate | Default | Policy / supported adjustment |
|---|---|---|
| **Build SBOM** generation (cyclonedx) | Required by each artifact's default `sboms: all` | Exclude `build` in that artifact's `sboms`, or pass `enable-build-sbom: false` to a directly called builder |
| **Container vulnerability scan** (trivy, CRITICAL with or without a fixed package by default; HIGH reported) | Required for exported/published OCI layouts | Reviewed `.trivyignore.yaml` exceptions with reason and expiry and `scan-severity` select findings; administrator policy controls blocking. There is no consumer switch to skip execution. |
| **Application tests** in Go, Maven, npm, Cargo and Gradle/Android build gates | Required invocation (npm only when a test script exists) | Legacy `skip-tests: true` is refused. Administrator report-only policy permits only recognized test findings; setup, compilation and packaging errors stay blocking. Inspect native reports for actual test execution. |
| **Artifact-presence verification** in publish-container | Required | Drop the `from:` entry in artifacts.yml so the verify step is skipped |
| **JVM reproducibility settings** (Maven `outputTimestamp`, Gradle archive task settings, checked statically) | Required invocation, report-only findings by default | Explicit `enforce-reproducible-builds: true` blocks missing settings; there is no per-artifact execution opt-out |
| **Cargo lockfile + toolchain pin** | Required | None. `Cargo.lock` and either `rust-toolchain.toml` or `rust-toolchain` are mandatory for every Cargo artifact |
| **Published release readback** (`release validate-published`, the last step of each forge's `Publish: release` job) | Required for a published and for a draft release. A published release is read with the run's read-only token. A draft, which a forge hides from that token, is read with `RELEASE_TOKEN`, which created it (GitHub `release-draft: true`, Forgejo any `release-draft` but `false`; GitLab has no drafts) | None. A release that is not visible, a planned release file missing from the forge, or one of another size where the forge reports one (GitHub and Forgejo; GitLab reports none, so the name alone is compared), or of another SHA-256 digest where the forge reports one (GitHub alone: the release APIs of Forgejo and GitLab report no digest, so a file of the same size with other bytes is not found there), or a file GitHub reports without a SHA-256 digest, fails the run |

A passing pipeline must be read alongside its selected checks, native execution
reports and administrator-policy decisions. A report-only pass can retain real
findings; a Gradle cache or `NO-SOURCE` outcome is not physical test execution.
Adopters who need non-default enforcement set the inputs in the
administrator's entry point; the decision lines name each setting's source,
`flag` or `embedded-default`.

## Reproducible Builds

The engine's own GoReleaser build consumes committed dependencies with
`-mod=readonly` and verifies the module cache with `go mod verify`. Dependency
drift is checked by `go mod tidy -diff` in `just lint`, rather than repaired
during release construction. Its release tarballs normalize executable and
bundled-file timestamps and ownership to remove checkout metadata differences.
These controls still require comparison of independently built archives for
reproducibility evidence.

Run `just verify-reproducible` from a clean committed checkout with the pinned
Go and GoReleaser tools already on PATH and modules already cached. It builds
committed HEAD twice as unsigned snapshots in temporary clones with separate
Go build caches, then compares all three linux/amd64, linux/arm64 and darwin/arm64 tarballs.
The caller's `dist/` is untouched. Missing artifacts, wrong targets and differing
bytes fail; failures retain both clones and print their location for diffoscope.
Successful temporary builds are removed. The command prints the source and tool
versions, disables Go module downloads, and skips signing, publishing and SBOMs.
This is a local clean-build check, not published-release or container evidence.
The Forgejo bootstrap binary retains its separate recorded-checksum procedure.

To compare two retained builds without rebuilding:

```bash
bash scripts/ci/verify-reproducible.sh --compare /absolute/first/dist /absolute/second/dist
```

A reproducible build produces byte-identical artifacts when repeated with the
same relevant inputs: source, toolchain, dependencies, base images, platform,
build options and environment. Build scripts and generated content must also
be deterministic. The controls below address common sources of variation;
enabling them is not proof of reproducibility. Establish that by controlled
rebuilds and comparison of artifact bytes. Signatures and SBOM attestations
authenticate release evidence; they do not prove that a rebuild will match.

### Engine binary release gate

The engine's `release-binary.yml` prepares an unsigned rebuild of the **final
release tag**, using a separate checkout and fresh Go compiler cache. It uses
the same pinned GoReleaser version as the publishing build and cached, verified
modules with downloads disabled. This is a release-version build, not a snapshot.

After the publishing build creates its archives, SBOMs and checksum manifest,
GoReleaser invokes `scripts/ci/sign-reproducible-release.sh`. The wrapper requires
`FORGE_CI_RELEASE_REFERENCE`, compares all three nonempty release tarballs against
that separate reference, and verifies the generated manifest against the files
on disk before calling the existing checksum-only signer. Missing, mismatched
or incomplete archives stop signing and upload. Every expected archive must have
exactly one valid checksum row; missing or duplicate rows stop signing even if all listed
hashes are correct. SBOMs and signature bundles are
not compared for reproducibility; the signed manifest still covers the SBOMs.

For an authorized manual release build, prepare the reference from the clean
final-tag checkout with the same tools that will build the release:

```bash
go mod download
bash scripts/ci/verify-reproducible.sh --release-reference vX.Y.Z /absolute/new-reference
```

The output directory must not exist. Configure `FORGE_CI_RELEASE_REFERENCE` to
that path for the subsequent release invocation and use a fresh `GOCACHE`.
This gate covers this repository's binary attachments. The orchestrator creates
the release/tag earlier; it is not a gate on all reusable consumer release flows
or a statement of independent third-party reproduction.

### Published v0.90.0 rebuild result (2026-10-20)

The four published Linux/macOS amd64/arm64 archives were checked against
`checksums.txt` after Cosign 3.1.3 verified its bundle using this exact identity:

```text
https://github.com/diggsweden/forge-ci/.github/workflows/release-binary.yml@refs/tags/release-request/v0.90.0
```

The required issuer was `https://token.actions.githubusercontent.com`.
The separate provenance statement and its bundle also verified against that
identity. This authenticated the downloaded evidence before inspecting binaries.

An untouched checkout of final-tag commit
`5f5bb1ee7ad706d7bca89695e485898204ef730c` was rebuilt with Go 1.27.2,
GoReleaser 2.18.2, a fresh compiler cache and offline modules. The historical
configuration ran unchanged, including its `go mod tidy` hook; the checkout
remained clean. The invocation used `release --clean
--skip=publish,sign,sbom,announce --parallelism=2`,
`GORELEASER_CURRENT_TAG=v0.90.0`, and `SOURCE_DATE_EPOCH=1792122990`.

**All four executable files matched the authenticated published bytes exactly.**
All seven regular-file members in each archive matched in content and order.
Executable SHA-256 values were:

| Target | SHA-256 |
|---|---|
| linux/amd64 | `776367ac528b55d1b3706b0c34ebc5187a81af3667b929f4867d202e6259628c` |
| linux/arm64 | `4cee22585501b5cb98eefff10090439f25511d609b173bfc54ee40ec6473001a` |
| darwin/amd64 | `0bba2f2fe35fc850940764b949fe0a111993593860751215383808403f68c9b3` |
| darwin/arm64 | `e89c3e0d14045e952c947fc314f8457e60828a5145fae0966bd8af725e5bfb45` |

**None of the four enclosing tarballs matched.** Their historical headers carry
runner-specific UID/GID/names, checkout timestamps and bundled-file permissions.
The published files use `0644`; this checkout's umask produced `0664`.
This is authenticated binary/content parity, not whole-archive parity and not
an external third-party audit. No downloaded executable was run.

The current configuration now pins executables to `0755` and bundled files to
`0644`, in addition to normalized ownership/timestamps. Two snapshot packaging
runs with checkout umasks `0022` and `0002` produced identical four-archive sets.
Those packaging checks shared a compiler cache; the historical rebuild above
used a fresh one. These fixes do not retroactively change the published release.

The historical authenticated provenance names request commit
`f380912a6adc2b3506440136c343b48d5831b77b`, while the authenticated binary's
VCS metadata and the matching rebuild identify final commit `5f5bb1e…`.
The current binary workflow now passes the final tag and checked-out HEAD through
`--ref-name` and `--source-sha` when generating provenance. Its signing identity
still names the release-request workflow ref; source identity and builder identity
are distinct. A future authorized release is needed to validate this hosted fix.

### Per-ecosystem status

| Ecosystem | Artifact | Knob | Wired by forge-ci? |
|---|---|---|---|
| Go (artifact-first) | binary | `-trimpath -buildvcs=false` + `SOURCE_DATE_EPOCH` ldflag | Yes, automatic in `build-go.yml` |
| Go (container-first) | image-embedded binary | Caller-selected `go build` flags inside the Containerfile | Caller-owned; forge-ci timestamps the image, not the compile sandbox |
| Cargo (artifact-first) | release binary | `cargo build --release --locked --target <triple>` + pinned toolchain/lockfile | Build command and prerequisite checks are wired; build-script and generated-content determinism remain caller-owned |
| Cargo (container-first) | image-embedded binary | Caller-selected Cargo flags, toolchain and lockfile inside the Containerfile | `validate cargo` checks the committed lockfile/toolchain pin; it does not establish binary reproducibility |
| Maven | main jar, sources jar | `<project.build.outputTimestamp>` in `pom.xml` | Caller-owned; checked by `validate jvm-reproducibility` (missing settings report by default, block with `enforce-reproducible-builds: true`) |
| Gradle (JVM + Android) | jar, war, distZip, distTar, APK | `preserveFileTimestamps = false` + `reproducibleFileOrder = true` on `AbstractArchiveTask` | Caller-owned; its text is checked by `validate jvm-reproducibility` (missing settings report by default, block with `enforce-reproducible-builds: true`) |
| NPM | `.tgz` | npm ≥ 10 (fixed in npm/cli#3536) | Runtime image pins node 24 LTS (npm 10+) |
| Container image (both flows) | OCI image-config + layer blobs | `SOURCE_DATE_EPOCH` env on the build step (buildah `--timestamp`) | Yes, automatic (computed once in `prep` from `git log -1 --format=%ct HEAD`) |

Black-box reproducibility coverage lives in the external
`forge-ci-blackbox-tests` repository. Its
`tests/blackbox/build_go_test.go` compares Go binary and multi-platform rebuilds;
`tests/blackbox/container_build_reproducibility_test.go` checks a generic
Buildah OCI manifest digest, including a changed-epoch control.
`tests/blackbox/validate_jvm_reproducibility_test.go` checks admission of Maven
and Gradle reproducibility settings, not equality of rebuilt artifacts.
The former `tests/blackbox/reproducibility_test.go` is no longer present.
Do not infer Maven, Gradle, Cargo, npm or Android artifact rebuild coverage
from the implementation table or from the suite's installed toolchains.

The external suite has two explicit modes. Its default local mode keeps
`requireTool` skips so a developer can run the available subset without first
installing every ecosystem toolchain. Authoritative suite CI and the engine
PR/release gates set `FORGE_CI_BLACKBOX_PROFILE=strict`: required tools are
preflighted, post-preflight Buildah failures are fatal, and a minimum scenario
floor rejects partial runs. Go test-selection flags such as `-run` and `-skip`
are rejected before execution rather than left for the floor to infer. A green
strict run therefore cannot
silently mean that Maven, Gradle, Cargo, npm, Buildah, or signing coverage was
omitted.

The GitHub compatibility gates pin the reviewed suite commit in
`.github/workflows/self-pullrequest.yml` and `.github/workflows/self-release.yml`.
Both validate the checked-out source contract before tool setup and run the
suite with the strict profile enabled. Updates must deliberately bump both
gates to one reviewed immutable commit SHA; a mutable branch or tag is not an
acceptable fallback. The Forgejo gate in
`.forgejo/workflows/self-pullrequest.yml` runs only where an administrator
names the same-forge suite: `FORGE_CI_TESTSUITE_REPOSITORY`, its reviewed full
commit SHA `FORGE_CI_TESTSUITE_SHA` and the digest-pinned job image
`FORGE_CI_TESTSUITE_IMAGE`. Without the repository or the image the job is
skipped; with them it validates the contract and runs strict mode.

### What `validate jvm-reproducibility` does

The release-orchestrator runs `validate prerequisites` before every release, and `prerequisites` now includes a `jvm-reproducibility` check when the plan contains a Maven, Gradle, or Gradle-Android artifact.

For each artifact it:

- Reads `pom.xml` (Maven) or `build.gradle{,.kts}` (Gradle) under the artifact's `working-directory`.
- For Maven: real XML parse looking for `<project.build.outputTimestamp>` under `<properties>`.
- For Gradle: line-by-line substring check for `preserveFileTimestamps = false` AND `reproducibleFileOrder = true`. Tolerates Kotlin and Groovy DSL forms, with or without whitespace around `=`.
- Annotates missing settings and prints an actionable fix snippet: the exact `<project.build.outputTimestamp>` or `tasks.withType(AbstractArchiveTask)` block to paste. It then prints the `reproducible-builds` admin-policy decision.
  Under the default `false`, missing settings are warnings and the release continues. With explicit `enforce-reproducible-builds: true`, they are errors and the release stops at `validate prerequisites`. Unreadable or malformed build files always stop it.

The check always reads the committed build files without running Maven or Gradle.
With enforcement enabled, a release cannot reach
publish with the settings missing, but a pass is not proof that the archive is
byte-identical. The Gradle check reads line text and skips `//` line comments,
with no block-comment, string or evaluation-order awareness, so a setting that
appears only in a block comment, or is assigned the opposite value later in the
script, still passes; the Maven check reads the POM's own `<properties>` and not
the effective POM. Byte-identical output is shown only by rebuilding, as the
black-box reproducibility tests above do. To run standalone (e.g. from the CLI):

```bash
export CONFIG_PLAN_JSON="$(forge-ci config parse-artifacts ...)"
forge-ci validate jvm-reproducibility
```

#### Scope: each registered artifact's manifest is checked standalone

This remains an **explicit-declaration policy**, including its existing failure
exit code. Gradle 9+ standard archives and Maven 3.10+/4.0.0-beta-5+ can use
reproducible defaults without these declarations; parent POMs and convention
plugins can supply them too. The validator deliberately does not evaluate those
sources. A policy failure therefore does not mean the resulting bytes must
differ, and a text match does not prove that bytes will match. APK/AAB outputs
need their own unsigned-payload comparisons beyond ordinary archive settings.

The validator iterates `artifacts.all[]` from the config plan and reads
`pom.xml` (or `build.gradle{,.kts}`) under each artifact's
`working-directory`. It does not compute Maven's *effective POM*, which means it
does not resolve `<parent>` chains across the workspace.

Practical implications:

- **Single-project Maven (typical case)**: one artifact entry, one pom.xml,
  one check. The validator's reading matches Maven's.
- **Multi-module Maven registered as one artifact** (pointing at the parent
  POM): the parent POM is the only one inspected, which is correct, because the
  build is invoked at the parent and inheritance handles children.
- **Multi-module Maven where each child is registered as a separate
  artifact**: each child's pom.xml must declare a nonempty
  `<project.build.outputTimestamp>` to pass, even if Maven would inherit it.
  This is a hard failure regardless of whether the parent is also registered.
  Either declare the property in each registered child or model the reactor as
  one Maven artifact at the root. Registering the parent as `meta` does not help:
  meta artifacts are not checked for JVM settings.

This is a deliberate trade-off: computing the effective POM would require
shelling out to `mvn help:effective-pom`, adding a JVM dependency to the
validator path. The current standalone check covers the typical case
without that cost.

Gradle has the analogous gap: the validator inspects each artifact's
`build.gradle{,.kts}` standalone. Settings supplied only by a parent script,
an applied script or a convention plugin are not read. Applying that plugin
in each subproject does not satisfy the static check. Keep the required
settings in each registered artifact's inspected script, or register the root
build as one Gradle artifact when that script contains the settings and owns
the build.

### Container reproducibility: what's stable, what isn't

The shared native build derives its timestamp from the exact source commit and
checks an explicitly supplied `source-date-epoch` against that value. Binary
extraction reads the retained image without rebuilding. Buildah uses the commit
timestamp via `--timestamp` and:

- Writes the value into the OCI image-config `created` field.
- Pins layer entry timestamps to that value.

This normalizes timestamps, not every input to the image-config or layer
digests. Matching rebuilds also require the same base-image digests, platform,
toolchain, build arguments, target, labels and generated file content. In
particular, replaying a published build requires its exact resolved inputs and
labels.

Two things are NOT byte-stable, by design, so verifiers must compare contents rather than the wrapping bytes:

- **SLSA provenance attestation** (`enable-slsa: true`, signed via `forge-ci container attest`) embeds the run-id, invocation, and build timestamps. The attestation differs every run, which is correct: it identifies a specific build event, not the artifact.
- **Analyzed-container SBOM attestation** (`enable-analyzed-container-sbom: true`) uses syft, which generates fresh UUIDs and embeds scan time per run. The SBOM content (components, versions) is stable, but the document bytes are not.

### Cache and transport considerations

- **Registry layer cache** (the dedicated `buildcache` package, tag-scoped per `(image, arch)`) keeps matrix legs from evicting each other. Timestamp normalization does not guarantee identical results on cache hits and misses: a cached layer can preserve output from a nondeterministic build step. Compare controlled rebuilds rather than treating a cache hit as reproducibility evidence.
- **`actions/upload-artifact`** wraps uploaded files in a zip whose internal timestamps can differ across runs even when the uploaded files match. Compare the unpacked file bytes, not the transport wrapper; the upload does not make independently built content reproducible.

### Verifying reproducibility yourself

Use a fresh disposable clone for this rebuild. Check out the reviewed tag as
HEAD, then use only the build and comparison commands for your ecosystem. These
commands illustrate local rebuilds; they are not a replay of every production
build configuration. Before comparing with a release, match its resolved inputs
and build options. For containers this includes the platform, target, base-image
digests, build arguments and original OCI labels described above.

```bash
set -euo pipefail

# 1. Select the reviewed release commit in the disposable clone.
git checkout --detach refs/tags/v1.2.3
SOURCE_DATE_EPOCH="$(git log -1 --format=%ct HEAD)"
export SOURCE_DATE_EPOCH

# 2. Rebuild your artifact with the ecosystem's repro knobs honoured
#    (see the per-ecosystem table above).
mvn -B -ntp clean package           # Maven
./gradlew clean jar                 # Gradle
# Container timestamp smoke check; production inputs must also be replayed.
buildah bud --timestamp "$SOURCE_DATE_EPOCH" --layers -t test .

# 3. Compare SHAs.
sha256sum target/*.jar              # Maven JAR
sha256sum build/libs/*.jar          # Gradle JAR
buildah images --noheading --format '{{.ID}}' test  # container image ID
```

If hashes differ, first check for differing inputs and nondeterministic build
steps. Once input equivalence is established, report a reproducibility regression
with the resolved build inputs and artifact differences so it can be reproduced.

## Application Configuration vs Environment Configuration

forge-ci follows the [12-Factor App config split](https://12factor.net/config): application configuration ships with the immutable artifact, and environment configuration is supplied at deploy time and never bakes into the build. The split is enforced structurally:

| | Application configuration | Environment configuration |
|---|---|---|
| **What** | What to build, how to test, what to sign | Where to publish, who to push as, what credentials |
| **Where it lives** | `artifacts.yml`, workflow YAML defaults, runtime-image versions | Org secrets, workflow inputs, GitHub OIDC token |
| **Varies by env?** | Never (same value across staging and production) | Per deployment target |
| **Travels in the artifact?** | Yes, baked into the binary's `main.version`/`main.commit`/`main.date` ldflags, the OCI image layers, the SBOM | No, passed through `secrets:` blocks at publish time and dropped after the step |
| **How forge-ci enforces it** | `artifacts.yml` is parsed literally (no env-var expansion); `validateWorkingDirectory` rejects absolute paths / `${…}` refs / `..` escapes; the typed `PlannedArtifact` plan is pure-data with no secret material | every internal `workflow_call` site names the secrets it forwards (no `secrets: inherit` between reusable workflows); no secret ever passes through `with:` (would log to the run UI); `release sign` reads keys from env not argv |

**Concrete violations the validator now catches at parse-time** (in `validateWorkingDirectory`):

- `working-directory: /srv/build/svc`: absolute path, couples the build to a runner layout
- `working-directory: ${WORKSPACE}/svc`: shell-style ref that artifacts.yml does not expand
- `working-directory: ../outside-the-repo`: escapes the workspace, no longer reproducible from a fresh checkout

**Things that look like env config but aren't:**

- `version` / `commit` / `build-date` baked into binaries via ldflags: these *identify* the artifact, derived from the git tag + SHA + `SOURCE_DATE_EPOCH`. Same bytes on rebuild = same fingerprint, which is the whole point.
- Runtime-image selection: orchestrators resolve empty binary/image overrides to one concrete stable release tag. Explicit overrides remain caller configuration; standalone container-only leaf workflows retain their documented version pins.
- `github.run_id` in cross-job artifact-upload names: workflow-internal scoping, never reaches the released artifact.

**Preserving artifact identity through deployment:**

- [Image promotion](flows.md#stage-ladder-and-registry-routing) moves a recorded
  image without rebuilding it. The deployment system must select and verify
  that immutable digest for production. Reproducibility controls and SBOM
  attestations do not select what the deployment runs.
- Roll back by redeploying the previous verified artifact, identified by image
  digest or release-asset checksum; bundled application configuration travels
  with it.
- Supply environment-specific values, such as DB URLs and feature flags, at the
  consumer's deploy step so the same artifact can serve each environment.

## SBOM Verification

[SBOM generation](sbom.md) is the canonical reference for layers, defaults,
naming, formats, delivery, analysis, and failure semantics. The verification
recipes below retain only the trust-order steps for release assets and signed
container attestations.

## Full Verification Guide

### 1. Container Image Verification

Verify attestations for the pinned image digest against the expected signing
workflow and ref. For each attestation in these GitHub-keyless examples, set
`EXPECTED_SIGNER_IDENTITY` from your trusted release policy to the full workflow
identity URL, such as
`https://github.com/OWNER/REPO/.github/workflows/WORKFLOW.yml@REF`.
The signing workflow's repository can differ from the image repository when
reusable workflows are involved, and such a workflow signs under the same
identity for every repository that calls it. So also set
`EXPECTED_SIGNER_REPOSITORY` to the `owner/repo` whose run must have signed,
the repository that released the image.

#### Verify SLSA Provenance

SLSA v1.0 build provenance is attached to the OCI image as a **signed cosign
attestation** by `forge-ci container attest` (the predicate is generated from
the CI environment). It is registry-attached and verifiable on **any** registry
or forge, which is the primary, portable path:

```bash
cosign verify-attestation \
  --type slsaprovenance1 \
  --certificate-identity "${EXPECTED_SIGNER_IDENTITY:?set the trusted signing workflow/ref}" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository "${EXPECTED_SIGNER_REPOSITORY:?set the owner/repo whose run signed}" \
  ghcr.io/examplescope/myapp@sha256:PLATFORM_DIGEST
```

Manifest-list SLSA provenance is generated for tag builds with
`enable-slsa: true`, on any OCI registry the publish stage targets. `--recursive`
(default) attests each per-arch child too, so a per-platform digest verifies as
well.

Because this provenance is signed, production planning requires release artifact
signing plus a cosign-capable `sign.method` (`sigstore` or `kms`) whenever a
pushed container has `enable-slsa: true`. Disabled or GPG-only signing is
rejected before build or registry work.

This is the single, portable provenance path. forge-ci deliberately does not
also push to GitHub's attestation store (`actions/attest-build-provenance`),
which is GitHub-only and would be a redundant second copy. GitHub consumers run
the same `cosign verify-attestation` as everyone else.

#### Verify / inspect the SBOM

The analyzed-container SBOM (CycloneDX, syft) is a **signed cosign attestation**
bound to each per-arch image digest. Verify and pull it from the registry on any
forge (no GitHub attestation API needed):

```bash
# Verify and retain the authenticated attestation envelopes.
cosign verify-attestation --type cyclonedx \
  --certificate-identity "${EXPECTED_SIGNER_IDENTITY:?set the trusted signing workflow/ref}" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository "${EXPECTED_SIGNER_REPOSITORY:?set the owner/repo whose run signed}" \
  "ghcr.io/OWNER/${PROJECT}@sha256:PLATFORM_DIGEST" > verified-attestations.json &&
  jq -r '.payload | @base64d | fromjson | .predicate' verified-attestations.json
```

Extraction runs only after verification succeeds and uses that verified output.
Do not consume the output file after a failed verification.

The Syft SBOMs (SPDX and CycloneDX) are also in the release's SBOM bundle,
not release assets of their own. Verify the bundle using the
[release-asset verification steps](#4-release-artifact-verification), then
unpack it:

```bash
gh release download "$TAG" --pattern '*-sboms.tar.gz*'
tar -tzf PROJECT-1.0.0-sboms.tar.gz | grep -- '-analyzed-container-.*-sbom\.'
```

### 2. Maven Artifact Verification

Verifies release signature and artifact integrity.

#### Verify GPG Signature

```bash
# Import the publisher's key
curl -sSfL https://forge.example/OWNER/.github/raw/main/pubkey/publisher.pub.asc -o publisher.pub.asc

# Verify fingerprint before importing
gpg --show-keys publisher.pub.asc
# Expected: the fingerprint the publisher announced out of band

gpg --import publisher.pub.asc

# Download artifact and signature from GitHub Packages
curl -H "Authorization: token GITHUB_TOKEN" \
  -L https://maven.pkg.github.com/OWNER/${PROJECT}/${ARTIFACT}/${VERSION}/${ARTIFACT}-${VERSION}.jar \
  -o ${ARTIFACT}.jar

curl -H "Authorization: token GITHUB_TOKEN" \
  -L https://maven.pkg.github.com/OWNER/${PROJECT}/${ARTIFACT}/${VERSION}/${ARTIFACT}-${VERSION}.jar.asc \
  -o ${ARTIFACT}.jar.asc

# Verify signature
gpg --verify ${ARTIFACT}.jar.asc ${ARTIFACT}.jar
```

Fetch the publisher's public key from a source they control, such as their
organisation's published key, and check its fingerprint before trusting it.

### 3. NPM Package Verification

Verifies that the expected package/version exists in the intended registry and
that npm reports registry integrity metadata. Current workflows do not publish
npm provenance or package attestations.

```bash
# Inspect registry metadata and integrity hash
npm view @${GITHUB_REPOSITORY_OWNER}/${PACKAGE}@${VERSION} \
  version dist.integrity dist.tarball \
  --registry=https://npm.pkg.github.com

# Dry-run package resolution without installing
npm pack @${GITHUB_REPOSITORY_OWNER}/${PACKAGE}@${VERSION} \
  --registry=https://npm.pkg.github.com \
  --dry-run
```

### 4. Release Artifact Verification

Verifies release artifact authenticity and signatures.

#### Download and Verify Release Assets

```bash
# Set version
VERSION="v1.0.0"

# Download release asset and checksums
gh release download ${VERSION} -p "*.tar.gz"
gh release download ${VERSION} -p "checksums.sha256"
gh release download ${VERSION} -p "checksums.sha256.asc"

# Verify GPG signature on checksums
gpg --verify checksums.sha256.asc checksums.sha256

# Verify file integrity
sha256sum -c checksums.sha256 --ignore-missing
```

#### Verify the binary SLSA provenance (portable, cosign)

Binary releases carry a **signed SLSA v1.0 provenance**, generated by
`forge-ci release provenance` and signed keyless with `cosign sign-blob`
(the portable, forge-neutral replacement for `actions/attest-build-provenance`;
no GitHub attestation API). It ships as two release assets: the in-toto
statement (`*.intoto.json`) and its Sigstore bundle (`*.intoto.jsonl`).

```bash
gh release download ${VERSION} -p "*.intoto.json" -p "*.intoto.jsonl"

cosign verify-blob \
  --bundle forge-ci.intoto.jsonl \
  --certificate-identity-regexp "^https://github.com/diggsweden/forge-ci/\.github/workflows/release-binary\.yml@refs/tags/release-request/${VERSION//./\\.}\$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository diggsweden/forge-ci \
  forge-ci.intoto.json
```

The statement's `subject` digests come from `checksums.sha256`, so a verified
statement transitively vouches for every tarball + SBOM listed there. The same
cosign bundle on `checksums.sha256` answers "is this the authentic release"; the
provenance answers "which workflow + commit produced it".

### 5. Git Tag Verification

Verifies tag signatures and authenticity.

```bash
git fetch --tags
git verify-tag v1.0.0
git verify-tag v1.0.0 --raw
```

### 6. Git Commit Verification

Verifies developer identity via GPG or SSH signatures.

```bash
git verify-commit <commit-hash>
git show --show-signature <commit-hash>
git log --pretty='format:%h %G? %aN %s' --abbrev-commit
```

`%G?` reports the signature state (`G` good, `B` bad, `U` untrusted, `X`/`Y`
expired, `R` revoked, `E` missing key, `N` unsigned). Repository policy should
decide which states fail rather than relying on formatted output alone.

### 7. OCI Inspection

Verify the signature and attestations first, then inspect or pull the exact
digest you authenticated:

```bash
skopeo inspect --raw docker://ghcr.io/OWNER/${PROJECT}@sha256:DIGEST
podman pull ghcr.io/OWNER/${PROJECT}@sha256:DIGEST
```

## Local setup and references

Tool installation, public-key retrieval, and local Git SSH/GPG configuration are
developer-machine concerns and live in
[Development](DEVELOPMENT.md#local-verification-tools). Repository release
policy continues to use the reviewed allowlists under `.forge-ci/`.
