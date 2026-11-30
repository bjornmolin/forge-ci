// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/enforcement"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

// The consumer that is released: one command, and a changelog with an entry
// to release.
const (
	releaseCanaryMain = `package main

import "fmt"

var version = "development"

func main() {
	fmt.Printf("layer-release-canary %s\n", version)
}
`

	releaseCanaryChangelog = `# Changelog

All notable changes to this acceptance fixture will be documented in this file.

## [Unreleased]

### Added

- Add the minimal signed binary release canary.
`

	releaseRequestTag = "release-request/v0.0.1"
	releaseFinalTag   = "v0.0.1"
	releaseBotEmail   = "layer-acceptance@invalid.example"

	releaseArchive = "layer-release-canary_0.0.1_linux_amd64.tar.gz"
	// releaseSBOMDocument is the SBOM the build declares. It travels in the
	// hand-off and is published inside releaseSBOMBundle, not beside it.
	releaseSBOMDocument = releaseArchive + ".sbom.json"
	releaseSBOMBundle   = "layer-release-canary-0.0.1-sboms.tar.gz"
	releaseChecksums    = domainrelease.ChecksumsFile
	releaseProvenance   = "slsa-provenance.intoto.json"
	releaseManifest     = "release-files.json"
	releaseNotes        = "release-notes.md"
	bundleSuffix        = ".bundle"

	// releaseCanaryTest is where an adverse case puts the pull-request
	// owner's test source: beside the command, in the package the build tests.
	releaseCanaryTest = "cmd/layer-release-canary/main_test.go"

	maxReleaseFile = 64 << 20
)

// releaseAssets are the files a reader of the release can download, as on
// every forge: the checksums, the archive, the SBOM bundle and the provenance
// statement, each with its own signature bundle.
func releaseAssets() []string {
	return []string{
		releaseChecksums, releaseChecksums + bundleSuffix,
		releaseArchive, releaseArchive + bundleSuffix,
		releaseSBOMBundle, releaseSBOMBundle + bundleSuffix,
		releaseProvenance, releaseProvenance + bundleSuffix,
	}
}

// LAYER-4: a release request becomes a signed, published release.
//
// The whole promise of the layer in its smallest form: a consumer pushes a
// request tag; prepare-release.yml writes the changelog, signs the release
// commit and the final tag with the bot's SSH key and pushes both; the
// consumer's own job builds with the layer's Go build and hands dist/ over
// by digest; sign-and-publish-release.yml signs in the signer image, with
// keys the build job never saw, and publishes the release.
//
// The host then checks what a user of that release would rely on, with no
// product in the path: main advanced by exactly one commit, a child of the
// request, signed by the bot key, and the final tag is signed and points at
// it; the signed hand-off is the build's files byte for byte plus signatures
// and provenance; the release is published under the final tag with exactly
// the seven public files, each identical to the signed hand-off; the
// checksums and the provenance subjects name the archive and the SBOM by
// their real digests; cosign verifies all three bundles against the public
// key, with the transparency log waived as the layer's default requires; the
// archive holds the binary; no job log holds a key or a passphrase; and the
// owner's packages are as they were.
//
// The two adverse cases add only a Go test beside the command, the sources the
// pull-request owner uses. The fixture's build is the layer's build-go, which
// runs the tests and takes enforce-application-tests from Layer.Render. A real
// assertion failure under report-only policy must leave the whole release as
// the clean case has it. Under enforcing policy, and for a compiler error
// under either, the build fails and no signer or publisher job runs: the
// repository gains no release, the run no dist hand-off, and the account no
// package. prepare-release.yml has ended by then, so the release commit and
// the signed final tag exist in every case; what a blocked build withholds is
// everything a reader of the release could download.
//
// The meta case is the clean one with a declaration of one meta project,
// .forge-ci/artifacts.yml: a release the engine builds, bumps and scans
// nothing for. The release is the clean case's in every file and job, which
// shows the engine added none of its own; the release commit changes the
// changelog alone; and the release commit job's log shows the bump read the
// meta project, so the declaration was planned from and not passed over.
func TestForgejoLayer_MinimalBinaryRelease(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	for _, visibility := range livetest.ConsumerVisibilities(t) {
		t.Run(visibility.Name, func(t *testing.T) {
			format := pairedObjectFormat(visibility)
			t.Run(format, func(t *testing.T) {
				t.Run("clean", func(t *testing.T) { runLayerMinimalRelease(t, visibility.Private, format, "", "") })
				t.Run("meta", func(t *testing.T) { runLayerMinimalRelease(t, visibility.Private, format, "", layerMetaDeclaration) })

				for _, adverse := range consumerPRAdverseTests {
					t.Run(adverse.name, func(t *testing.T) { runLayerMinimalRelease(t, visibility.Private, format, adverse.source, "") })
				}
			})
		})
	}
}

