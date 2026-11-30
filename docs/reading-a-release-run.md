# Reading a release run

A release run lists many jobs. This page explains how they are named, the
order they run in, and where to look when one fails.

## Job names

Every release job is named `Stage: what (name, arch)`. The artifact or
image name and the architecture are added only to jobs that build or sign
one thing, for example **Images: build (my-service, arm64)**. The stage
says where the job sits in the release:

| Stage | What its jobs do |
| --- | --- |
| **Check** | Admit pinned inputs, plan the release, check the release request and its signature. Nothing is built or written. |
| **Prepare** | Write the changelog and version files, create the release commit and final tag, then check the tag. |
| **Build** | Build release files and SBOMs per artifact. |
| **Images** | Plan, build, scan and publish image candidates per image and architecture. |
| **Sign** | Verify the release checkpoint, then sign release files and images. |
| **Publish** | Publish packages, release files and the forge release. |
| **Promote** | Move signed image digests to the immutable release tags, then to `dev`, `staging` and `production`. |
| **Summary** | Report the result of the stage or of the whole release. |

The **Setup:** jobs (**Setup: check build images**, **Setup: build Forge
CI**, **Setup: verify Forge CI**) build and verify the Forge CI engine
the other jobs run. Pull request runs use the same names.

Each reusable workflow first checks the engine commit and runtime images it
was given. These jobs say which workflow they check, for example **Check:
Go build pins** or **Check: image promotion pins**, and sit in a
**Check** group of their own on GitHub. A failure there means a pin in your
calling workflow is wrong, not that the release failed.

A target that your `artifacts.yml` does not plan shows as skipped, under
its static name: a Go service skips **Build: Maven**, **Publish: Maven
Central** and the other targets it does not use. A skipped job is not a
failure. A job that runs once per image or architecture is a matrix: GitHub
shows it as one row that expands to **Images: build (my-service, amd64)**
and **Images: build (my-service, arm64)**, and Forgejo lists each row.

## A GitHub release, top to bottom

On GitHub the run page groups each reusable workflow call under the name of
the job that calls it. For a container-first Go service, the jobs read as
below, each as `calling job / called jobs`, in the order they run:

```text
Check / Check: release pins
Setup / Setup: check build images, Setup: build Forge CI, Setup: verify Forge CI
Check: plan
Check: release request / Check / Check: release request pins, Check: release request
Prepare / Check: prepare stage pins, Prepare: changelog, Prepare: version ..., Summary: prepare
Prepare: check the release tag
Build / Check: test selections, Build: Go (skipped), ..., Summary: build
Publish / Images: build and publish / Images: plan, Images: build (my-service, amd64), ...
Publish / Build: Go SBOM / Build: Go SBOM
Publish: release / Publish: release notes, Publish: release files, Sign: release files, Publish: release
Sign: images / Sign: verify release checkpoint, Sign: image (my-service)
Promote / Check: image promotion pins, Check: promotion event, Promote: release, Promote: dev, Promote: staging, Promote: production
Summary: release
```

**Prepare: changelog** writes both the changelog and the release commit
message in one job. The **Promote** call holds the whole ladder, and its
rungs run in order, each only after the one before succeeded. **Promote:
release**, the immutable release promotion, writes the final
version tag and its moving aliases in the build repository; `release` is the
reserved stage name for this step. The named stages `dev`, `staging` and
`production` then move `stage-<stage>` pointers to the same digest.
A pre-release stops there. Each rung is its own job with its own
environment, rollback and journal, kept as the
`release-image-promotion-<stage>-<run_id>-<run_attempt>-<checkpoint>` artifact.

On Forgejo, and on Arbinel, which runs the Forgejo workflows, the run page
is one list, so jobs with the same stage prefix sit together: **Prepare:
release**, **Build: release files**, **Images: build**, **Build: release
hand-off**, **Publish: signed release** and **Summary: release**, with the jobs of
each called workflow under them, such as **Images: plan**, **Images: build
(amd64, my-service)**, **Sign: files and images** and **Promote: images**.
On GitLab each stage is a column of the pipeline graph: `check`, `prepare`,
`build`, `images`, `sign`, `publish`, then **Summary: release**, or
**Summary: release failed** when a job failed. A job built once per
architecture names it, such as **Images: build (arm64)**, and the base image
jobs read **Images: base build (tools, arm64)**.

## When a job fails

1. Open the **Summary** job of the release, or of the stage that failed.
   It opens with the verdict: the result, the first job that failed, the
   next step and the recovery guide section for it. The planned jobs and
   their results are folded under it. On GitHub the failed job is also an
   annotation on the run page. On GitLab a failed release gets `Summary:
   release failed`, which points at the pipeline's first failed job, since
   a job there cannot read another job's result. The release request check
   writes one report: the checks that refused it and why, then the tag,
   commit, configuration and secrets.
2. Open the first failed job. Jobs after it are skipped or cancelled because
   of it, so their state says nothing new.
3. Read the `ERROR:` line. A check says what it expected, what it got and
   what to do next, for example:

   ```text
   ERROR: expected the runtime image pinned as image@sha256:<64 hex>, got ghcr.io/example/runtime:latest; pin it by digest in the calling workflow
   ```

4. Before you run anything again, read [Failed release
   recovery](failed-release-recovery.md). What may be re-run depends on the
   stage that failed and on what the run already wrote: a final tag, a
   forge release or moved image tags. A failure before any of those is
   fixed and re-run from the same release request.

Which key signs what, and who holds it, is in [Three kinds of
signing](verification.md#three-kinds-of-signing).
