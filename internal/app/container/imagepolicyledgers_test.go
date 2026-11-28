// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

func TestImagePolicyLedgersBindAllMembersBeforeSplitting(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"valid", "missing", "wrong candidate", "wrong aliases", "existing output"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			repository := "ghcr.io/org/app"
			plan := pipeline.ReleaseImagesPlan{}
			entries := []imageledger.Entry{}

			for i, name := range []string{"app", "other"} {
				image := pipeline.ReleaseImage{Name: name, ImageRepository: repository, FinalTagName: "v1.2.3-" + name, CandidateTag: "staging-v1.2.3-" + name,
					EnableSLSA: new(i == 0), EnableAnalyzedContainerSBOM: new(i != 0)}
				plan.Images = append(plan.Images, image)

				entry := imageledger.Entry{Ref: repository + "@sha256:" + strings.Repeat("a", 64), Digest: "sha256:" + strings.Repeat("a", 64), FinalTag: repository + ":" + image.FinalTagName, CandidateTag: repository + ":" + image.CandidateTag}
				for _, tag := range image.MovingTags("v1.2.3") {
					entry.MovingTags = append(entry.MovingTags, repository+":"+tag)
				}

				entries = append(entries, entry)
			}

			switch mode {
			case "missing":
				entries = entries[:1]
			case "wrong candidate":
				entries[1].CandidateTag = repository + ":staging-v1.2.3-wrong"
			case "wrong aliases":
				entries[1].MovingTags = nil
			case "existing output":
				require.NoError(t, os.WriteFile(filepath.Join(root, "other-release-images.json"), []byte("preserve"), 0o600))
			}

			body, err := imageledger.Marshal(entries)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(root, "release-images.json"), body, 0o600))

			err = appcontainer.WriteImagePolicyLedgers(plan, root, repository, "v1.2.3")
			if mode != "valid" {
				require.Error(t, err)
				require.NoFileExists(t, filepath.Join(root, "app-release-images.json"))

				return
			}

			require.NoError(t, err)

			for i, name := range []string{"app", "other"} {
				body, err := os.ReadFile(filepath.Join(root, name+"-release-images.json"))
				require.NoError(t, err)
				got, err := imageledger.Parse(body)
				require.NoError(t, err)
				require.Equal(t, []imageledger.Entry{entries[i]}, got)
			}
		})
	}
}
