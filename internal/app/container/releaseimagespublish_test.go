// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	"github.com/diggsweden/forge-ci/internal/archive"
	rootcli "github.com/diggsweden/forge-ci/internal/cli"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
	domainsbom "github.com/diggsweden/forge-ci/internal/domain/sbom"
)

type releaseImagesPublishFixture struct {
	in     appcontainer.PublishReleaseImagesInput
	writes *atomic.Int32
	gated  *[]string
	digest map[string]string // <name>-<arch> → staged digest
}

// Optional public evidence is not administrator policy. Run the real root CLI,
// native-layout admission and scanner gate: a finding must stop all writes,
// also for build-only and explicit unsigned/null evidence controls.
func TestSharedPublicationCLIEnforcementIndependentOfImageControls(t *testing.T) {
	for _, controls := range []string{"false", "null"} {
		for _, validateOnly := range []bool{false, true} {
			t.Run(fmt.Sprintf("controls=%s/validate-only=%t", controls, validateOnly), func(t *testing.T) {
				fixture := newReleaseImagesPublishFixture(t)
				require.NoError(t, os.RemoveAll(filepath.Join(fixture.in.LayoutSources["amd64"], "worker-arch-amd64")))
				repository := fixture.in.Plan.Images[0].ImageRepository
				plan, err := pipeline.PlanReleaseImages([]pipeline.PlannedContainer{{Name: "app", ContainerFile: "Containerfile", Context: ".", Platforms: "linux/amd64", ScanSeverity: "HIGH"}}, pipeline.ReleaseImagesInput{ImageRepository: repository, ReleaseTag: fixture.in.ReleaseTag})
				require.NoError(t, err)

				disabled := false
				plan.Images[0].ImageEvidenceControls = domaincontainer.ImageEvidenceControls{SignImage: &disabled, EnableSLSA: &disabled, EnableAnalyzedContainerSBOM: &disabled}
				body, err := json.Marshal(plan)
				require.NoError(t, err)

				if controls == "null" {
					for _, key := range []string{"sign-image", "enable-slsa", "enable-analyzed-container-sbom"} {
						body = []byte(strings.ReplaceAll(string(body), `"`+key+`":false`, `"`+key+`":null`))
					}
				}

				root := t.TempDir()
				planPath := filepath.Join(root, "plan.json")
				require.NoError(t, os.WriteFile(planPath, body, 0o600))

				scanner := `#!/bin/sh
set -eu
if [ "$1" = version ]; then
  printf '%s' '{"VulnerabilityDB":{"Version":2,"UpdatedAt":"2026-11-26T01:07:25Z"}}'
  exit 0
fi
while [ "$#" -gt 0 ]; do
  if [ "$1" = --output ]; then
    shift
    printf '%s' '{"ArtifactName":"img","Results":[{"Target":"debian","Vulnerabilities":[{"VulnerabilityID":"CVE-H","PkgName":"git","InstalledVersion":"2.47","FixedVersion":"2.48","Severity":"HIGH"}]}]}' > "$1"
    exit 0
  fi
  shift
done
exit 99
`
				require.NoError(t, os.WriteFile(filepath.Join(root, "trivy"), []byte(scanner), 0o700))
				t.Setenv("PATH", root+":"+os.Getenv("PATH"))

				args := []string{"forge-ci", "--provider", "local", "container", "release-images", "publish", "--plan", planPath, "--image-repository", repository, "--release-tag", fixture.in.ReleaseTag, "--release-sha", fixture.in.ReleaseSHA, "--layout-source", "amd64=" + fixture.in.LayoutSources["amd64"], "--output-dir", fixture.in.OutputDir, "--enforce-vulnerabilities=true"}

				args = append(args, "--server-url", fixture.in.ServerURL, "--repository", fixture.in.Repository)
				if validateOnly {
					args = append(args, "--validate-only")
				} else {
					args = append(args, "--auth-file", fixture.in.AuthFile)
				}

				err = rootcli.New(rootcli.BuildInfo{Version: "test"}).Run(t.Context(), args)
				require.ErrorIs(t, err, errs.ErrValidation)
				require.Zero(t, fixture.writes.Load())
				require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, "release-images.json"))
				report, err := os.ReadFile(filepath.Join(fixture.in.OutputDir, "trivy-results-app-amd64.json"))
				require.NoError(t, err)
				require.Contains(t, string(report), "CVE-H")
			})
		}
	}
}

func TestBuildOnlyAdmitsAndScansEveryLayoutWithoutPublication(t *testing.T) {
	for _, mode := range []string{"valid", "blocked", "missing architecture"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newReleaseImagesPublishFixture(t)
			fixture.in.ValidateOnly = true

			fixture.in.AuthFile = ""
			if mode == "blocked" {
				fixture.in.Gate = func(context.Context, string, string, string) error { return errors.New("blocking findings") }
			}

			if mode == "missing architecture" {
				require.NoError(t, os.RemoveAll(fixture.in.LayoutSources["arm64"]))
			}

			err := appcontainer.PublishReleaseImages(t.Context(), ociregistry.NewAnonymous(), nil, io.Discard, fixture.in)
			if mode == "valid" {
				require.NoError(t, err)
				require.Len(t, *fixture.gated, 3)
			} else {
				require.Error(t, err)
			}

			require.Zero(t, fixture.writes.Load())
			require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, "release-images.json"))
		})
	}
}

