# Checked multi-architecture images

Each selected architecture builds on a native runner. The shared planner binds
the source, image destinations, selected architectures, binary extraction and
evidence policy before execution. Publication consumes retained layouts after
all builds succeed; it never rebuilds consumer code.

## Plan, build and publish

Declare containers in `.forge-ci/artifacts.yml`, including `platforms`, runtime
target, scan severity and any `extract.binary.paths`. Plan a semantic release:

```bash
forge-ci container release-images plan \
  --image-repository registry.example/example-org/widget \
  --registry-username example-org --release-tag v1.2.3 --output plan.json
```

Pass the calling workflow's `--runner-input` values to admit its native runners.
`RELEASE_PLATFORMS` narrows the declared architectures. Each native job uses the
same plan and independently supplied source and destination expectations:

```bash
forge-ci container release-images build \
  --plan plan.json --arch amd64 --release-sha "$SOURCE_SHA" \
  --release-tag v1.2.3 --image-repository registry.example/example-org/widget \
  --server-url https://forge.example --repository example-org/widget \
  --created "$SOURCE_CREATED" --metadata-dir layouts-amd64 --binaries-dir binaries
```

Transfer every native job's layout root separately. Executables are extracted
from the retained runtime image, suffixed by native platform and checked for
collisions. Layouts are not release-file signing inputs.

```bash
forge-ci container release-images publish \
  --plan plan.json --release-sha "$SOURCE_SHA" --release-tag v1.2.3 \
  --image-repository registry.example/example-org/widget \
  --server-url https://forge.example --repository example-org/widget \
  --layout-source amd64=layouts-amd64 --layout-source arm64=layouts-arm64 \
  --auth-file registry-auth.json --prepublication-sboms --output-dir image-evidence
```

Every planned image is admitted and scanned before the first upload. Symlinked,
incomplete, foreign-source or substituted layouts are refused. Content pins are
checked again after callbacks and immediately before publication. The served
index digest must equal the constructed index digest. The output contains the
ledger, exact `index-<name>.json` bytes, scan reports and retained inventories.
The signer consumes this evidence under its independent policy.

`--digest-only` supports unsigned development producers with one native
architecture per image. It uses the same whole-set admission and scan barrier,
publishes only digest references, and writes `<name>-image.json` records instead
of tags, an index or a release ledger.

## Builder identity and cache inputs

`forge-ci container builder-identity` prints an opaque SHA-256 material ID for the
selected builder bytes. `--format=json` includes backend details. No builder or
registry operation runs. This identity is not signature verification; trusted
job-image digests and engine pins remain independent inputs.

`release-images build --cache-repo` imports an explicitly selected,
anonymously readable cache without exporting layers. Missing, inaccessible and
private repositories fail admission. An omitted cache needs no remote package.
Private authenticated materialization is not supported by this interface.

## Index inventories

`--prepublication-sboms` records canonical native CycloneDX files and an index
inventory binding their names, SHA-256 values and exact child digests. Native
package graphs are retained unchanged. Signing checks the producer's pinned
bytes and does not regenerate them.

For independently produced evidence, `forge-ci sbom index` composes an index
inventory offline from `--index-file` and a version-2 `--platform-sboms` manifest
under `--root`. The manifest records each platform, digest-pinned `image_ref`,
inventory `file` and producer `sha256`. The exact index must hash to
`--image-ref`; its child descriptors must match the complete platform set.
Unknown fields, trailing JSON, traversal, symlinks, checksum changes and output
collisions are refused. The command checks byte bindings and CycloneDX headers;
publication admission establishes actual child platform and source identity.