func runLayerMinimalRelease(t *testing.T, private bool, objectFormat, adverseTest, declaration string) {
	t.Helper()

	var shape func(files map[string]string)
	if declaration != "" {
		shape = func(files map[string]string) { files[layerDeclarationFile] = declaration }
	}

	runLayerRelease(t, "layer-minimal-release", private, objectFormat, adverseTest, shape)
}

// runLayerRelease is the minimal release in the scratch repository name
// names. shape, when set, changes the canary's files before they are
// committed, for an owner that releases the same canary in another form; the
// release is held to the same assertions either way. It returns the release
// commit, which the signed final tag points at.
func runLayerRelease(t *testing.T, name string, private bool, objectFormat, adverseTest string, shape func(files map[string]string)) string {
	t.Helper()

	const workflow = "layer-minimal-release"

	signer, ok := livetest.SignerImage(t)
	if !ok {
		t.Skip("no signer image, so the signer jobs cannot run")
	}

	gitURL, fingerprint, ok := livetest.SSHRoute(t, livetest.Accept(t, provider.ForgeForgejo), livetest.ScratchRepo(name))
	if !ok {
		t.Skip("no SSH route, so the release commit cannot be pushed")
	}

	scenario := newLayerScenario(t, name, private, objectFormat)
	target, repo := scenario.target, scenario.repo
	enforced := livetest.AdminEnforces(t, enforcement.ApplicationTests)
	blocked := adverseTest != "" && (enforced || adverseTest == consumerPRCompileError)

	keys := newReleaseKeys(t, target)
	livetest.AddDeployKey(t, target, repo, "livetest release bot", keys.sshPublic)

	secrets := map[string]string{
		"RELEASE_SSH_SIGNING_KEY":    keys.sshPrivate,
		"RELEASE_COSIGN_PRIVATE_KEY": keys.cosignPrivate,
		"RELEASE_COSIGN_PASSPHRASE":  keys.passphrase,
		"RELEASE_TOKEN":              target.Token,
	}
	for secret, value := range secrets {
		livetest.SetRepoSecret(t, target, repo, secret, value)
	}

	rendered := scenario.render(t, layerMinimalReleaseFixture,
		"RENDER_SIGNER_IMAGE", signer,
		"RENDER_COSIGN_PUBLIC_KEY_SHA256", keys.cosignPublicSHA256,
		// The key is a literal block in the fixture, indented eight spaces.
		"RENDER_COSIGN_PUBLIC_KEY", strings.ReplaceAll(strings.TrimSuffix(keys.cosignPublic, "\n"), "\n", "\n        "),
		"RENDER_RELEASE_GIT_URL", gitURL,
		"RENDER_RELEASE_GIT_HOST_KEY_FINGERPRINT", fingerprint,
	)

	files := map[string]string{
		"go.mod":                                  "module example.invalid/layer-release-canary\n\ngo 1.27.4\n",
		".chglog/config-keepachangelog.yml":       chglogKeepConfig,
		".chglog/CHANGELOG-keepachangelog.tpl":    chglogKeepTemplate,
		".chglog/config-minimal.yml":              chglogMinimalConfig,
		".chglog/CHANGELOG-minimal.tpl":           chglogMinimalTemplate,
		"CHANGELOG.md":                            releaseCanaryChangelog,
		releaseGoCanaryMain:                       releaseCanaryMain,
		".forgejo/workflows/" + workflow + ".yml": rendered,
	}
	if adverseTest != "" {
		files[releaseCanaryTest] = adverseTest
	}

	if shape != nil {
		shape(files)
	}

	// A canary's declaration says what its release bumps, and so which
	// version jobs run. One that bumps in no family is the meta case.
	declaration := files[layerDeclarationFile]

	bumps, families, err := declaredReleaseBumps(declaration)
	if err != nil {
		t.Fatal(err)
	}

	request := livetest.CommitFiles(t, target, repo, livetest.FileCommit{
		Branch: layerMain, Message: "feat: add the minimal signed binary release canary", Files: files,
	})

	packages := livetest.OwnerPackages(t, target)

	// The request is an annotated tag on the head of main, and pushing it is
	// the trigger.
	livetest.AnnotateTag(t, target, repo, releaseRequestTag, layerMain, "Request release v0.0.1")

	run := livetest.WaitForLayerRun(t, target, repo, workflow, "push")

	wantRun := jobSuccess
	if blocked {
		wantRun = jobFailure
	}

	jobs := scenario.requireStatus(t, run, wantRun, secrets)

	if !blocked {
		requireReleaseJobs(t, jobs, run.ID, scenario.label, families)
	}

	// The prepare workflow ended before the build began, so the release
	// commit and the signed final tag are there whatever the build did next.
	main := requireReleaseGit(t, target, repo, keys, request, releaseRequestTag, releaseFinalTag)
	scenario.requireBranches(t, map[string]string{layerMain: main})

	if blocked {
		requireReleaseBlocked(t, scenario, jobs, run.ID)
	} else {
		signed := requireReleaseHandOff(t, scenario, run.ID, families)
		requireReleaseAssets(t, scenario, keys, request, signed)
	}

	// A log is the one place a key would surface, so the log of every job
	// that ran is read. The build's also holds what the adverse test did, and
	// the release commit job's what the bump read from a declaration.
	var (
		names     []string
		commitLog string
	)

	for _, job := range jobs {
		names = append(names, job.Name)

		if len(job.RunsOn) == 0 || job.Status != jobSuccess && job.Status != jobFailure {
			continue
		}

		log := livetest.JobLog(t, target, repo, job)
		if job.Name == releaseCommitJob {
			commitLog = log
		}

		if adverseTest != "" && job.Name == releaseBuildJob {
			requireAdverseTestLog(t, log, adverseTest, enforced)
		}

		requireNoReleaseKey(t, job.Name, log, keys)
	}

	if declaration != "" {
		mirror := livetest.MirrorRepo(t, target, repo)

		changed, err := mirror.Git(t, "diff-tree", "--no-commit-id", "--name-only", "-r", request, main)
		if err != nil {
			t.Fatalf("release commit of the declared release: %v", err)
		}

		before, _ := mirror.Git(t, "show", request+":"+releaseChangelog)

		after, err := mirror.Git(t, "show", main+":"+releaseChangelog)
		if err != nil {
			t.Fatalf("changelog of the declared release: %v", err)
		}

		// A family's bump is held to the plan's version files, each manifest
		// with the lockfile the request had beside it.
		var findings []string
		if len(families) == 0 {
			findings = metaReleaseFindings(declaration, names, strings.Fields(changed), commitLog)
		} else {
			findings = releaseCommitScopeFindings(strings.Fields(changed), bumps, func(file string) bool {
				_, err := mirror.Git(t, "cat-file", "-e", request+":"+file)

				return err == nil
			})
		}

		for _, finding := range append(findings, releaseChangelogFindings(before, after, strings.TrimPrefix(releaseFinalTag, "v"))...) {
			t.Error(finding)
		}
	}

	scenario.requireSamePackages(t, packages)

	if keysOnRepo := livetest.RepoCount(t, target, repo, "/keys"); keysOnRepo != 1 {
		t.Errorf("the repository has %d deploy keys, want only the bot's", keysOnRepo)
	}

	return main
}

