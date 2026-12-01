# REST npm application operator case

Source: a consumer checkout (path not recorded).
Engine: this forge-ci checkout.

The source is admitted as a clean Git revision. The fixture reads regular tracked
`package.json` and `Containerfile` blobs through the existing exact-path/mode
reader and stages only CI policy in Consumer's private index. Original npm
scripts, engine bounds, application files, resources and Containerfile remain
source-owned. The shared `forge-ci build npm run` performs npm ci, tests, build,
SBOM and pack. No host npm or application execution is needed for preparation.

## Operator execution

Load the usual **Compose Forgejo** lab-contract environment and then source
`test/live/fixtures/services/npm-rest-service/operator.env`. From the engine
checkout:

```sh
bash scripts/ci/run-live-tests.sh focused "$LIVEFILTER"
```

This selects `TestForgejoLayer_ConsumerTrial/public`, public disposable
repositories, native amd64, Go 1.27.4 and stable release **2.1.1**. The normal
release preparer bumps manifests only in the scratch repository. Existing SDK contract acceptance and scratch
ownership checks apply. Existing `logJobs` retains bounded redacted traces for
successful and failed jobs before scratch cleanup.

The separate development case keeps the original Containerfile snapshot **first**.
Earlier attempts encountered Forgejo issue #12191. The shared snapshot workflow
now carries a no-op producer for empty matrices; this actual-source development
case still needs native acceptance against that fix. Do not change to
artifact-first to conceal a remaining failure. The later package check is not
evidence that an image service started; this case makes no service-readiness claim.

To select that development case explicitly (it is not part of stable files
acceptance):

```sh
export LIVEFILTER='^TestForgejoLayer_NPMApplicationDevelopment$'
bash scripts/ci/run-live-tests.sh focused "$LIVEFILTER"
```

The stable wrapper reuses `hello-npm-service` preparation, artifact handoff and
sign-and-publish recipes, with npm version bump to **2.1.1**, a pinned Node bump
image and container publication disabled for this package-only variation. The
retained `.tgz` is uploaded before the oracle. The oracle installs that tarball
into a fresh prefix/cache, runs `raplp --version`, `raplp --help` and a small
OpenAPI document, and requires a diagnostic report. Missing packed resources
are an **APP_FINDING**, never a reason to add application resources to the
overlay. Signing and file publication complete before the separate oracle and
registry jobs start; either later finding leaves signed files available while
the overall trial correctly reports failure.

The publisher has no project checkout. It downloads the retained producer
tarball, checks SHA-256 and exact name/version against producer metadata, and
uses the existing safe `publish npm validate-tarball` command in a disposable
verification directory. It never repacks or executes lifecycle scripts. The
existing typed npm deploy command uses `--ignore-scripts`, temporary credential
configuration, tag binding and packed metadata checks. Registry configuration
and existence checks use `publish npm write-npmrc` and `validate-version`.
The Forgejo tag policy is `release.{version}` (for example `release.2.1.1`),
using the product's existing immutable version-bound alias. Other forge/signing credential
environment variables are stripped before registry commands.

The SDK trial binds `NPM_APPLICATION_REGISTRY` to its accepted Forgejo target's
`/api/packages/<owner>/npm/` endpoint. This supports scoped and unscoped source
package names without renaming manifests. The registry token is scoped to the
publisher step. A conflicting packed publishConfig is rejected by the product.

## Verification and limits

Preparation checks passed with explicit Go 1.27.3 PATH/GOROOT:

- `TestNPMApplicationFixtureSource_Boundary`: SHA-1/SHA-256 object and executable
  mode preservation, clean original checkout, rejected package metadata symlink.
- `TestLiveTest_NPMApplicationActualSourceRenderer`: actual source revision
  `1011280d6b50f29ddd3dda936bc9c769d58b460f`; stable and development diffs
  restricted to `.forgejo/`, `.forge-ci/` and stable changelog policy files.
- Live conformance package compilation (`go test -tags live ... -run '^$'`).
- Publisher YAML/command shape, absence of checkout/lifecycle/signing credentials,
  explicit child-credential stripping, and existing typed npm publication,
  temporary credential cleanup, safe tarball and version-check unit tests.
- `bash -n` for the oracle/environment and `git diff --check`.