func TestDigestOnlyConflictsStopBeforeScansAndRegistryWrites(t *testing.T) {
	for _, mode := range []string{"validate-only", "prepublication-sboms", "multiple architectures"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newReleaseImagesPublishFixture(t)

			fixture.in.DigestOnly = true
			if mode != "multiple architectures" {
				fixture.in.Plan.Images[0].Archs = "amd64"
				delete(fixture.in.LayoutSources, "arm64")
			}

			fixture.in.ValidateOnly = mode == "validate-only"
			fixture.in.PrepublicationSBOMs = mode == "prepublication-sboms"
			require.ErrorIs(t, fixture.publish(t), errs.ErrUsage)
			require.Zero(t, fixture.writes.Load())
			require.Empty(t, *fixture.gated)
			require.NoDirExists(t, fixture.in.OutputDir)
		})
	}
}

// releaseImagesPublishFixture stages what the build jobs leave for the
// publish job: app for amd64 and arm64, worker for amd64, in each native
// job's own root apart from the job's working directory.
func newReleaseImagesPublishFixture(t *testing.T) releaseImagesPublishFixture {
	t.Helper()
	t.Chdir(t.TempDir())

	var writes atomic.Int32

	handler := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writes.Add(1)
		}

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	host := strings.TrimPrefix(server.URL, "http://")
	roots := t.TempDir()
	sources := map[string]string{"amd64": filepath.Join(roots, "layouts-amd64"), "arm64": filepath.Join(roots, "layouts-arm64")}
	auth := filepath.Join(t.TempDir(), "auth.json")
	require.NoError(t, os.WriteFile(auth, []byte(`{"auths":{}}`), 0o600))

	plan := pipeline.ReleaseImagesPlan{Images: []pipeline.ReleaseImage{
		{Name: "app", ImageRepository: host + "/org/app", CandidateTag: "staging-v1.2.3", FinalTagName: "v1.2.3", Archs: "amd64\narm64", Scan: true},
		{Name: "worker", ImageRepository: host + "/org/worker", CandidateTag: "staging-v1.2.3", FinalTagName: "v1.2.3", Archs: "amd64", Scan: true},
	}}

	digests := map[string]string{}

	for _, image := range plan.Images {
		for arch := range strings.FieldsSeq(image.Archs) {
			dir := filepath.Join(sources[arch], image.Name+"-arch-"+arch)
			tag := image.ImageRepository + ":staging-v1.2.3-" + arch
			_, staged := stagedLayout(t, t.Context(), filepath.Join(dir, "layout"), tag, arch)
			digest, err := staged.Digest()
			require.NoError(t, err)

			body, err := json.Marshal(appcontainer.SignerImageArchMetadata{Arch: arch, Tag: tag, Digest: digest.String(), Ref: image.ImageRepository + "@" + digest.String()})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, image.Name+"-"+arch+".json"), body, 0o600))

			digests[image.Name+"-"+arch] = digest.String()
		}
	}

	gated := []string{}

	return releaseImagesPublishFixture{
		in: appcontainer.PublishReleaseImagesInput{
			Plan: plan, LayoutSources: sources, OutputDir: filepath.Join(t.TempDir(), "images"), AuthFile: auth,
			ReleaseTag: "v1.2.3", ReleaseSHA: strings.Repeat("b", 40), ServerURL: server.URL, Repository: "org/app", RetryAttempts: 1,
			Trivy: &fakeImageEvidenceTrivy{},
			Gate: func(_ context.Context, _, platform, _ string) error {
				gated = append(gated, platform)

				return nil
			},
		},
		writes: &writes,
		gated:  &gated,
		digest: digests,
	}
}

func (f releaseImagesPublishFixture) publish(t *testing.T) error {
	t.Helper()

	return appcontainer.PublishReleaseImages(t.Context(), ociregistry.WithAuthFile(f.in.AuthFile), nil, io.Discard, f.in)
}

func TestDigestOnlyPublicationRetainsNativeBytesWithoutTags(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		t.Run(strconv.FormatBool(refusal), func(t *testing.T) {
			fixture := newReleaseImagesPublishFixture(t)
			fixture.in.DigestOnly = true
			fixture.in.Plan.Images[0].Archs = "amd64"
			delete(fixture.in.LayoutSources, "arm64")

			if refusal {
				fixture.in.Gate = func(_ context.Context, _, _, _ string) error { return errors.New("scan refused") }
				require.ErrorContains(t, fixture.publish(t), "scan refused")
				require.Zero(t, fixture.writes.Load())

				return
			}

			require.NoError(t, fixture.publish(t))

			for _, image := range fixture.in.Plan.Images {
				body, err := os.ReadFile(filepath.Join(fixture.in.OutputDir, image.Name+"-image.json"))
				require.NoError(t, err)

				var record appcontainer.ImageLayoutRecord
				require.NoError(t, json.Unmarshal(body, &record))
				require.Equal(t, fixture.digest[image.Name+"-amd64"], record.Digest)
				require.Equal(t, image.ImageRepository, record.ImageRef)
				require.Equal(t, "linux/amd64", record.Platform)
				require.Equal(t, fixture.in.ReleaseSHA, record.SourceSHA)
				digest, err := crane.Digest(record.ImageRef + "@" + record.Digest)
				require.NoError(t, err)
				require.Equal(t, record.Digest, digest)

				tags, err := crane.ListTags(image.ImageRepository)
				require.NoError(t, err)
				require.Empty(t, tags)
				require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, "index-"+image.Name+".json"))
			}

			require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, appcontainer.ReleaseImagesLedgerName))
		})
	}
}