// requireNoReleaseKey holds one job's log to none of the release's signing
// material: no line of either private key, and not the passphrase.
func requireNoReleaseKey(t *testing.T, job, log string, keys releaseKeys) {
	t.Helper()

	for what, secret := range map[string]string{"SSH signing key": keys.sshPrivate, "Cosign private key": keys.cosignPrivate} {
		for line := range strings.SplitSeq(strings.TrimSpace(secret), "\n") {
			if !strings.HasPrefix(line, "-----") && len(line) >= 16 && strings.Contains(log, line) {
				t.Errorf("the log of job %q holds a line of the %s", job, what)
			}
		}
	}

	if keys.passphrase != "" && strings.Contains(log, keys.passphrase) {
		t.Errorf("the log of job %q holds the Cosign passphrase", job)
	}
}

// requireReleaseBlocked holds a run whose build refused the tests to what
// that leaves: the prepare workflow's jobs successful, the build failed on the
// runner, every other job never started, and nothing a release would publish.
// The renderer's changelog is the one artifact: it is uploaded before the
// build, and the build fails before it uploads the dist hand-off.
func requireReleaseBlocked(t *testing.T, scenario layerScenario, jobs []livetest.RunJob, runID int64) {
	t.Helper()

	// A job that never started is one no runner took. The status the forge
	// gives it is its own: it listed the unstarted publishing caller as blocked
	// in lab run 557 and as failure in run 560 (2026-11-09). Only the jobs
	// that ran are held to a first attempt on the runner.
	var ran []livetest.RunJob

	statuses := make(map[string]string, len(jobs))

	for _, job := range jobs {
		statuses[job.Name] = job.Status

		want := ""

		switch {
		case job.Name == releaseBuildJob:
			want = jobFailure
		case job.Name == "prepare" || job.Name == "Check: release settings" || strings.HasPrefix(job.Name, "Prepare: "):
			want = jobSuccess
		case job.Started():
			t.Errorf("a runner took job %q (%s) after the build failed, want it never started", job.Name, job.Status)
		}

		if want == "" {
			continue
		}

		if job.Status != want {
			t.Errorf("job %q is %s, want %s", job.Name, job.Status, want)
		}

		ran = append(ran, job)
	}

	if statuses[releaseBuildJob] == "" || statuses["Prepare: release commit and tag"] == "" {
		t.Errorf("job statuses are %v, want the prepared release and its build among them", statuses)
	}

	requireJobsOnRunner(t, ran, runID, scenario.label)

	target, repo := scenario.target, scenario.repo

	if releases, tags := livetest.RepoCount(t, target, repo, "/releases"), livetest.RepoCount(t, target, repo, "/tags"); releases != 0 || tags != 2 {
		t.Errorf("the repository has %d releases and %d tags, want no release and only the request and final tags", releases, tags)
	}

	artifacts := livetest.RunArtifacts(t, target, repo, runID)
	if len(artifacts) != 1 || artifacts[0].Name != "release-changelog" {
		t.Errorf("the blocked run left artifacts %+v, want only release-changelog and no dist hand-off", artifacts)
	}
}

