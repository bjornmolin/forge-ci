// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package artifact_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	appartifact "github.com/diggsweden/forge-ci/internal/app/artifact"
	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	domainartifact "github.com/diggsweden/forge-ci/internal/domain/artifact"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

type contextProducer struct {
	t     *testing.T
	calls []provider.RunArtifactDownload
	write func(string, string)
}

func (p *contextProducer) DownloadRunArtifact(_ context.Context, in provider.RunArtifactDownload) (provider.RunArtifactInfo, error) {
	p.calls = append(p.calls, in)
	require.NoError(p.t, os.MkdirAll(in.Dir, 0o700))
	p.write(in.Name, in.Dir)

	return provider.RunArtifactInfo{Name: in.Name, FileCount: 1}, nil
}

func TestDownloadContextRestoresProducerPathsAndPinsOverlay(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	producer := &contextProducer{t: t, write: func(name, dir string) {
		if name == "web" {
			makeTarball(t, filepath.Join(dir, "web.tgz"), map[string]string{".output/server/index.mjs": "npm bytes"})

			return
		}

		require.NoError(t, os.MkdirAll(filepath.Join(dir, "target"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "target/server.jar"), []byte("jar bytes"), 0o600))
	}}
	inputs := []domainartifact.ContextInput{{Name: "server", Directory: "java/server"}, {Name: "web", Directory: ".", UnpackNPM: true}}
	destination := filepath.Join(root, "context")
	digest, err := appartifact.DownloadContext(t.Context(), producer, io.Discard, inputs, provider.RunArtifactDownload{Dir: destination, RunID: "123", Repository: "org/app"})
	require.NoError(t, err)
	require.Len(t, producer.calls, 2)

	for _, call := range producer.calls {
		require.Equal(t, "123", call.RunID)
		require.Equal(t, "org/app", call.Repository)
		require.Empty(t, call.Pattern)
	}

	checkout := filepath.Join(root, "source")
	require.NoError(t, os.Mkdir(checkout, 0o700))
	require.NoError(t, apprelease.OverlayVerifiedDist(t.Context(), destination, checkout, digest, "."))
	require.FileExists(t, filepath.Join(checkout, "java/server/target/server.jar"))
	require.FileExists(t, filepath.Join(checkout, ".output/server/index.mjs"))
	require.NoFileExists(t, filepath.Join(destination, "web.tgz"))
	require.NoError(t, os.WriteFile(filepath.Join(destination, "java/server/target/server.jar"), []byte("changed"), 0o600))
	require.Error(t, apprelease.OverlayVerifiedDist(t.Context(), destination, checkout, digest, "."))
}

func TestDownloadContextRejectsMappingBeforeTransportAndCollisionsBeforeInstall(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"escape", "glob", "duplicate", "collision", "symlink", "ambiguous npm"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			producer := &contextProducer{t: t, write: func(_ string, dir string) {
				switch mode {
				case "symlink":
					require.NoError(t, os.Symlink(root, filepath.Join(dir, "outside")))
				case "ambiguous npm":
					makeTarball(t, filepath.Join(dir, "a.tgz"), map[string]string{"a": "a"})
					makeTarball(t, filepath.Join(dir, "b.tgz"), map[string]string{"b": "b"})
				default:
					require.NoError(t, os.WriteFile(filepath.Join(dir, "same"), []byte("bytes"), 0o600))
				}
			}}
			inputs := []domainartifact.ContextInput{{Name: "one", Directory: "."}}

			switch mode {
			case "escape":
				inputs[0].Directory = "../outside"
			case "glob":
				inputs[0].Name = "*"
			case "duplicate":
				inputs = append(inputs, inputs[0])
			case "collision":
				inputs = append(inputs, domainartifact.ContextInput{Name: "two", Directory: "."})
			case "ambiguous npm":
				inputs[0].UnpackNPM = true
			}

			destination := filepath.Join(root, "context")
			digest, err := appartifact.DownloadContext(t.Context(), producer, io.Discard, inputs, provider.RunArtifactDownload{Dir: destination})
			require.Error(t, err)
			require.Empty(t, digest)

			if mode == "escape" || mode == "glob" || mode == "duplicate" {
				require.Empty(t, producer.calls)
			}

			require.NoFileExists(t, filepath.Join(destination, "same"), "a failed context must not install a partial producer")
		})
	}
}
