// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/testutil/testenv"
)

// stageRegistry is a loopback registry that records every request. The
// library's registry keeps one blob store for all repositories; this one says
// a repository under /v2/mirror/ has none until a blob is put there, as a
// registry with a store per repository does.
//
// With a user it answers only that user, whose password is its name with
// "-token" appended.
type stageRegistry struct {
	host     string
	user     string
	mu       sync.Mutex
	requests []string
}

func newStageRegistry(t *testing.T, user string) *stageRegistry {
	t.Helper()

	store := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	reg := &stageRegistry{user: user}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		reg.mu.Lock()
		reg.requests = append(reg.requests, request.Method+" "+request.URL.RequestURI())
		reg.mu.Unlock()

		if gotUser, password, _ := request.BasicAuth(); user != "" && (gotUser != user || password != user+"-token") {
			response.Header().Set("WWW-Authenticate", `Basic realm="stage"`)
			response.WriteHeader(http.StatusUnauthorized)

			return
		}

		if request.Method == http.MethodHead && strings.HasPrefix(request.URL.Path, "/v2/mirror/") && strings.Contains(request.URL.Path, "/blobs/") {
			response.WriteHeader(http.StatusNotFound)

			return
		}

		store.ServeHTTP(response, request)
	}))
	t.Cleanup(server.Close)
	reg.host = strings.TrimPrefix(server.URL, "http://")

	return reg
}

// uploads lists the blob uploads the registry was asked to start.
func (r *stageRegistry) uploads() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var started []string

	for _, request := range r.requests {
		if strings.HasPrefix(request, http.MethodPost+" ") && strings.Contains(request, "/blobs/uploads/") {
			started = append(started, request)
		}
	}

	return started
}

func (r *stageRegistry) options(t *testing.T) []crane.Option {
	t.Helper()

	return []crane.Option{crane.WithContext(t.Context()), crane.Insecure, crane.WithAuth(&authn.Basic{Username: r.user, Password: r.user + "-token"})}
}

func (r *stageRegistry) digest(t *testing.T, ref string) (string, bool) {
	t.Helper()

	got, err := crane.Digest(r.host+"/"+ref, r.options(t)...)

	return got, err == nil
}

// stageFixture is a release v1.0.0 whose one image waits at its candidate
// tag in the build registry, signed by a cosign signature tag.
type stageFixture struct {
	env            *testenv.Env
	build, other   *stageRegistry
	digest, sigTag string
}

func newStageFixture(t *testing.T) stageFixture {
	t.Helper()

	env := testenv.New(t)
	t.Chdir(env.Temp)
	t.Setenv("CI_TEMP_DIR", env.MkdirAll("runner-temp"))

	fixture := stageFixture{env: env, build: newStageRegistry(t, ""), other: newStageRegistry(t, "stager")}
	options := []crane.Option{crane.WithContext(t.Context()), crane.Insecure}
	repository := fixture.build.host + "/owner/app"

	image, err := random.Image(64, 2)
	require.NoError(t, err)
	digest, err := image.Digest()
	require.NoError(t, err)
	require.NoError(t, crane.Push(image, repository+":staging-v1.0.0", options...))

	fixture.digest = digest.String()
	fixture.sigTag = strings.Replace(fixture.digest, ":", "-", 1) + ".sig"
	signature, err := random.Image(16, 1)
	require.NoError(t, err)
	require.NoError(t, crane.Push(signature, repository+":"+fixture.sigTag, options...))
	require.NoError(t, crane.Push(signature, repository+":"+strings.TrimSuffix(fixture.sigTag, ".sig")+".att", options...))

	ledger, err := imageledger.Marshal([]imageledger.Entry{{
		Ref: repository + "@" + fixture.digest, Digest: fixture.digest,
		FinalTag: repository + ":v1.0.0", MovingTags: []string{repository + ":stable"}, CandidateTag: repository + ":staging-v1.0.0",
	}})
	require.NoError(t, err)
	env.MkdirAll("dist")
	require.NoError(t, os.WriteFile("dist/release-images.json", ledger, 0o600))
	require.NoError(t, os.WriteFile("registry-token", []byte("build-token"), 0o600))
	require.NoError(t, os.WriteFile("stage-token", []byte("stager-token"), 0o600))

	// Only what the commands under test ask counts.
	fixture.build.requests = nil

	return fixture
}