// releaseKeys is the signing material of one release, made for it.
type releaseKeys struct {
	dir                string
	sshPrivate         string
	sshPublic          string
	cosignPrivate      string
	cosignPublic       string
	cosignPublicPath   string
	cosignPublicSHA256 string
	passphrase         string
	// gpgFingerprint is the trial's GPG key's, in the GnuPG home under dir,
	// where a release has one.
	gpgFingerprint string
}

func newReleaseKeys(t *testing.T, target livetest.Target) releaseKeys {
	t.Helper()

	keys := releaseKeys{dir: t.TempDir()}
	keys.sshPrivate, keys.sshPublic = livetest.SSHKey(t, keys.dir)

	privatePath, publicPath := trialCosignKey(t, target, keys.dir)
	keys.cosignPublicPath = publicPath

	passphrase, err := os.ReadFile(filepath.Join(filepath.Dir(privatePath), signingKeyPassphraseFile))
	if err != nil {
		t.Fatal(err)
	}

	keys.passphrase = string(passphrase)

	private, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}

	public, err := os.ReadFile(publicPath)
	if err != nil {
		t.Fatal(err)
	}

	// The digest a consumer writes into its workflow is of the key as a file
	// ending in one newline, which is how the signer job writes it back.
	keys.cosignPrivate = string(private)
	keys.cosignPublic = strings.TrimSuffix(string(public), "\n") + "\n"
	digest := sha256.Sum256([]byte(keys.cosignPublic))
	keys.cosignPublicSHA256 = hex.EncodeToString(digest[:])
	t.Logf("signing key: public key sha256 %s", keys.cosignPublicSHA256)

	return keys
}

// signingKeyPassphraseFile holds the passphrase of a key pair beside it.
const signingKeyPassphraseFile = "lab-cosign.passphrase"

// checkTrialCosignKey is trialCosignKey's refusal without its effect, for a
// scenario to run before admission: a lab key not yet made passes.
func checkTrialCosignKey(t *testing.T, target livetest.Target) {
	t.Helper()

	signing, configured, err := livetest.LabSigningKeyDir(os.Getenv, target.CAFile)
	switch {
	case err != nil:
	case configured:
		err = livetest.CheckReusedSigningInputs(signing)
	case signing != "":
		err = livetest.CheckLabSigningKey(signing)
	}

	if err != nil {
		t.Fatal(err)
	}
}