func TestDigestOnlyPublicationRechecksAllScannedLayoutsBeforeUpload(t *testing.T) {
	fixture := newReleaseImagesPublishFixture(t)
	fixture.in.DigestOnly = true
	fixture.in.Plan.Images[0].Archs = "amd64"
	delete(fixture.in.LayoutSources, "arm64")

	calls := 0
	fixture.in.Gate = func(_ context.Context, _, _, _ string) error {
		calls++
		if calls == 2 {
			return os.WriteFile(filepath.Join(fixture.in.LayoutSources["amd64"], "app-arch-amd64/layout/forge-ci-image.json"), []byte(`{}`), 0o600)
		}

		return nil
	}
	require.Error(t, fixture.publish(t))
	require.Equal(t, 2, calls)
	require.Zero(t, fixture.writes.Load(), "late mutation must stop the first upload")
	require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, "app-image.json"))
}

// Every planned image is scanned, gated and pushed, and the one ledger the
// job writes records each of them by the digest of the index it pushed.
func TestPublishReleaseImagesRecordsEveryImageInOneLedger(t *testing.T) {
	fixture := newReleaseImagesPublishFixture(t)

	require.NoError(t, fixture.publish(t))
	require.Equal(t, []string{"linux/amd64", "linux/arm64", "linux/amd64"}, *fixture.gated)

	for _, name := range []string{"trivy-results-app-amd64.json", "trivy-results-app-arm64.json", "trivy-results-worker-amd64.json", "index-app.json", "index-worker.json"} {
		require.FileExists(t, filepath.Join(fixture.in.OutputDir, name))
	}

	body, err := os.ReadFile(filepath.Join(fixture.in.OutputDir, appcontainer.ReleaseImagesLedgerName))
	require.NoError(t, err)
	entries, err := imageledger.Parse(body)
	require.NoError(t, err)
	require.Len(t, entries, 2)

	for i, image := range fixture.in.Plan.Images {
		entry := entries[i]
		pushed, err := ociregistry.NewAnonymous().ResolveDigest(t.Context(), image.ImageRepository+":staging-v1.2.3")
		require.NoError(t, err)
		require.Equal(t, image.Name, entry.Role)
		require.Equal(t, imageledger.ImageKindRelease, entry.ImageKind)
		require.Equal(t, pushed, entry.Digest)
		require.Equal(t, image.ImageRepository+"@"+pushed, entry.Ref)
		require.Equal(t, image.ImageRepository+":v1.2.3", entry.FinalTag)
		require.Equal(t, image.ImageRepository+":staging-v1.2.3", entry.CandidateTag)
		require.Empty(t, entry.SBOMSHA256, "ordinary native publication leaves SBOM generation to signing")
		require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, image.Name+"-1.2.3-bbbbbbb-analyzed-container-index-sbom.cyclonedx.json"))
	}

	// The job's working directory keeps nothing of the run.
	left, err := os.ReadDir(".")
	require.NoError(t, err)
	require.Empty(t, left)
}

// A bootstrap pool of one architecture: a custom policy naming it alone
// publishes from its one layout source, with index evidence, an index of that
// architecture, which the kaniko job image admission then accepts.
func TestPublishReleaseImagesPublishesACustomPlanOfOneArchitecture(t *testing.T) {
	fixture := newReleaseImagesPublishFixture(t)
	repository, sha := fixture.in.Plan.Images[1].ImageRepository, fixture.in.ReleaseSHA

	custom, err := pipeline.PlanCustomImages(pipeline.CustomImagesInput{
		Kind: "kaniko-job", Repository: repository, SourceSHA: sha, CheckedOutSHA: sha, RecipeSHA: sha, Architectures: []string{"arm64"},
	})
	require.NoError(t, err)

	image := custom.Plan.Images[0]
	// The fixture's layouts carry the revision label alone; the recipe label
	// requirement is per layout and the same for any architecture.
	custom.Plan.Images[0].RequiredLabels = ""

	root := filepath.Join(t.TempDir(), "layouts-arm64")
	directory := filepath.Join(root, image.Name+"-arch-arm64")
	tag := repository + ":" + image.CandidateTag + "-arm64"
	_, staged := stagedLayout(t, t.Context(), filepath.Join(directory, "layout"), tag, "arm64")
	digest, err := staged.Digest()
	require.NoError(t, err)

	body, err := json.Marshal(appcontainer.SignerImageArchMetadata{Arch: "arm64", Tag: tag, Digest: digest.String(), Ref: repository + "@" + digest.String()})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(directory, image.Name+"-arm64.json"), body, 0o600))

	fixture.in.Plan, fixture.in.ReleaseTag = custom.Plan, image.FinalTagName
	fixture.in.LayoutSources = map[string]string{"arm64": root}
	fixture.in.PrepublicationSBOMs = true
	fixture.in.Syft = &fakeImageEvidenceSyft{jsonBody: `{"bomFormat":"CycloneDX","specVersion":"1.6","version":1}`}
	require.NoError(t, fixture.publish(t))
	require.Equal(t, []string{"linux/arm64"}, *fixture.gated)

	body, err = os.ReadFile(filepath.Join(fixture.in.OutputDir, appcontainer.ReleaseImagesLedgerName))
	require.NoError(t, err)
	entries, err := imageledger.Parse(body)
	require.NoError(t, err)
	require.Len(t, entries, 1)

	body, err = crane.Manifest(entries[0].Ref)
	require.NoError(t, err)

	var index struct {
		Manifests []struct {
			Digest   string            `json:"digest"`
			Platform map[string]string `json:"platform"`
		} `json:"manifests"`
	}
	require.NoError(t, json.Unmarshal(body, &index))
	require.Len(t, index.Manifests, 1)
	require.Equal(t, digest.String(), index.Manifests[0].Digest)
	require.Equal(t, "arm64", index.Manifests[0].Platform["architecture"])

	for arch, admitted := range map[string]bool{"arm64": true, "amd64": false} {
		_, err = appcontainer.UsableImageDigest(t.Context(), ociregistry.NewAnonymous(), nil, appcontainer.UsableImageDigestInput{Ref: entries[0].Ref, Arch: arch})
		require.Equal(t, admitted, err == nil, "%s: %v", arch, err)
	}
}