// run runs a release-images verb on the images of the build registry, which
// is not the forge's own, with the build registry's credentials.
func (f stageFixture) run(t *testing.T, verb string, extra ...string) error {
	t.Helper()

	_, err := f.output(t, verb, extra...)

	return err
}

// output is run, returning what the verb wrote to stderr.
func (f stageFixture) output(t *testing.T, verb string, extra ...string) (string, error) {
	t.Helper()

	args := []string{
		"--registry", "registry.example", "--expected-image-repository", f.build.host + "/owner/app",
		"--registry-username", "builder", "--registry-password-file", "registry-token",
	}
	if verb == subCmdRollback {
		args = append(args, "--state-dir", "state")
	}

	return runReleaseImagesVerb(t, f.env, verb, append(args, extra...)...)
}

func dryRunLines(output string) []string {
	var lines []string

	for line := range strings.Lines(output) {
		if strings.HasPrefix(line, "[dry-run]") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}

	return lines
}

func (f stageFixture) otherRegistryArgs() []string {
	return []string{"--stage", "dev", "--stage-repo", f.other.host, "--stage-registry-username", "stager", "--stage-registry-password-file", "stage-token"}
}

// A stage in the build repository is a tag move: no blob is uploaded and no
// signature copied, the journal is the stage's own, and rollback of that
// stage deletes the tag it created and nothing else. A plain registry refuses
// to delete a tag that shares its manifest, so the rollback here is a dry run.
func TestReleaseImagesStage_InTheBuildRepositoryMovesTheTag(t *testing.T) {
	fixture := newStageFixture(t)

	require.NoError(t, fixture.run(t, subCmdPromote, "--stage", "dev"))

	got, ok := fixture.build.digest(t, "owner/app:stage-dev")
	require.True(t, ok)
	require.Equal(t, fixture.digest, got)
	require.Empty(t, fixture.build.uploads())
	require.NoFileExists(t, "state/image-promotions.jsonl")

	journal, err := os.ReadFile("state/image-promotions-dev.jsonl")
	require.NoError(t, err)
	require.Contains(t, string(journal), `"stage":"dev"`)
	require.NotContains(t, string(journal), "final_tag")

	output, err := fixture.output(t, subCmdRollback, "--stage", "dev", "--dry-run")
	require.NoError(t, err)
	require.Equal(t, []string{"[dry-run] would delete " + fixture.build.host + "/owner/app:stage-dev"}, dryRunLines(output))
}