// trialCosignKey returns the passphrase-protected key pair a trial signs
// with. As an organization signs every release with one key, so a second
// release finds and verifies the bases the first one signed, it is the
// lab's own key, made once beside the lab's PKI (livetest.LabSigningKeyDir),
// or the existing pair FORGE_CI_LIVE_SIGNING_KEY_DIR names. Only a lab that
// names no CA file, and so keeps no state, gets a fresh pair in dir.
func trialCosignKey(t *testing.T, target livetest.Target, dir string) (string, string) {
	t.Helper()

	signing, configured, err := livetest.LabSigningKeyDir(os.Getenv, target.CAFile)
	if err != nil {
		t.Fatal(err)
	}

	switch {
	case configured:
		if err := livetest.CheckReusedSigningInputs(signing); err != nil {
			t.Fatal(err)
		}

		t.Logf("signing key: the configured pair in %s", signing)
	case signing == "":
		random := make([]byte, 16)
		if _, err := rand.Read(random); err != nil {
			t.Fatal(err)
		}

		passphrase := hex.EncodeToString(random)
		if err := os.WriteFile(filepath.Join(dir, signingKeyPassphraseFile), []byte(passphrase), 0o600); err != nil {
			t.Fatal(err)
		}

		t.Log("signing key: fresh for this run, as the lab names no CA file to keep one beside; no published base can be reused")

		return livetest.CosignKeyWithPassword(t, dir, passphrase)
	default:
		created, err := livetest.EnsureLabSigningKey(signing, func(staging, passphrase string) {
			livetest.CosignKeyWithPassword(t, staging, passphrase)
		})
		if err != nil {
			t.Fatal(err)
		}

		if created {
			t.Logf("signing key: made the lab's key in %s; this trial builds its bases, later ones reuse them", signing)
		} else {
			t.Logf("signing key: the lab's key in %s", signing)
		}
	}

	return filepath.Join(signing, "lab-cosign.key"), filepath.Join(signing, "lab-cosign.pub")
}

// requireReleaseJobs holds the run to the two called workflows' jobs and the
// consumer's build, under the two calling jobs. Package publication must be
// skipped for this binary-only fixture. families are
// those the release's plan bumps in, none for the bump's one empty row.
func requireReleaseJobs(t *testing.T, jobs []livetest.RunJob, runID int64, label string, families []string) {
	t.Helper()

	want, versionJobs := releaseRunJobs(families)

	onRunner, wrappers := requireJobsOnRunner(t, jobs, runID, label)

	// Forgejo appends a matrix row's values to the name the workflow gives it.
	for i, name := range onRunner {
		onRunner[i] = releaseVersionJobName(name, versionJobs)
	}

	if !slices.Equal(onRunner, want) || len(wrappers) != 2 {
		t.Errorf("the run's jobs are %v on the runner and %v without one, want %v under two callers", onRunner, wrappers, want)
	}

	for _, job := range jobs {
		want := jobSuccess
		if job.Name == "Publish: packages" {
			want = "skipped"
		}

		if job.Status != want {
			t.Errorf("job %q is %s, want %s", job.Name, job.Status, want)
		}
	}
}