Read-only `skopeo inspect` on 2026-10-29 resolved
`docker.io/library/node:24.17.0-trixie` to
`sha256:61db8992b5c481488fe236ea69fe94035ba73df76a474051ed2e9713f3a15e5a`;
image configuration reported linux/amd64 and `NODE_VERSION=24.17.0`, satisfying
the source's `<=24.17.0` bound. Runtime execution remains an operator CI check.

`5c48…` identifies the operator's binary SHA-256/SRI, not a Git revision.
The current engine's Maven-only `publish forge-packages --from-build` is
expected and is not used for npm. The separate native `publish npm` API handles
the retained package. The existing SDK layer mechanism supplies/verifies the
binary; no guessed binary digest or alternate CLI revision is introduced.

### Run 278: owning failure and correction

Run 278's producer passed 22 suites / 312 tests. Signing and file publication
jobs succeeded, but registry publication failed HTTP 400 and the installed
oracle was cancelled. These statuses are not complete stable acceptance or an
independent host verification of signed files.

The fixture selected `release-{version}`, which the product correctly resolved
from packed metadata to `release-2.1.1`. The owning integration error was that
selection for Forgejo. Forgejo 16.0.6's `setPackageTag` rejects any tag accepted
by `version.NewVersion`. Its `go.mod` replaces `github.com/hashicorp/go-version`
with `github.com/6543/go-version v1.3.1`; that parser permits optional word/hyphen
prefixes (`(?:\w+\-)*`), so `release-2.1.1` is recognized as a version. A dotted
`release.2.1.1` does not match that prefix grammar. The fixture now selects the
already-supported dotted alias for both preflight and deploy via one NPM_TAG.
No channel-tag relaxation or implicit tag rewriting is introduced.

Upstream sources inspected read-only:

- https://code.forgejo.org/forgejo/forgejo/src/tag/v16.0.6/routers/api/packages/npm/npm.go
- https://code.forgejo.org/forgejo/forgejo/src/tag/v16.0.6/go.mod
- https://github.com/6543/go-version/blob/v1.3.1/version.go

`UploadPackage` calls `CreatePackageAndAddFile` before looping over DistTags
with `setPackageTag`. The latter's transaction covers tag updates, not the
already-created package version/file. Therefore its HTTP 400 is compatible
with an existing untagged version, as observed for package 1230. A retry must
not interpret absence of a tag as absence of a version. The operator already
removed the exact partial version and verified absence.

The fixture's local preflight now resolves the compatible dotted alias before
the publish mutation. Existing product preflight checks policy, packed version,
publishConfig, and existing tag bindings, but does not ask an arbitrary server
to dry-run its tag grammar; `validate-version` checks version existence only.
Thus local validation cannot promise server-wide atomicity or prevent unrelated
post-mutation failures. The focused regression preserves canonical version
binding (including prerelease/build metadata behavior), shared preflight/deploy
selection, and refusal of movable channels. No live retry was launched.

`hello-npm-service` includes native Forgejo and GitLab wrappers;
`hello-npm-package` supplies GitHub packed-install coverage. This new adapter
is wired to Forgejo only. GitLab and GitHub actual-source acceptance remain
unimplemented/unrun; GitHub personal-versus-organization acknowledgement stays
operator policy. No live SDK acceptance, registry package publication or service
container execution has been performed during fixture preparation.

### Public native acceptance — 2026-10-30

Forgejo run **313** passed the original-source stable case at `v2.1.1`, using
the dotted immutable npm tag policy. The `installed-oracle` and `publish-package`
jobs both succeeded after signed-file publication. The controller independently
verified seven release files and three Cosign bundles with the trial key.
The staged consumer was `9727f0133deb17c72c2d6675baac7dbd9ea4ef05`, the served
engine layer `9a76a8fe7fb61f67a3383230ccbc001bd678ab4b`, and the engine binary
SHA-256 `78e432387815db26d4417c68d38a5a0f7f2391783bb003a3263e01b38688a742`.
Full redacted job logs were retained before scratch cleanup. Application source,
package scope and packed resources were not repaired or renamed by this trial.
This closes the named public Forgejo stable case; it is not GitLab/GitHub or
independent development/container-readiness acceptance.