func TestReleaseImagesStage_SingleSuffixRequiresExplicitMatchingTag(t *testing.T) {
	for _, release := range []string{"", "v1.0.1", "v1.0.0"} {
		t.Run(release, func(t *testing.T) {
			fixture := newStageFixture(t)
			for _, key := range []string{"TAG_NAME", "RELEASE_TAG", "REF_NAME", "CI_REF_NAME", "FORGEJO_REF_NAME", "GITHUB_REF_NAME"} {
				t.Setenv(key, "")
			}

			base := fixture.build.host + "/owner/app"
			require.NoError(t, crane.Tag(base+":staging-v1.0.0", "staging-v1.0.0-go", fixture.build.options(t)...))
			ledger, err := imageledger.Marshal([]imageledger.Entry{{
				Ref: base + "@" + fixture.digest, Digest: fixture.digest,
				FinalTag: base + ":v1.0.0-go", CandidateTag: base + ":staging-v1.0.0-go",
			}})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile("dist/release-images.json", ledger, 0o600))

			args := []string{subCmdPromote, "--stage", "dev", "--state-dir", "state",
				"--server-url", "https://registry.example", "--repository", "owner/app",
				"--registry", "registry.example", "--expected-image-repository", base,
				"--registry-username", "builder", "--registry-password-file", "registry-token"}
			if release != "" {
				args = append(args, "--tag", release)
			}

			for _, command := range releaseImagesGroup().Commands {
				if command.Name == subCmdPromote {
					err = command.Run(t.Context(), args)
				}
			}

			if release != "v1.0.0" {
				require.Error(t, err)
				require.NoFileExists(t, "state/image-promotions-dev.jsonl")
				_, ok := fixture.build.digest(t, "owner/app:v1.0.0-go")
				require.False(t, ok, "invalid prefix cannot create the retained final")
			} else {
				require.NoError(t, err)
			}

			got, ok := fixture.build.digest(t, "owner/app:stage-dev-go")
			require.Equal(t, release == "v1.0.0", ok)

			if ok {
				require.Equal(t, fixture.digest, got)
			}

			_, ok = fixture.build.digest(t, "owner/app:stage-dev")
			require.False(t, ok, "the image suffix must never be dropped")
		})
	}
}

// A stage in another repository on the build registry copies the image with
// its signature and asks the registry to mount every blob from the build
// repository rather than upload it.
func TestReleaseImagesStage_InAnotherRepositoryMountsTheBlobs(t *testing.T) {
	fixture := newStageFixture(t)

	require.NoError(t, fixture.run(t, subCmdPromote, "--stage", "dev", "--stage-repo", fixture.build.host+"/mirror"))

	got, ok := fixture.build.digest(t, "mirror/owner/app:stage-dev")
	require.True(t, ok)
	require.Equal(t, fixture.digest, got)

	_, ok = fixture.build.digest(t, "mirror/owner/app:"+fixture.sigTag)
	require.True(t, ok, "the signature travels with the image")

	uploads := fixture.build.uploads()
	require.NotEmpty(t, uploads)

	for _, upload := range uploads {
		require.Contains(t, upload, "/v2/mirror/owner/app/blobs/uploads/")
		require.Contains(t, upload, "from=owner%2Fapp", "every blob is mounted from the build repository")
	}
}