// requireReleaseGit asks a mirror of the repository what the release did to
// its history, and git, with the bot's public key as the only allowed signer,
// who signed it. It returns the release commit, the head of main.
func requireReleaseGit(t *testing.T, target livetest.Target, repo string, keys releaseKeys, request, requestTag, finalTag string) string {
	t.Helper()

	mirror := livetest.MirrorRepo(t, target, repo)
	git := func(args ...string) string {
		out, err := mirror.Git(t, args...)
		if err != nil {
			t.Fatalf("release history: %v", err)
		}

		return out
	}

	main := git("rev-parse", "refs/heads/"+layerMain)
	if parents := git("rev-list", "--parents", "-n", "1", main); parents != main+" "+request || git("rev-list", "--count", request+".."+main) != "1" {
		t.Errorf("main is at %q, want one release commit whose only parent is the request %s", parents, request)
	}

	if tagged := git("rev-parse", "refs/tags/"+finalTag+"^{commit}"); tagged != main {
		t.Errorf("%s points at %s, want the release commit %s", finalTag, tagged, main)
	}

	if requested := git("rev-parse", "refs/tags/"+requestTag+"^{commit}"); requested != request {
		t.Errorf("%s moved to %s, want it left at %s", requestTag, requested, request)
	}

	// The bot's key as the only allowed signer, and a control file whose only
	// key was made here and signed nothing. The principal is only a name for
	// the one key in each file.
	trust := releaseSignerTrust{
		allowed: filepath.Join(keys.dir, "allowed-signers"), foreign: filepath.Join(keys.dir, "foreign-signers"),
		publicKey: keys.sshPublic,
	}
	_, foreignKey := livetest.SSHKey(t, t.TempDir())

	for path, key := range map[string]string{trust.allowed: keys.sshPublic, trust.foreign: foreignKey} {
		if err := os.WriteFile(path, []byte(releaseBotEmail+" "+key+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, finding := range releaseSignerFindings(func(args ...string) (string, error) { return mirror.Git(t, args...) }, trust, main, finalTag) {
		t.Error(finding)
	}

	// Read fixture expectations from the admitted request, never mutable host
	// files or self-reported published metadata. Git modes reject symlink blobs.
	if listed := git("ls-tree", request, "--", ".gitlab/generic-cli-kind"); listed != "" {
		for _, path := range []string{".gitlab/generic-cli-kind", ".gitlab/generic-cli-source.json"} {
			if !strings.HasPrefix(git("ls-tree", request, "--", path), "100644 blob ") {
				t.Fatalf("CLI expectation is not a regular Git blob: %s", path)
			}
		}

		requireCLIRelease(t, target, repo, keys, finalTag, main,
			strings.TrimSpace(git("show", request+":.gitlab/generic-cli-kind")),
			[]byte(git("show", request+":.gitlab/generic-cli-source.json")))
	}

	return main
}

// requireReleaseHandOff reads the rendered changelog, the build's unsigned
// dist and the signer's signed one, and returns the signed files. Signing may
// add files and must not change one the build declared. Each of families, the
// ones the release's plan bumps in, hands over its version patch besides.
func requireReleaseHandOff(t *testing.T, scenario layerScenario, runID int64, families []string) map[string][]byte {
	t.Helper()

	trees := map[string]map[string][]byte{}

	artifacts := livetest.RunArtifacts(t, scenario.target, scenario.repo, runID)
	for _, artifact := range artifacts {
		tree, err := livetest.ZIPTree(livetest.ArtifactZIP(t, scenario.target, scenario.repo, artifact.ID), maxReleaseFile)
		if err != nil || artifact.Expired {
			t.Fatalf("artifact %s (expired: %t) is not a plain tree: %v", artifact.Name, artifact.Expired, err)
		}

		trees[artifact.Name] = tree
	}

	unsigned, signed := trees["build-dist"], trees["signed-dist"]
	if len(artifacts) != 3+len(families) || unsigned == nil || signed == nil || trees["release-changelog"] == nil {
		t.Fatalf("the run left artifacts %+v, want release-changelog, build-dist, signed-dist and a version patch for each of %v", artifacts, families)
	}

	for _, finding := range versionPatchFindings(families, trees) {
		t.Error(finding)
	}

	if got, want := sortedNames(trees["release-changelog"]), sortedNames(namesOf("CHANGELOG.md", "commit-msg.txt")); !slices.Equal(got, want) {
		t.Errorf("the renderer handed over %v, want only %v", got, want)
	}

	if got, want := sortedNames(unsigned), sortedNames(namesOf(releaseArchive, releaseSBOMDocument, releaseSBOMBundle, releaseChecksums, releaseManifest, releaseNotes)); !slices.Equal(got, want) {
		t.Errorf("the build handed over %v, want %v", got, want)
	}

	if got, want := sortedNames(signed), sortedNames(namesOf(append(releaseAssets(), releaseSBOMDocument, releaseManifest, releaseNotes)...)); !slices.Equal(got, want) {
		t.Errorf("the signer handed over %v, want %v", got, want)
	}

	notes := string(unsigned[releaseNotes])
	if !strings.HasPrefix(notes, "## [0.0.1]") ||
		!strings.Contains(notes, "minimal signed binary release canary") ||
		strings.Contains(notes, "## [Unreleased]") {
		t.Errorf("release notes do not contain only the prepared version section: %q", notes)
	}

	// The manifest is the one file the signer rewrites: it gains the
	// signatures and the provenance.
	for name, content := range unsigned {
		if name != releaseManifest && !bytes.Equal(signed[name], content) {
			t.Errorf("signing changed %s, which the build declared", name)
		}
	}

	return signed
}

// requireReleaseAssets holds the published release to the signed hand-off and
// checks each file for what it claims.
func requireReleaseAssets(t *testing.T, scenario layerScenario, keys releaseKeys, source string, signed map[string][]byte) {
	t.Helper()

	target, repo := scenario.target, scenario.repo

	if releases, tags := livetest.RepoCount(t, target, repo, "/releases"), livetest.RepoCount(t, target, repo, "/tags"); releases != 1 || tags != 2 {
		t.Errorf("the repository has %d releases and %d tags, want one release and the request and final tags", releases, tags)
	}

	release := livetest.ReadRelease(t, target, repo, releaseFinalTag)
	if release.TagName != releaseFinalTag || release.Draft || release.Prerelease {
		t.Errorf("the release is %+v, want a published release of %s", release, releaseFinalTag)
	}

	if strings.TrimSpace(release.Body) != strings.TrimSpace(string(signed[releaseNotes])) {
		t.Error("the published release body differs from the changelog-section notes handed to the signer")
	}

	published := make(map[string][]byte, len(release.Assets))

	names := make([]string, 0, len(release.Assets))
	for _, asset := range release.Assets {
		names = append(names, asset.Name)
	}

	evidence, err := livetest.NewReleaseEvidence(target, repo, releaseFinalTag, source, names, releaseEvidenceSecrets(keys))
	if err != nil {
		t.Fatal("retain release inventory: ", err)
	}

	for _, asset := range release.Assets {
		if _, twice := published[asset.Name]; twice {
			t.Errorf("the release lists %s twice", asset.Name)
		}

		published[asset.Name] = livetest.Download(t, target, asset.URL, maxReleaseFile)
		if err := evidence.Retain(asset.Name, published[asset.Name]); err != nil {
			t.Fatal("retain release payload: ", err)
		}
	}

	if got, want := sortedNames(published), sortedNames(namesOf(releaseAssets()...)); !slices.Equal(got, want) {
		t.Fatalf("the release offers %v, want exactly %v", got, want)
	}

	for name, content := range published {
		if len(content) == 0 || !bytes.Equal(content, signed[name]) {
			t.Errorf("the published %s differs from the file the signer handed over", name)
		}
	}

	digests := map[string]string{releaseArchive: sha256Hex(published[releaseArchive]), releaseSBOMBundle: sha256Hex(published[releaseSBOMBundle])}

	wantChecksums := digests[releaseArchive] + "  " + releaseArchive + "\n" + digests[releaseSBOMBundle] + "  " + releaseSBOMBundle + "\n"
	if got := string(published[releaseChecksums]); !sameLines(got, wantChecksums) {
		t.Errorf("the checksums file is %q, want the real digests of the archive and the SBOM bundle:\n%s", got, wantChecksums)
	}

	if subjects, err := provenanceSubjects(published[releaseProvenance]); err != nil || len(subjects) != len(digests) ||
		subjects[releaseArchive] != digests[releaseArchive] || subjects[releaseSBOMBundle] != digests[releaseSBOMBundle] {
		t.Errorf("the provenance statement names subjects %v (%v), want the archive and the SBOM bundle by their digests", subjects, err)
	}

	// The bundle holds the build's SBOM under its file name, and nothing else.
	if sboms, err := tarGzipFiles(published[releaseSBOMBundle]); err != nil || len(sboms) != 1 || len(signed[releaseSBOMDocument]) == 0 ||
		!bytes.Equal(sboms[releaseSBOMDocument], signed[releaseSBOMDocument]) {
		t.Errorf("the SBOM bundle holds %v (%v), want only the build's %s", sortedNames(sboms), err, releaseSBOMDocument)
	}

	// Every published file has its own signature, not the checksums alone.
	for _, name := range []string{releaseChecksums, releaseArchive, releaseSBOMBundle, releaseProvenance} {
		if err := livetest.VerifyBlob(t, target, keys.cosignPublicPath, published[name], published[name+bundleSuffix]); err != nil {
			t.Errorf("the bundle of %s does not verify against the release's public key: %v", name, err)
		}
	}

	requireReleaseBundleRejections(t, target, keys.cosignPublicPath, published[releaseChecksums], published[releaseChecksums+bundleSuffix])

	if err := archiveHoldsBinary(published[releaseArchive], "layer-release-canary_0.0.1_linux_amd64/layer-release-canary"); err != nil {
		t.Errorf("the release archive: %v", err)
	}
}

// The positive verification uses the actual downloaded release bytes. Keep the
// bundle well-formed when changing its signature so a parser refusal cannot pass.
func requireReleaseBundleRejections(t *testing.T, target livetest.Target, publicKey string, blob, bundle []byte) {
	t.Helper()

	var document map[string]any

	decoder := json.NewDecoder(bytes.NewReader(bundle))
	decoder.UseNumber()

	if err := decoder.Decode(&document); err != nil {
		t.Fatal(err)
	}

	message, ok := document["messageSignature"].(map[string]any)
	if !ok {
		t.Fatal("published bundle has no message signature")
	}

	encoded, ok := message["signature"].(string)
	if !ok {
		t.Fatal("published bundle signature is not a string")
	}

	signature, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(signature) == 0 {
		t.Fatalf("published bundle has no decodable signature: %v", err)
	}

	signature[len(signature)-1] ^= 1
	message["signature"] = base64.StdEncoding.EncodeToString(signature)

	changedBundle, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}

	_, wrongKey := livetest.CosignKey(t, t.TempDir())
	for _, tc := range []struct {
		name, key    string
		blob, bundle []byte
	}{
		{"changed content", publicKey, append(bytes.Clone(blob), '\n'), bundle},
		{"changed signature", publicKey, blob, changedBundle},
		{"wrong key", wrongKey, blob, bundle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := livetest.VerifyBlob(t, target, tc.key, tc.blob, tc.bundle)

			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(err.Error(), "failed to verify signature") {
				t.Fatalf("release bundle was not rejected for %s: %v", tc.name, err)
			}
		})
	}
}

func namesOf(names ...string) map[string][]byte {
	set := make(map[string][]byte, len(names))
	for _, name := range names {
		set[name] = nil
	}

	return set
}

func sortedNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}

	slices.Sort(names)

	return names
}

