// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"

	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/provenance"
)

func TestImageOnlyProvenanceHasActualImmutableSubjects(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repository := "ghcr.io/org/app"
	digest := "sha256:" + strings.Repeat("a", 64)
	entry := imageledger.Entry{Ref: repository + "@" + digest, Digest: digest, FinalTag: repository + ":v1.2.3", CandidateTag: repository + ":staging-v1.2.3"}
	body, err := imageledger.Marshal([]imageledger.Entry{entry})
	require.NoError(t, err)

	ledger := filepath.Join(root, "release-images.json")
	require.NoError(t, os.WriteFile(ledger, body, 0o600))

	for _, mode := range []string{"valid", "wrong repository", "wrong release", "empty", "conflicting checksums", "conflicting assembly", "symlink"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			cmd := provenanceCmd()

			var subjects []provenance.Subject

			cmd.Action = func(_ context.Context, cmd *cli.Command) error {
				if _, _, err := provenanceChecksumsAndOutput(cmd); err != nil {
					return err
				}

				var err error

				subjects, err = provenanceImageSubjects(cmd, cmd.String(flagRefName))

				return err
			}
			args := []string{"provenance", "--image-ledger", ledger, "--dist-dir", root, "--image-repository", repository, "--ref-name", "v1.2.3"}

			switch mode {
			case "wrong repository":
				args[6] = "ghcr.io/org/other"
			case "wrong release":
				args[8] = "v9.9.9"
			case "empty":
				p := filepath.Join(root, "empty.json")
				require.NoError(t, os.WriteFile(p, []byte("[]"), 0o600))
				args[2] = p
			case "conflicting checksums":
				args = append(args, "--checksums-file", "absent")
			case "conflicting assembly":
				args = append(args, "--assembly", "absent")
			case "symlink":
				p := filepath.Join(root, "link.json")
				require.NoError(t, os.Symlink(ledger, p))
				args[2] = p
			}

			err := cmd.Run(t.Context(), args)
			if mode != "valid" {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			require.Equal(t, []provenance.Subject{{Name: entry.Ref, SHA256: strings.Repeat("a", 64)}}, subjects)
			statement, err := apprelease.GenerateProvenance(apprelease.ProvenanceInput{
				Subjects: subjects, RepositoryURL: "https://github.com/org/app", Ref: "v1.2.3", SHA: strings.Repeat("b", 40),
				BuilderID: "https://github.com/org/engine/.github/workflows/release.yml", InvocationID: "https://github.com/org/app/actions/runs/123", StartedOn: "2026-11-26T00:00:00Z",
			})
			require.NoError(t, err)

			var document struct {
				Subject []struct {
					Name   string            `json:"name"`
					Digest map[string]string `json:"digest"`
				} `json:"subject"`
			}
			require.NoError(t, json.Unmarshal(statement, &document))
			require.Len(t, document.Subject, 1)
			require.Equal(t, entry.Ref, document.Subject[0].Name)
			require.Equal(t, strings.Repeat("a", 64), document.Subject[0].Digest["sha256"])
		})
	}
}