// A stage on another registry logs in there with its own credentials, copies
// the image and its signature and deletes its tag there on rollback; the build registry keeps the release's tags.
func TestReleaseImagesStage_OnAnotherRegistryCopiesTheImageAndItsSignature(t *testing.T) {
	fixture := newStageFixture(t)
	for _, verb := range []string{subCmdPromote, subCmdRollback} {
		err := fixture.run(t, verb, append(fixture.otherRegistryArgs(), "--stage-registry", "wrong.example")...)
		require.ErrorIs(t, err, errs.ErrValidation)
		require.ErrorContains(t, err, "differs from destination")
	}

	require.Empty(t, fixture.other.requests, "hostname mismatch must precede destination authentication")

	err := fixture.run(t, subCmdPromote, "--stage", "dev", "--stage-repo", fixture.other.host)
	require.ErrorIs(t, err, errs.ErrPermissionDenied)
	require.ErrorContains(t, err, flagStageRegistryUsername)

	err = fixture.run(t, subCmdPromote, "--stage", "dev", "--stage-repo", fixture.other.host, "--stage-registry-username", "stager")
	require.ErrorIs(t, err, errs.ErrPermissionDenied)
	require.ErrorContains(t, err, flagStageRegistryPasswordFile)
	require.Empty(t, fixture.other.requests, "nothing reaches the destination without its credentials")
	require.NoFileExists(t, "state/image-promotions-dev.jsonl")

	t.Setenv(stageRegistryPasswordEnv, "stager-token")
	require.NoError(t, fixture.run(t, subCmdPromote, "--stage", "dev", "--stage-repo", fixture.other.host, "--stage-registry-username", "stager", "--dry-run"))
	t.Setenv(stageRegistryPasswordEnv, "")

	require.NoError(t, fixture.run(t, subCmdPromote, append(fixture.otherRegistryArgs(), "--stage-registry", fixture.other.host)...))

	got, ok := fixture.other.digest(t, "owner/app:stage-dev")
	require.True(t, ok)
	require.Equal(t, fixture.digest, got)

	_, ok = fixture.other.digest(t, "owner/app:"+fixture.sigTag)
	require.True(t, ok, "the signature travels with the image")
	require.NotEmpty(t, fixture.other.uploads())
	attestation := "owner/app:" + strings.TrimSuffix(fixture.sigTag, ".sig") + ".att"
	wantAttestation, ok := fixture.build.digest(t, attestation)
	require.True(t, ok)
	gotAttestation, ok := fixture.other.digest(t, attestation)
	require.True(t, ok, "attestations travel with the retained immutable image")
	require.Equal(t, wantAttestation, gotAttestation)

	err = fixture.run(t, subCmdRollback, "--stage", "staging", "--journal", "state/image-promotions-dev.jsonl", "--stage-repo", fixture.other.host)
	require.ErrorIs(t, err, errs.ErrValidation)
	require.ErrorContains(t, err, `is for stage "dev", not "staging"`)

	// This generic registry has no tag-scoped deletion; deleting the shared
	// manifest would destroy the retained final. Preview the rollback instead.
	output, err := fixture.output(t, subCmdRollback, append(fixture.otherRegistryArgs(), "--dry-run")...)
	require.NoError(t, err)
	require.Equal(t, []string{"[dry-run] would delete " + fixture.other.host + "/owner/app:stage-dev"}, dryRunLines(output))
	err = fixture.run(t, subCmdRollback, fixture.otherRegistryArgs()...)
	require.ErrorIs(t, err, errs.ErrValidation)
	require.ErrorContains(t, err, "serves the same manifest")
	_, ok = fixture.other.digest(t, "owner/app:stage-dev")
	require.True(t, ok, "a refused deletion preserves the pointer too")
	got, ok = fixture.other.digest(t, "owner/app:v1.0.0")
	require.True(t, ok, "the immutable final is retained at the destination")
	require.Equal(t, fixture.digest, got)
}

// Cleanup takes the release stage only: a named stage's tag moves on with
// the next release, so deleting the candidate after it would leave the
// digest untagged in the build repository. Cleanup takes no --stage-repo.
func TestReleaseImagesStage_CleanupRefusesANamedStage(t *testing.T) {
	fixture := newStageFixture(t)

	require.NoError(t, fixture.run(t, subCmdPromote, "--stage", "dev"))

	err := fixture.run(t, subCmdCleanup, "--stage", "dev")
	require.ErrorIs(t, err, errs.ErrUsage)
	require.ErrorContains(t, err, "release stage in the build repository only")

	_, ok := fixture.build.digest(t, "owner/app:staging-v1.0.0")
	require.True(t, ok, "the candidate stays")

	require.Error(t, fixture.run(t, subCmdCleanup, "--stage-repo", fixture.other.host))
}