func sha256Hex(content []byte) string {
	digest := sha256.Sum256(content)

	return hex.EncodeToString(digest[:])
}

// sameLines compares two newline-terminated texts as sets of lines: the order
// of a checksums file is the producer's to choose.
func sameLines(got, want string) bool {
	gotLines, wantLines := strings.Split(got, "\n"), strings.Split(want, "\n")
	slices.Sort(gotLines)
	slices.Sort(wantLines)

	return strings.HasSuffix(got, "\n") && slices.Equal(gotLines, wantLines)
}

// provenanceSubjects reads a SLSA v1 in-toto statement and returns its
// subjects' SHA-256 digests by name.
func provenanceSubjects(statement []byte) (map[string]string, error) {
	var parsed struct {
		Type          string         `json:"_type"`
		PredicateType string         `json:"predicateType"`
		Predicate     map[string]any `json:"predicate"`
		Subject       []struct {
			Name   string            `json:"name"`
			Digest map[string]string `json:"digest"`
		} `json:"subject"`
	}

	if err := json.Unmarshal(statement, &parsed); err != nil {
		return nil, err
	}

	if parsed.Type != "https://in-toto.io/Statement/v1" || parsed.PredicateType != "https://slsa.dev/provenance/v1" || parsed.Predicate == nil {
		return nil, fmt.Errorf("not a SLSA v1 provenance statement: %w", errs.ErrValidation)
	}

	subjects := make(map[string]string, len(parsed.Subject))
	for _, subject := range parsed.Subject {
		subjects[subject.Name] = subject.Digest["sha256"]
	}

	return subjects, nil
}

