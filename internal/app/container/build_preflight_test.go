// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/fakeoutputsink"
)

func TestSharedReleaseLabelsRejectLineBreaksInEveryOptionalField(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"description", "licenses", "vendor", "authors"} {
		key := "org.opencontainers.image." + name
		valid, err := pipeline.ReleaseImageLabels([]string{key + "=value"})
		require.NoError(t, err)
		require.Equal(t, key+"=value", valid)

		for _, control := range []string{"\r", "\n"} {
			t.Run(name+control, func(t *testing.T) {
				t.Parallel()

				flags, err := pipeline.ReleaseImageLabels([]string{key + "=value" + control + "--another-argument"})
				require.ErrorIs(t, err, errs.ErrUsage)
				require.Empty(t, flags)
			})
		}
	}
}

func TestMountBuildSecrets_EmptyLateValueHasNoEffects(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	before := snapshotContainerTree(t, root)

	var log bytes.Buffer

	names := []string{"FIRST", "SECOND"}
	envelope := `{"FIRST":"synthetic","SECOND":""}`
	mounts, remove, err := appcontainer.MountBuildSecrets(root, names, envelope)
	require.ErrorIs(t, err, errs.ErrInvalidConfig)
	require.Nil(t, mounts)
	require.Nil(t, remove)
	require.ErrorIs(t, appcontainer.MaskBuildSecrets(&log, names, envelope), errs.ErrInvalidConfig)
	require.Empty(t, log.String())
	require.Equal(t, before, snapshotContainerTree(t, root))
}

func TestUsableImageDigest_EmptyLabelStillRequiresPresence(t *testing.T) {
	t.Parallel()

	for _, present := range []bool{false, true} {
		labels := map[string]string{}
		if present {
			labels["required"] = ""
		}

		registry := &fakeUsableImageRegistry{digest: oneDigest, arch: "amd64", labels: labels}
		sink := fakeoutputsink.New(t)

		got, err := appcontainer.UsableImageDigest(t.Context(), registry, sink, appcontainer.UsableImageDigestInput{Ref: "registry.example/app:tag", Arch: "amd64", RequiredLabels: []string{"required="}})
		if present {
			require.NoError(t, err)
			require.NotNil(t, got)
		} else {
			require.ErrorIs(t, err, errs.ErrValidation)
			require.Nil(t, got)
			require.Empty(t, sink.Keys())
		}
	}
}

func TestBuildPublication_RefusesMalformedReturnedDigests(t *testing.T) {
	t.Parallel()

	for _, digest := range []string{"sha256:short", "not-a-digest", "sha512:wrong"} {
		t.Run(digest, func(t *testing.T) {
			t.Parallel()
			sink := fakeoutputsink.New(t)

			var log bytes.Buffer

			got, err := appcontainer.BuildImage(t.Context(), &fakeBuilder{}, &fakePusher{digest: digest}, sink, &log, appcontainer.BuildImageInput{Context: ".", Mode: domaincontainer.BuildModePushByDigest, ImageRef: "registry.example/app"})
			require.ErrorIs(t, err, errs.ErrInvalidConfig)
			require.Empty(t, got)
			require.Empty(t, sink.Keys())
			require.NotContains(t, log.String(), digest)
		})
	}
}

func TestBuildImage_SecretGrammarRefusesBeforeBuilder(t *testing.T) {
	t.Parallel()

	builder := &fakeBuilder{}

	var log bytes.Buffer

	_, err := appcontainer.BuildImage(t.Context(), builder, nil, nil, &log, appcontainer.BuildImageInput{Context: ".", Mode: domaincontainer.BuildModeLoad, ImageRef: "registry.example/app:tag", Secrets: []string{"id=first,src=fixture", "id=late"}})
	require.ErrorIs(t, err, errs.ErrUsage)
	require.Empty(t, builder.got.Context)
	require.Empty(t, log.String())
}

func TestSetupBuildah_RefusesPathsOutsideJobBeforeEffects(t *testing.T) {
	t.Parallel()

	for _, field := range []string{"storage", "config", "temp", "env", "linked parent", "job root", "config escape"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			job := filepath.Join(root, "job")
			outside := filepath.Join(root, "outside")

			require.NoError(t, os.Mkdir(job, 0o700))
			require.NoError(t, os.Mkdir(outside, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(outside, "keep"), []byte("canary"), 0o600))

			in := appcontainer.SetupBuildahInput{RunnerTemp: job, InstallPackages: true}

			switch field {
			case "config escape":
				in.StorageRoot = filepath.Join(job, `store\u002f..`)
			case "job root":
				in.StorageRoot = job
			case "storage":
				in.StorageRoot = outside
			case "config":
				in.StorageConf = filepath.Join(outside, "keep")
			case "temp":
				in.TmpDir = outside
			case "env":
				// The runner's own env file may live anywhere, but a link
				// could send the append to a file it names.
				require.NoError(t, os.Symlink(filepath.Join(outside, "keep"), filepath.Join(job, "env")))
				in.EnvFile = filepath.Join(job, "env")
			case "linked parent":
				require.NoError(t, os.Symlink(outside, filepath.Join(job, "link")))
				in.StorageRoot = filepath.Join(job, "link", "store")
			}

			before := snapshotContainerTree(t, root)
			tool := &fakeBuildahSetupTool{commands: map[string]bool{"buildah": true, "apt-get": true}}
			installer := &fakePackageInstaller{}
			sink := fakeoutputsink.New(t)

			var log bytes.Buffer

			_, err := appcontainer.SetupBuildah(t.Context(), tool, installer, sink, nil, &log, in)
			require.ErrorIs(t, err, errs.ErrUsage)
			require.Empty(t, installer.packages)
			require.Empty(t, tool.calls)
			require.Empty(t, log.String())
			require.Empty(t, sink.Keys())
			require.Equal(t, before, snapshotContainerTree(t, root))
		})
	}
}
