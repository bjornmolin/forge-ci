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
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/stretchr/testify/require"
)

func TestRuntimeSignerRechecksEveryNativeSmokeReceipt(t *testing.T) {
	for _, failure := range []string{"", "missing", "source", "ref", "arch", "target"} {
		t.Run(failure, func(t *testing.T) {
			in, _ := runtimeSigningFixture(t)

			var directories []string

			downloader := runtimeDownloadFunc(func(_ context.Context, request provider.RunArtifactDownload) (provider.RunArtifactInfo, error) {
				directories = append(directories, request.Dir)
				arch := strings.TrimPrefix(request.Name, "runtime-smoke-go-")

				if failure == "missing" {
					return provider.RunArtifactInfo{}, errors.New("missing smoke receipt")
				}

				body, err := os.ReadFile(filepath.Join(in.Manifest.LayoutsDir, in.Manifest.Name+"-arch-"+arch, in.Manifest.Name+"-"+arch+".json"))
				require.NoError(t, err)

				var meta appcontainer.SignerImageArchMetadata
				require.NoError(t, json.Unmarshal(body, &meta))
				receipt := domaincontainer.RuntimeSmokeReceipt{Source: in.Manifest.SourceSHA, Target: "go", Arch: arch, Ref: meta.Ref}

				switch failure {
				case "source":
					receipt.Source = strings.Repeat("c", 40)
				case "ref":
					receipt.Ref = in.Manifest.ImageRepository + "@sha256:" + strings.Repeat("e", 64)
				case "arch":
					receipt.Arch = "s390x"
				case "target":
					receipt.Target = "other"
				}

				body, err = json.Marshal(receipt)
				require.NoError(t, err)
				require.NoError(t, os.MkdirAll(request.Dir, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(request.Dir, "receipt.json"), body, 0o600))

				return provider.RunArtifactInfo{}, nil
			})

			err := appcontainer.VerifyRuntimeSmokeReceipts(t.Context(), downloader, in.Manifest, "go")
			if failure == "" {
				require.NoError(t, err)
				require.Len(t, directories, len(in.Manifest.Archs))
			} else {
				require.Error(t, err)
			}

			for _, directory := range directories {
				require.NoDirExists(t, directory)
			}
		})
	}
}