// Without --stage the release is promoted as before: to its final and moving
// tags, journalled in image-promotions.jsonl without a stage, and cleanup then
// deletes the candidate (a dry run: a plain registry refuses to delete a tag
// that shares its manifest).
func TestReleaseImagesStage_DefaultIsTheRelease(t *testing.T) {
	fixture := newStageFixture(t)

	require.NoError(t, fixture.run(t, subCmdPromote))

	for _, tag := range []string{"v1.0.0", "stable"} {
		got, ok := fixture.build.digest(t, "owner/app:"+tag)
		require.True(t, ok, tag)
		require.Equal(t, fixture.digest, got, tag)
	}

	_, ok := fixture.build.digest(t, "owner/app:release")
	require.False(t, ok)
	require.Empty(t, fixture.build.uploads())

	journal, err := os.ReadFile("state/image-promotions.jsonl")
	require.NoError(t, err)
	require.NotContains(t, string(journal), `"stage"`)
	require.Contains(t, string(journal), `"final_tag":"`+fixture.build.host+`/owner/app:v1.0.0"`)

	output, err := fixture.output(t, subCmdCleanup, "--dry-run")
	require.NoError(t, err)
	require.Equal(t, []string{"[dry-run] would delete " + fixture.build.host + "/owner/app:staging-v1.0.0"}, dryRunLines(output))
}

// The release stays in the build repository the ledger, provenance and
// release notes name: promote and rollback refuse to put it elsewhere, and
// cleanup takes no stage repository at all.
func TestReleaseImagesStage_ReleaseRefusesAnotherRepository(t *testing.T) {
	fixture := newStageFixture(t)

	for _, verb := range []string{subCmdPromote, subCmdRollback} {
		for _, args := range [][]string{
			{"--stage-repo", fixture.other.host},
			{"--stage", "release", "--stage-repo", fixture.build.host + "/mirror"},
			{"--stage-registry-username", "stager"},
			{"--stage-registry-password-file", "stage-token"},
		} {
			err := fixture.run(t, verb, args...)
			require.ErrorIs(t, err, errs.ErrUsage, verb, args)
			require.ErrorContains(t, err, "the release stage stays in the build repository", verb, args)
			require.ErrorContains(t, err, "use an alphanumeric stage such as production", verb, args)
		}
	}

	require.Error(t, fixture.run(t, subCmdCleanup, "--stage-registry-username", "stager"))
	require.Empty(t, fixture.other.requests)
	require.Empty(t, fixture.build.uploads())
	require.NoFileExists(t, "state/image-promotions.jsonl")
}

// A workflow may set the stage registry's variables once for its named-stage
// jobs: the release promotes as before and never reads them, while a named
// stage on another registry still takes them as its defaults.
func TestReleaseImagesStage_ReleaseIgnoresTheStageRegistryVariables(t *testing.T) {
	t.Setenv(stageRegistryUserEnv, "stager")
	t.Setenv(stageRegistryPasswordEnv, "stager-token")
	t.Setenv(stageRepoEnv, "mirror.example")

	common := releaseImagesCommon{Registry: "forge.example", ExpectedImageRepository: "forge.example/owner/app"}
	stageOf := func(args ...string) releaseImagesStage {
		var got releaseImagesStage

		cmd := &cli.Command{
			Name:  "stage",
			Flags: append([]cli.Flag{releaseImagesStageFlag()}, releaseImagesStageFlags()...),
			Action: func(_ context.Context, cmd *cli.Command) error {
				var err error

				got, err = releaseImagesStageFromCmd(cmd, common)

				return err
			},
		}
		require.NoError(t, cmd.Run(t.Context(), append([]string{"stage"}, args...)))

		return got
	}

	release := stageOf()
	require.Equal(t, releaseImagesStage{Stage: release.Stage, Repository: common.ExpectedImageRepository}, release, "the release uses no stage credentials")
	require.NoError(t, release.login("/nonexistent/auth.json"))

	named := stageOf("--stage", "dev")
	require.Equal(t, "mirror.example/owner/app", named.Repository)
	require.True(t, named.OtherRegistry)
	require.Equal(t, "stager", named.Username)

	fixture := newStageFixture(t)
	require.NoError(t, fixture.run(t, subCmdPromote))
	require.Empty(t, fixture.other.requests)

	got, ok := fixture.build.digest(t, "owner/app:v1.0.0")
	require.True(t, ok)
	require.Equal(t, fixture.digest, got)
}