// The gate decides before the first upload: a blocked layout publishes
// nothing and leaves no ledger.
func TestPublishReleaseImagesGatesBeforeAnyUpload(t *testing.T) {
	fixture := newReleaseImagesPublishFixture(t)
	gated := []string{}
	// Only the last image fails its gate; the ones before it pass theirs and
	// must not be pushed either.
	fixture.in.Gate = func(_ context.Context, layout, _, _ string) error {
		gated = append(gated, filepath.Base(filepath.Dir(layout)))
		if strings.HasPrefix(filepath.Base(filepath.Dir(layout)), "worker-") {
			return errs.ErrValidation
		}

		return nil
	}

	require.ErrorIs(t, fixture.publish(t), errs.ErrValidation)
	require.Equal(t, []string{"app-arch-amd64", "app-arch-arm64", "worker-arch-amd64"}, gated)
	require.Zero(t, fixture.writes.Load())
	require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, appcontainer.ReleaseImagesLedgerName))
}

func TestPublishReleaseImagesRetainsScanReportsWhenGateFails(t *testing.T) {
	fixture := newReleaseImagesPublishFixture(t)
	scanner := &fakeImageEvidenceTrivy{jsonBody: `{"Results":[{"Target":"alpine","Vulnerabilities":[{"VulnerabilityID":"CVE-2026-1234","PkgName":"openssl","InstalledVersion":"1.0","FixedVersion":"1.1","Severity":"CRITICAL"}]}]}`}
	fixture.in.Trivy = scanner
	fixture.in.Gate = func(_ context.Context, _, _, _ string) error {
		return errs.ErrValidation
	}

	require.ErrorIs(t, fixture.publish(t), errs.ErrValidation)
	require.Zero(t, fixture.writes.Load())
	require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, appcontainer.ReleaseImagesLedgerName))
	require.Len(t, scanner.calls, 2, "both architectures are scanned once, with no report rescan")

	for _, arch := range []string{"amd64", "arm64"} {
		for _, name := range []string{
			"trivy-results-app-" + arch + ".json",
			"trivy-results-app-" + arch + ".sarif",
			"gl-container-scanning-app-" + arch + ".json",
		} {
			body, err := os.ReadFile(filepath.Join(fixture.in.OutputDir, name))
			require.NoError(t, err)
			require.True(t, json.Valid(body), name)
			require.Contains(t, string(body), "CVE-2026-1234", name)

			if !strings.HasPrefix(name, "trivy-results") || strings.HasSuffix(name, ".sarif") {
				require.Contains(t, string(body), fixture.in.Plan.Images[0].ImageRepository+":staging-v1.2.3-"+arch, name)
			}
		}
	}
}

// Each image is gated at the threshold its plan records, not one shared
// across the release.
func TestPublishReleaseImagesGatesEachImageAtItsPlannedThreshold(t *testing.T) {
	fixture := newReleaseImagesPublishFixture(t)
	fixture.in.Plan.Images[0].ScanSeverity = "HIGH"
	fixture.in.Plan.Images[1].ScanSeverity = "CRITICAL"
	gated := map[string]string{}
	fixture.in.Gate = func(_ context.Context, layout, _, severity string) error {
		gated[filepath.Base(filepath.Dir(layout))] = severity

		return nil
	}

	require.NoError(t, fixture.publish(t))
	require.Equal(t, map[string]string{
		"app-arch-amd64": "HIGH", "app-arch-arm64": "HIGH",
		"worker-arch-amd64": "CRITICAL",
	}, gated)
}

// The layouts come from jobs that ran consumer code. Anything but the planned
// layouts is refused before a scan or an upload: a ledger planted to be
// appended to, an extra file, a link, a missing layout.
func TestPublishReleaseImagesAdmitsOnlyThePlannedLayouts(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, sources map[string]string){
		"pre-seeded ledger": func(t *testing.T, sources map[string]string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Join(sources["amd64"], "app-ledger"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(sources["amd64"], "app-ledger", "release-images.json"), []byte(`{"version":1,"images":[]}`), 0o600))
		},
		"file inside a layout directory": func(t *testing.T, sources map[string]string) {
			t.Helper()
			require.NoError(t, os.WriteFile(filepath.Join(sources["amd64"], "app-arch-amd64", "release-images.json"), nil, 0o600))
		},
		"linked layout directory": func(t *testing.T, sources map[string]string) {
			t.Helper()
			moved := filepath.Join(t.TempDir(), "elsewhere")
			require.NoError(t, os.Rename(filepath.Join(sources["amd64"], "worker-arch-amd64"), moved))
			require.NoError(t, os.Symlink(moved, filepath.Join(sources["amd64"], "worker-arch-amd64")))
		},
		"linked metadata file": func(t *testing.T, sources map[string]string) {
			t.Helper()

			file := filepath.Join(sources["arm64"], "app-arch-arm64", "app-arm64.json")
			moved := filepath.Join(t.TempDir(), "app-arm64.json")
			require.NoError(t, os.Rename(file, moved))
			require.NoError(t, os.Symlink(moved, file))
		},
		"missing layout": func(t *testing.T, sources map[string]string) {
			t.Helper()
			require.NoError(t, os.RemoveAll(filepath.Join(sources["arm64"], "app-arch-arm64")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newReleaseImagesPublishFixture(t)
			plant(t, fixture.in.LayoutSources)

			require.ErrorIs(t, fixture.publish(t), errs.ErrValidation)
			require.Empty(t, *fixture.gated)
			require.Zero(t, fixture.writes.Load())
			require.NoDirExists(t, fixture.in.OutputDir)
		})
	}
}

