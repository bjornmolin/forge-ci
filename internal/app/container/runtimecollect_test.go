// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/internal/testutil/fakeoutputsink"
	"github.com/stretchr/testify/require"
)

func writeRuntimeIndexFixture(t *testing.T, root, repository, name, candidate, arch, field, value string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(root, 0o750))

	if field == "arch" {
		arch = value
	}

	architectures := strings.Split(arch, ",")

	descriptors := make([]string, 0, len(architectures))
	for i, a := range architectures {
		descriptors = append(descriptors, `{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:`+strings.Repeat(string(rune('b'+i)), 64)+`","size":100,"platform":{"os":"linux","architecture":"`+a+`"}}`)
	}

	raw := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` + strings.Join(descriptors, ",") + `]}`)
	digest := manifestTestDigest(raw)
	entry := imageledger.Entry{Role: name, ImageKind: imageledger.ImageKindRelease, Ref: repository + "@" + digest, Digest: digest, CandidateTag: candidate, FinalTag: repository + ":final"}

	switch field {
	case "ref":
		entry.Ref = value
	case "digest":
		entry.Digest = value
	case "tag":
		entry.CandidateTag = value
	}

	body, err := json.Marshal([]imageledger.Entry{entry})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "release-images.json"), body, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "index-"+name+".json"), raw, 0o600))
}

type runtimeDownloadFunc func(context.Context, provider.RunArtifactDownload) (provider.RunArtifactInfo, error)

func (f runtimeDownloadFunc) DownloadRunArtifact(ctx context.Context, in provider.RunArtifactDownload) (provider.RunArtifactInfo, error) {
	return f(ctx, in)
}

func runtimeCollectInput(t *testing.T) (string, appcontainer.RuntimePublicationInput) {
	t.Helper()

	workspace := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".engine/bin"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, ".engine/bin/forge-ci-linux-amd64.sha256"), []byte(strings.Repeat("d", 64)+"  bin/forge-ci\n"), 0o600))
	roster := filepath.Join(workspace, "images.json")
	require.NoError(t, os.WriteFile(roster, []byte(`[{"target":"go","name":"runtime-go","archs":["amd64"]}]`), 0o600))

	sha := strings.Repeat("a", 40)

	return workspace, appcontainer.RuntimePublicationInput{
		RosterFile: roster, PlatformMatrix: `[{"platform":"linux/amd64","suffix":"amd64"}]`,
		Namespace: "registry.example/acme", SourceSHA: sha, CheckedOutSHA: sha,
		RunID: "123-1", Ref: "refs/heads/main",
	}
}

func TestRuntimeCollect_BindsCandidateMetadataBeforeSchedulingSmoke(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ name, field, value string }{
		{name: "valid"},
		{"foreign registry", "ref", "registry.other/acme/runtime-go@sha256:" + strings.Repeat("b", 64)},
		{"wrong digest", "digest", "sha256:" + strings.Repeat("c", 64)},
		{"wrong architecture", "arch", "arm64"},
		{"another run", "tag", "registry.example/acme/runtime-go:staging-other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			workspace, in := runtimeCollectInput(t)
			sink := fakeoutputsink.New(t)
			download := runtimeDownloadFunc(func(_ context.Context, request provider.RunArtifactDownload) (provider.RunArtifactInfo, error) {
				require.Equal(t, "runtime-evidence-go", request.Name)
				writeRuntimeIndexFixture(t, request.Dir, in.Namespace+"/runtime-go", "runtime-go", in.Namespace+"/runtime-go:staging-123-1-aaaaaaaaaaaa", "amd64", test.field, test.value)

				return provider.RunArtifactInfo{}, nil
			})

			err := appcontainer.CollectRuntimePublication(t.Context(), download, sink, workspace, in)
			if test.field != "" {
				require.Error(t, err)
				require.Empty(t, sink.Keys())
			} else {
				require.NoError(t, err)
				require.JSONEq(t, `{"include":[{"target":"go","arch":"amd64"}]}`, sink.Single("smoke-matrix"))
				require.JSONEq(t, `{"go":{"amd64":{"target":"go","arch":"amd64","ref":"registry.example/acme/runtime-go@sha256:`+strings.Repeat("b", 64)+`","checksum":"`+strings.Repeat("d", 64)+`"}}}`, sink.Single("smoke-legs"))
			}

			leftovers, err := filepath.Glob(filepath.Join(workspace, ".runtime-metadata-*"))
			require.NoError(t, err)
			require.Empty(t, leftovers)
		})
	}
}

func TestRuntimeCollect_AdmitsAllInputsBeforeDownloads(t *testing.T) {
	t.Parallel()

	for _, test := range []string{"empty", "object", "unknown", "duplicate", "mixed", "invalid", "checksum", "source", "ref"} {
		t.Run(test, func(t *testing.T) {
			t.Parallel()

			workspace, in := runtimeCollectInput(t)

			switch test {
			case "empty":
				in.PlatformMatrix = `[]`
			case "object":
				in.PlatformMatrix = `{}`
			case "unknown":
				in.PlatformMatrix = `[{"platform":"linux/s390x","suffix":"s390x"}]`
			case "duplicate":
				in.PlatformMatrix = `[{"platform":"linux/amd64","suffix":"amd64"},{"platform":"linux/amd64","suffix":"amd64"}]`
			case "mixed":
				in.PlatformMatrix = `[{"platform":"linux/amd64","suffix":"amd64"},{"platform":"linux/armv7","suffix":"armv7"}]`
			case "invalid":
				in.PlatformMatrix = `invalid-json`
			case "checksum":
				require.NoError(t, os.WriteFile(filepath.Join(workspace, ".engine/bin/forge-ci-linux-amd64.sha256"), []byte("invalid"), 0o600))
			case "source":
				in.CheckedOutSHA = strings.Repeat("b", 40)
			case "ref":
				in.Ref = "refs/heads/topic"
			}

			sink := fakeoutputsink.New(t)
			download := runtimeDownloadFunc(func(context.Context, provider.RunArtifactDownload) (provider.RunArtifactInfo, error) {
				t.Error("refused input reached artifact transport")

				return provider.RunArtifactInfo{}, nil
			})
			err := appcontainer.CollectRuntimePublication(t.Context(), download, sink, workspace, in)
			require.Error(t, err)
			require.Empty(t, sink.Keys())
		})
	}
}

func TestRuntimeCollectDownloadFailure_PreservesErrorAndCleansWorkspace(t *testing.T) {
	t.Parallel()

	workspace, in := runtimeCollectInput(t)
	want := errors.New("artifact unavailable")
	sink := fakeoutputsink.New(t)
	download := runtimeDownloadFunc(func(context.Context, provider.RunArtifactDownload) (provider.RunArtifactInfo, error) {
		return provider.RunArtifactInfo{}, want
	})
	err := appcontainer.CollectRuntimePublication(t.Context(), download, sink, workspace, in)
	require.ErrorIs(t, err, want)
	require.Empty(t, sink.Keys())

	leftovers, err := filepath.Glob(filepath.Join(workspace, ".runtime-metadata-*"))
	require.NoError(t, err)
	require.Empty(t, leftovers)
}

func TestRuntimeCollect_NeverEmitsAPartialNativeSet(t *testing.T) {
	t.Parallel()

	workspace, in := runtimeCollectInput(t)
	in.PlatformMatrix = `[{"platform":"linux/amd64","suffix":"amd64"},{"platform":"linux/arm64","suffix":"arm64"}]`
	require.NoError(t, os.WriteFile(in.RosterFile, []byte(`[{"target":"go","name":"runtime-go","archs":["amd64","arm64"]}]`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, ".engine/bin/forge-ci-linux-arm64.sha256"), []byte(strings.Repeat("e", 64)+"  bin/forge-ci\n"), 0o600))
	sink := fakeoutputsink.New(t)

	var calls []string

	download := runtimeDownloadFunc(func(_ context.Context, request provider.RunArtifactDownload) (provider.RunArtifactInfo, error) {
		calls = append(calls, request.Name)
		writeRuntimeIndexFixture(t, request.Dir, in.Namespace+"/runtime-go", "runtime-go", in.Namespace+"/runtime-go:staging-123-1-aaaaaaaaaaaa", "amd64", "", "")

		return provider.RunArtifactInfo{}, nil
	})
	err := appcontainer.CollectRuntimePublication(t.Context(), download, sink, workspace, in)
	require.Error(t, err)
	require.Equal(t, []string{"runtime-evidence-go"}, calls)
	require.Empty(t, sink.Keys())
}

func TestRuntimeCollectCancellationPrecedes_ReadsAndDownloads(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	sink := fakeoutputsink.New(t)
	download := runtimeDownloadFunc(func(context.Context, provider.RunArtifactDownload) (provider.RunArtifactInfo, error) {
		t.Error("cancelled collection reached artifact transport")

		return provider.RunArtifactInfo{}, nil
	})
	err := appcontainer.CollectRuntimePublication(ctx, download, sink, "must-not-be-created", appcontainer.RuntimePublicationInput{RosterFile: "must-not-be-read"})
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, sink.Keys())
}