// Stage labels cannot consume the hyphen reserved for an image suffix.
func TestReleaseImagesStage_RefusesNonAlphanumericNames(t *testing.T) {
	for _, name := range []string{"", "dev-go", "-dev", "dev-", "dev_1", "dev.1", "dév", strings.Repeat("a", 64)} {
		for _, verb := range []string{subCmdPromote, subCmdRollback, subCmdCleanup} {
			t.Run(verb+"/"+name, func(t *testing.T) {
				env := testenv.New(t)
				t.Chdir(env.Temp)

				_, err := runReleaseImagesVerb(t, env, verb, "--stage", name)
				require.ErrorIs(t, err, errs.ErrUsage)
				require.ErrorContains(t, err, "alphanumeric token")
			})
		}
	}

	for _, name := range []string{"dev", "Dev", "staging", "prodEU1", "7", strings.Repeat("a", 63)} {
		require.NoError(t, (imageledger.Stage{Name: name}).Validate(), name)
	}
}

// Rollback reads the destination registry's token from a file too, and stdin
// can supply one secret only.
func TestReleaseImagesStage_RefusesTwoSecretsFromStdin(t *testing.T) {
	env := testenv.New(t)
	t.Chdir(env.Temp)

	_, err := runReleaseImagesVerb(t, env, subCmdRollback, "--stage", "dev", "--stage-registry-password-file", "-", "--registry-password-file", "-")
	require.ErrorIs(t, err, errs.ErrUsage)
	require.ErrorContains(t, err, "both read stdin")
}

// Rollback deletes a stage's tags where the stage put them: on another
// registry through that registry, which needs no forge token; on the forge's
// own registry through the forge, which does.
func TestReleaseImagesStageTagDeleter_DeletesOnTheStagesRegistry(t *testing.T) {
	t.Setenv(packageAPITokenEnv, "")

	common := releaseImagesCommon{
		ServerURL:               "https://forge.example",
		Registry:                "forge.example",
		Repository:              "owner/app",
		ExpectedImageRepository: "forge.example/owner/app",
	}

	deleter, err := releaseImagesStage{OtherRegistry: true, Host: "registry.example"}.tagDeleter(&cli.Command{}, common, "/nonexistent/auth.json")
	require.NoError(t, err)

	_, isAdapter := deleter.(*ociregistry.Adapter)
	require.True(t, isAdapter, "deleter = %T, want the plain OCI adapter", deleter)

	_, err = releaseImagesStage{Host: "forge.example"}.tagDeleter(&cli.Command{}, common, "/nonexistent/auth.json")
	require.ErrorIs(t, err, errs.ErrPermissionDenied)
	require.ErrorContains(t, err, "provider tag-deletion token")
}

// Stage pointers are separate from ordinary release aliases; the historical
// latest stage-label refusal still applies before any registry operation.
func TestReleaseImagesStage_SeparatesReleaseAliases(t *testing.T) {
	fixture := newStageFixture(t)

	for _, verb := range []string{subCmdPromote, subCmdRollback, subCmdCleanup} {
		err := fixture.run(t, verb, "--stage", "latest")
		require.ErrorIs(t, err, errs.ErrUsage, verb)
		require.ErrorContains(t, err, "would move the latest tag", verb)
	}

	err := fixture.run(t, subCmdPromote, "--stage", "stable")
	require.NoError(t, err)
	got, ok := fixture.build.digest(t, "owner/app:stage-stable")
	require.True(t, ok)
	require.Equal(t, fixture.digest, got)
	_, ok = fixture.build.digest(t, "owner/app:stable")
	require.False(t, ok, "the ordinary alias was not written")

	_, ok = fixture.build.digest(t, "owner/app:latest")
	require.False(t, ok)
	require.Empty(t, fixture.build.uploads())
	require.NoFileExists(t, "state/image-promotions-latest.jsonl")
	require.FileExists(t, "state/image-promotions-stable.jsonl")
}