func TestPublishReleaseImagesPinsOriginalInventoriesAndIndexBOM(t *testing.T) {
	fixture := newReleaseImagesPublishFixture(t)
	// Nano-shaped final declarations; bases go through the base-images
	// lifecycle and are refused here.
	fixture.in.Plan.Images[1].Flavor = "core"
	fixture.in.PrepublicationSBOMs = true
	syft := &fakeImageEvidenceSyft{jsonBody: "{\n  \"bomFormat\":\"CycloneDX\",\"specVersion\":\"1.6\",\"version\":1\n}\n"}
	fixture.in.Syft = syft
	originals := map[string][]byte{}

	require.NoError(t, filepath.WalkDir(filepath.Dir(fixture.in.LayoutSources["amd64"]), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !entry.IsDir() {
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}

			originals[path] = body
		}

		return nil
	}))
	fixture.in.Gate = func(_ context.Context, _, _, _ string) error {
		require.Zero(t, fixture.writes.Load(), "all inventories and gates precede the first upload")

		return nil
	}
	require.NoError(t, fixture.publish(t))
	require.Len(t, syft.targets, 3)

	for path, want := range originals {
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, want, got, path)
	}
	// Exercise the actual native collector, not a test-only basename mapping.
	require.NoError(t, os.Mkdir("dist", 0o700))
	output, err := collectNativeImageEvidence(t, fixture.in.OutputDir)
	require.NoError(t, err, "%s", output)
	body, err := os.ReadFile("dist/" + appcontainer.ReleaseImagesLedgerName)
	require.NoError(t, err)
	entries, err := imageledger.Parse(body)
	require.NoError(t, err)
	require.Equal(t, "dist/app-1.2.3-bbbbbbb-analyzed-container-index-sbom.cyclonedx.json", entries[0].SBOM)
	require.Equal(t, "dist/core-1.2.3-bbbbbbb-analyzed-container-index-sbom.cyclonedx.json", entries[1].SBOM)

	for _, entry := range entries {
		body, err := os.ReadFile(entry.SBOM)
		require.NoError(t, err)
		require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(body)), entry.SBOMSHA256)
	}

	inventory, err := os.ReadFile(filepath.Join(fixture.in.OutputDir, "core-1.2.3-bbbbbbb-analyzed-container-linux-amd64-sbom.cyclonedx.json"))
	require.NoError(t, err)
	index, err := os.ReadFile(filepath.Join(fixture.in.OutputDir, "index-worker.json"))
	require.NoError(t, err)
	wantBOM, err := domainsbom.ComposeIndexBOM(entries[1].Ref, index, []domainsbom.IndexBOMPart{{
		Platform: "linux/amd64", ImageRef: fixture.in.Plan.Images[1].ImageRepository + "@" + fixture.digest["worker-amd64"],
		Name: "core-1.2.3-bbbbbbb-analyzed-container-linux-amd64-sbom.cyclonedx.json", SHA256: fmt.Sprintf("%x", sha256.Sum256(inventory)), Document: inventory,
	}})
	require.NoError(t, err)
	gotBOM, err := os.ReadFile(filepath.Join(fixture.in.OutputDir, "core-1.2.3-bbbbbbb-analyzed-container-index-sbom.cyclonedx.json"))
	require.NoError(t, err)
	require.Equal(t, wantBOM, gotBOM)
	// The signer reads the literal canonical ledger paths, verifies pins and
	// attests those exact bytes. A rescan would fail this test.
	appIndex, err := os.ReadFile(filepath.Join(fixture.in.OutputDir, "index-app.json"))
	require.NoError(t, err)

	served := map[string][]byte{entries[0].Ref: appIndex, entries[1].Ref: index}

	for _, entry := range entries {
		signer, signerSyft := &recordingImageSigner{}, &fakeLedgerSyft{}
		resolver := indexLedgerResolver{fakeLedgerResolver{entry.CandidateTag: entry.Digest}, served}
		want, err := os.ReadFile(entry.SBOM)
		require.NoError(t, err)
		require.NoError(t, appcontainer.SignLedgerImages(t.Context(), signer, signerSyft,
			resolver, io.Discard, io.Discard, appcontainer.SignLedgerImagesInput{
				Entries: []imageledger.Entry{entry}, ReleaseTag: fixture.in.ReleaseTag,
				PredicateEnvelopePath: writeBaseEnvelope(t), Method: domainrelease.SignMethodKMS, KeyRef: "inert-key-reference",
				ExpectedImageRepository: strings.Split(entry.Ref, "@")[0],
			}))
		require.Empty(t, signerSyft.targets)
		// The index SBOM on the index, each platform inventory the publisher
		// wrote on its own child digest, then provenance.
		_, inventories, index, err := domainsbom.IndexBOMInventories(want)
		require.NoError(t, err)
		require.True(t, index)
		require.Len(t, signer.attests, 2+len(inventories))
		require.Equal(t, entry.SBOM, signer.attests[0].input.PredicatePath)
		require.Equal(t, want, signer.attests[0].predicate)

		for position, inventory := range inventories {
			original, err := os.ReadFile(filepath.Join("dist", inventory.Name))
			require.NoError(t, err)
			require.Equal(t, inventory.ImageRef, signer.attests[1+position].input.ImageRef)
			require.Equal(t, original, signer.attests[1+position].predicate)
		}
		// A collector/staging mutation at the canonical path must not silently
		// regenerate or attest a different inventory.
		require.NoError(t, os.WriteFile(entry.SBOM, append(append([]byte{}, want...), '\n'), 0o600))

		rejected := &recordingImageSigner{}
		err = appcontainer.SignLedgerImages(t.Context(), rejected, signerSyft,
			resolver, io.Discard, io.Discard, appcontainer.SignLedgerImagesInput{
				Entries: []imageledger.Entry{entry}, ReleaseTag: fixture.in.ReleaseTag,
				PredicateEnvelopePath: writeBaseEnvelope(t), Method: domainrelease.SignMethodKMS, KeyRef: "inert-key-reference",
				ExpectedImageRepository: strings.Split(entry.Ref, "@")[0],
			})
		require.ErrorContains(t, err, "does not match sbom_sha256")
		require.Empty(t, rejected.signs)
		require.Empty(t, rejected.attests)
		require.Empty(t, signerSyft.targets)
		require.NoError(t, os.WriteFile(entry.SBOM, want, 0o600))
	}
}