// tarGzipFiles reads the regular files of a tar.gz, content by name.
func tarGzipFiles(archive []byte) (map[string][]byte, error) {
	unzipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}

	files := map[string][]byte{}

	for reader := tar.NewReader(unzipped); ; {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}

		if err != nil {
			return nil, err
		}

		if header.Typeflag != tar.TypeReg {
			continue
		}

		if files[header.Name], err = io.ReadAll(io.LimitReader(reader, maxReleaseFile)); err != nil {
			return nil, err
		}
	}
}

// archiveHoldsBinary checks that a gzipped tar holds exactly one regular
// file, at path, and that it is an ELF executable.
func archiveHoldsBinary(archive []byte, path string) error {
	unzipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return err
	}

	reader := tar.NewReader(unzipped)
	files := 0

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return err
		}

		if header.Typeflag != tar.TypeReg {
			continue
		}

		files++

		magic := make([]byte, 4)
		if _, err := io.ReadFull(reader, magic); err != nil || header.Name != path || string(magic) != "\x7fELF" {
			return fmt.Errorf("holds %s, which is not the ELF binary at %s: %w", header.Name, path, errs.ErrValidation)
		}
	}

	if files != 1 {
		return fmt.Errorf("holds %d regular files, want the one binary: %w", files, errs.ErrValidation)
	}

	return nil
}