func collectNativeImageEvidence(t *testing.T, images string) ([]byte, error) {
	t.Helper()

	_, source, _, ok := runtime.Caller(0)
	require.True(t, ok)

	script := filepath.Join(filepath.Dir(source), "../../../.gitlab/bin/release.sh")
	command := exec.CommandContext(t.Context(), "bash", "-c", `set -euo pipefail; source "$1"; DIST_DIR=dist rc_collect_release_images "$2"`, "collector", script, images)

	return command.CombinedOutput()
}

// The only inert part is the file signer. Production publisher, collector,
// shell SBOM enumeration, admission, bundle completion, finalization and exact
// publication selection all participate in this journey. The image SBOMs end
// up in the release's one SBOM bundle, beside the build's SBOM when it has
// one, and none is a release file of its own.
func TestNativeImageSBOMsJoinTheSBOMBundleJourney(t *testing.T) {
	for _, defect := range []string{"", "no build SBOM", "missing index", "changed index", "missing platform", "changed platform", "extra publisher SBOM", "missing pin", "unregistered platform", "bundle not the checksummed one", "signature already written"} {
		t.Run(defect, func(t *testing.T) {
			fixture := newReleaseImagesPublishFixture(t)
			fixture.in.Plan.Images[0].Archs = "amd64"
			require.NoError(t, os.RemoveAll(fixture.in.LayoutSources["arm64"]))
			fixture.in.PrepublicationSBOMs = true
			fixture.in.Syft = &fakeImageEvidenceSyft{}
			require.NoError(t, fixture.publish(t))
			require.NoError(t, os.Mkdir("dist", 0o700))
			require.NoError(t, os.WriteFile("dist/app.tar.gz", []byte("archive"), 0o600))
			require.NoError(t, os.WriteFile("dist/app.cdx.json", []byte(`{"bomFormat":"CycloneDX"}`), 0o600))

			declared := apprelease.DeclareReleaseFilesInput{
				ProjectName: "app", Version: "v1.2.3",
				Assets: []string{"dist/app.tar.gz"}, SBOMs: []string{"dist/app.cdx.json"},
			}
			if defect == "no build SBOM" {
				declared.SBOMs = nil
			}

			before, err := apprelease.DeclareReleaseFiles(declared)
			require.NoError(t, err)
			// A consumer's pre-existing inventory must never become public.
			require.NoError(t, os.WriteFile("dist/consumer-1.2.3-bbbbbbb-analyzed-container-linux-amd64-sbom.cyclonedx.json", []byte("{}"), 0o600))

			output, err := collectNativeImageEvidence(t, fixture.in.OutputDir)
			require.NoError(t, err, "%s", output)

			imageSBOMs := []string{"app-1.2.3-bbbbbbb-analyzed-container-index-sbom.cyclonedx.json", "app-1.2.3-bbbbbbb-analyzed-container-linux-amd64-sbom.cyclonedx.json", "worker-1.2.3-bbbbbbb-analyzed-container-index-sbom.cyclonedx.json", "worker-1.2.3-bbbbbbb-analyzed-container-linux-amd64-sbom.cyclonedx.json"}
			want := map[string][]byte{}

			for _, name := range imageSBOMs {
				want[name], err = os.ReadFile("dist/" + name)
				require.NoError(t, err)
			}

			if defect != "no build SBOM" {
				want["app.cdx.json"] = []byte(`{"bomFormat":"CycloneDX"}`)
			}

			switch defect {
			case "missing index":
				require.NoError(t, os.Remove("dist/app-1.2.3-bbbbbbb-analyzed-container-index-sbom.cyclonedx.json"))
			case "changed index":
				require.NoError(t, os.WriteFile("dist/app-1.2.3-bbbbbbb-analyzed-container-index-sbom.cyclonedx.json", []byte("{}"), 0o600))
			case "missing platform":
				require.NoError(t, os.Remove("dist/app-1.2.3-bbbbbbb-analyzed-container-linux-amd64-sbom.cyclonedx.json"))
			case "changed platform":
				require.NoError(t, os.WriteFile("dist/app-1.2.3-bbbbbbb-analyzed-container-linux-amd64-sbom.cyclonedx.json", []byte("{}"), 0o600))
			case "extra publisher SBOM":
				require.NoError(t, os.WriteFile(filepath.Join(fixture.in.OutputDir, "unplanned-1.2.3-bbbbbbb-analyzed-container-linux-amd64-sbom.cyclonedx.json"), []byte("{}"), 0o600))
				require.NoError(t, os.WriteFile("dist/unplanned-1.2.3-bbbbbbb-analyzed-container-linux-amd64-sbom.cyclonedx.json", []byte("{}"), 0o600))
			case "missing pin":
				body, err := os.ReadFile("dist/release-images.json")
				require.NoError(t, err)
				entries, err := imageledger.Parse(body)
				require.NoError(t, err)

				entries[0].SBOMSHA256 = ""
				body, err = imageledger.Marshal(entries)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile("dist/release-images.json", body, 0o600))
			case "unregistered platform":
				require.NoError(t, os.Remove(filepath.Join(fixture.in.OutputDir, "app-1.2.3-bbbbbbb-analyzed-container-linux-amd64-sbom.cyclonedx.json")))
			case "bundle not the checksummed one":
				// A hand-off whose bundle and checksums line disagree is refused,
				// not repaired by the line this step writes.
				require.NoError(t, os.WriteFile("dist/other.json", []byte("{}"), 0o600))
				writeTestSBOMBundle(t, "dist/app-1.2.3-sboms.tar.gz", map[string][]byte{"other.json": []byte("{}")})
			case "signature already written":
				require.NoError(t, os.WriteFile("dist/app-1.2.3-sboms.tar.gz.sig", []byte("early"), 0o600))
			}

			originalManifest, err := os.ReadFile("dist/release-files.json")
			require.NoError(t, err)
			originalChecksums, err := os.ReadFile("dist/checksums.sha256")
			require.NoError(t, err)

			var originalBundle []byte
			if defect != "no build SBOM" {
				originalBundle, err = os.ReadFile("dist/app-1.2.3-sboms.tar.gz")
				require.NoError(t, err)
			}

			args := nativeImageManifestArguments(t, fixture.in.OutputDir)
			command := rootcli.New(rootcli.BuildInfo{Version: "dev"})

			err = command.Run(t.Context(), append([]string{"forge-ci", "--provider", "gitlab"}, args...))
			if defect != "" && defect != "no build SBOM" {
				require.Error(t, err)

				// A refused hand-off keeps its manifest, checksums and bundle.
				for path, original := range map[string][]byte{"dist/release-files.json": originalManifest, "dist/checksums.sha256": originalChecksums, "dist/app-1.2.3-sboms.tar.gz": originalBundle} {
					got, readErr := os.ReadFile(path)
					require.NoError(t, readErr)
					require.Equal(t, original, got, path)
				}

				return
			}

			require.NoError(t, err)
			body, err := os.ReadFile("dist/release-files.json")
			require.NoError(t, err)

			var after apprelease.FileManifest
			require.NoError(t, json.Unmarshal(body, &after))
			require.Equal(t, before.Checksums, after.Checksums)
			require.Empty(t, after.Evidence, "an image SBOM is no release file of its own")
			require.Equal(t, []apprelease.FileEntry{{Path: "dist/app-1.2.3-sboms.tar.gz", Name: "app-1.2.3-sboms.tar.gz", Source: "sbom_bundle"}}, after.SBOMs)

			if defect == "no build SBOM" {
				require.Len(t, after.Assets, len(before.Assets)+1, "the bundle joins a hand-off that had none")
			} else {
				require.Equal(t, before.Assets, after.Assets)
			}

			// The bundle holds the build SBOM and exactly the admitted image
			// SBOMs, unchanged, in name order.
			members, err := archive.ReadTarGzipFiles("dist/app-1.2.3-sboms.tar.gz", 1<<20)
			require.NoError(t, err)

			got := map[string][]byte{}
			names := make([]string, 0, len(members))

			for _, member := range members {
				got[member.Name] = member.Body
				names = append(names, member.Name)
			}

			require.Equal(t, want, got)
			require.True(t, slices.IsSorted(names), "bundle members are in name order: %v", names)

			// The checksums file lists the bundle that is in dist now, once,
			// and the archive's own line is untouched.
			bundle, err := os.ReadFile("dist/app-1.2.3-sboms.tar.gz")
			require.NoError(t, err)
			checksums, err := os.ReadFile("dist/checksums.sha256")
			require.NoError(t, err)
			require.Equal(t, 1, strings.Count(string(checksums), "  app-1.2.3-sboms.tar.gz\n"))
			require.Contains(t, string(checksums), fmt.Sprintf("%x  app-1.2.3-sboms.tar.gz\n", sha256.Sum256(bundle)))
			require.Contains(t, string(checksums), fmt.Sprintf("%x  app.tar.gz\n", sha256.Sum256([]byte("archive"))))
			require.NoError(t, apprelease.ValidateReleaseChecksums(apprelease.ValidateReleaseChecksumsInput{}))

			// The signing stage then signs the release files, the bundle among
			// them; no image SBOM is signed or published beside it.
			for _, name := range []string{"slsa-provenance.intoto.json", "slsa-provenance.intoto.json.bundle", "checksums.sha256.bundle", "app.tar.gz.bundle", "app-1.2.3-sboms.tar.gz.bundle"} {
				require.NoError(t, os.WriteFile("dist/"+name, []byte("inert"), 0o600))
			}

			final, err := apprelease.WriteReleaseFileManifest(apprelease.WriteReleaseFileManifestInput{})
			require.NoError(t, err)
			require.Len(t, final.Provenance, 1)

			public, err := apprelease.PublishableReleaseFiles(apprelease.FilesInput{})
			require.NoError(t, err)
			require.ElementsMatch(t, []string{
				"dist/app.tar.gz", "dist/app.tar.gz.bundle",
				"dist/app-1.2.3-sboms.tar.gz", "dist/app-1.2.3-sboms.tar.gz.bundle",
				"dist/checksums.sha256", "dist/checksums.sha256.bundle",
				"dist/slsa-provenance.intoto.json", "dist/slsa-provenance.intoto.json.bundle",
			}, public)
		})
	}
}

func writeTestSBOMBundle(t *testing.T, path string, members map[string][]byte) {
	t.Helper()

	var buffer bytes.Buffer

	writer := archive.NewTarGzipWriter(&buffer)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		require.NoError(t, writer.AddBytes(name, members[name]))
	}

	require.NoError(t, writer.Close())
	require.NoError(t, os.WriteFile(path, buffer.Bytes(), 0o600))
}

func nativeImageManifestArguments(t *testing.T, images string) []string {
	t.Helper()

	_, source, _, ok := runtime.Caller(0)
	require.True(t, ok)

	script := filepath.Join(filepath.Dir(source), "../../../.gitlab/bin/release.sh")
	command := exec.CommandContext(t.Context(), "bash", "-c", `set -euo pipefail
source "$1"
rc_engine() { printf '%s\0' "$@"; }
DIST_DIR=dist RELEASE_FILES_MANIFEST=dist/release-files.json CI_PROJECT_PATH=org/app RELEASE_TAG=v1.2.3 rc_bundle_release_image_sboms "$2"`, "manifest", script, images)
	output, err := command.Output()
	require.NoError(t, err)

	args := strings.Split(strings.TrimSuffix(string(output), "\x00"), "\x00")
	require.Equal(t, []string{"release", "files", "manifest", "--unsigned", "--manifest", "dist/release-files.json", "--dist-dir", "dist", "--release-images-ledger", "dist/release-images.json", "--repository", "org/app", "--version", "v1.2.3"}, args[:14])

	for i := 14; i < len(args); i += 2 {
		require.Equal(t, "--image-sbom", args[i])
	}

	return args
}

func TestNativeImageCollectorAdmitsCompleteFlatDistMappingBeforeCopy(t *testing.T) {
	for _, defect := range []string{"premade root", "linked evidence", "existing destination"} {
		t.Run(defect, func(t *testing.T) {
			t.Chdir(t.TempDir())
			require.NoError(t, os.Mkdir("images", 0o700))
			require.NoError(t, os.Mkdir("dist", 0o700))
			require.NoError(t, os.WriteFile("images/a.json", []byte("{}\n"), 0o600))

			switch defect {
			case "premade root":
				require.NoError(t, os.Mkdir("images/premade-sboms", 0o700))
			case "linked evidence":
				require.NoError(t, os.Symlink("a.json", "images/z.json"))
			case "existing destination":
				require.NoError(t, os.WriteFile("images/z.json", []byte("{}\n"), 0o600))
				require.NoError(t, os.WriteFile("dist/z.json", []byte("reserved\n"), 0o600))
			}

			_, err := collectNativeImageEvidence(t, "images")
			require.Error(t, err)
			require.NoFileExists(t, "dist/a.json", "a later rejected entry must stop the complete fan-in")
		})
	}
}

func TestPublishReleaseImagesEvidenceFailuresPrecedeAllUploads(t *testing.T) {
	for _, defect := range []string{"base without evidence", "base with evidence", "SBOM collision", "inventory missing", "wrong destination", "wrong architecture"} {
		t.Run(defect, func(t *testing.T) {
			fixture := newReleaseImagesPublishFixture(t)
			fixture.in.PrepublicationSBOMs = true
			fixture.in.Syft = &fakeImageEvidenceSyft{}

			switch defect {
			case "base without evidence":
				fixture.in.PrepublicationSBOMs = false

				fallthrough
			case "base with evidence":
				fixture.in.Plan.Images[1].ImageKind, fixture.in.Plan.Images[1].Flavor = "base", "core"
			case "SBOM collision":
				fixture.in.Plan.Images[0].Flavor, fixture.in.Plan.Images[1].Flavor = "same", "same"
			case "inventory missing":
				fixture.in.Syft = &fakeImageEvidenceSyft{noOutput: true}
			case "wrong destination":
				fixture.in.Plan.Images[1].ImageRepository = "registry.example/other/image"
			case "wrong architecture":
				fixture.in.Plan.Images[1].Archs = "riscv64"
			}

			err := fixture.publish(t)
			require.Error(t, err)

			if strings.HasPrefix(defect, "base ") {
				require.ErrorIs(t, err, errs.ErrInvalidConfig)
				require.ErrorContains(t, err, "base-images lifecycle")
				require.NoDirExists(t, fixture.in.OutputDir)
				require.Empty(t, *fixture.gated)
			}

			require.Zero(t, fixture.writes.Load())
			require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, appcontainer.ReleaseImagesLedgerName))
		})
	}
}
