// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	githubapi "github.com/google/go-github/v91/github"
)

var (
	errHostedCheckpointRead  = errors.New("checkpoint exceeds retention budget or is unreadable")
	errHostedCheckpointLimit = errors.New("checkpoint exceeds retention budget")
	errHostedReceiptLimit    = errors.New("hosted oracle receipt exceeds retention budget")
)

const hostedCheckpointLimit int64 = 64 << 20

// AdmitHostedImageEvidence is called before opening the hosted trial. The
// existing confined atomic writer probes a persistent, external destination.
func AdmitHostedImageEvidence() error {
	return admitHostedImageEvidence(snapshotEvidenceRoot())
}

func admitHostedImageEvidence(root string) error {
	if err := jobLogEvidenceDestination(root); err != nil {
		return err
	}

	if engine := os.Getenv("FORGE_CI_LIVE_ENGINE_CHECKOUT"); engine != "" {
		resolved, err := filepath.EvalSymlinks(engine)
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(resolved, filepath.Clean(root))
		if err != nil {
			return err
		}

		if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return errJobEvidenceInCheckout
		}
	}

	return writeSnapshotEvidence(root, "hosted-image-admission.json", []byte("{\"checkpoint_limit_bytes\":67108864}\n"))
}

// Only public native identity fields are retained. Never retain download URLs,
// request headers, credentials, or raw provider error strings.
type hostedCheckpointIdentity struct {
	Organization      string                         `json:"Organization"`
	Repository        string                         `json:"Repository"`
	RequestedRunID    int64                          `json:"RequestedRunID"`
	RunID             int64                          `json:"RunID"`
	RepositoryID      int64                          `json:"RepositoryID"`
	ArtifactID        int64                          `json:"ArtifactID"`
	ArtifactRunID     int64                          `json:"ArtifactRunID"`
	RunAttempt        int                            `json:"RunAttempt"`
	HeadSHA           string                         `json:"HeadSHA"`
	Event             string                         `json:"Event"`
	Status            string                         `json:"Status"`
	Conclusion        string                         `json:"Conclusion"`
	WorkflowPath      string                         `json:"WorkflowPath"`
	ArtifactName      string                         `json:"ArtifactName"`
	ArtifactDigest    string                         `json:"ArtifactDigest"`
	ArtifactSize      int64                          `json:"ArtifactSize"`
	Expired           bool                           `json:"Expired"`
	ArtifactNativeRun *githubapi.ArtifactWorkflowRun `json:"ArtifactNativeRun"`
	ArtifactCreatedAt *githubapi.Timestamp           `json:"ArtifactCreatedAt"`
	ArtifactUpdatedAt *githubapi.Timestamp           `json:"ArtifactUpdatedAt"`
	ArtifactExpiresAt *githubapi.Timestamp           `json:"ArtifactExpiresAt"`
	ZIPBytes          int64                          `json:"ZIPBytes"`
	ZIPSHA256         string                         `json:"ZIPSHA256"`
}

func hostedEvidencePrefix(runID, artifactID int64) string {
	return fmt.Sprintf("hosted-image-run-%d-artifact-%d", runID, artifactID)
}

// Retain original bytes and identity before archive parsing, checksum comparison,
// ledger admission or any output assertion. Existing scratch cleanup is separate.
func retainHostedCheckpoint(root, file string, identity hostedCheckpointIdentity) error {
	directory, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return err
	}

	archive, openErr := directory.Open(filepath.Base(file))

	rootCloseErr := directory.Close()
	if openErr != nil {
		return errors.Join(openErr, rootCloseErr)
	}

	if rootCloseErr != nil {
		return errors.Join(rootCloseErr, archive.Close())
	}

	info, statErr := archive.Stat()
	if statErr != nil || info.Size() > hostedCheckpointLimit {
		_ = archive.Close()

		return errHostedCheckpointRead
	}

	body, readErr := io.ReadAll(io.LimitReader(archive, hostedCheckpointLimit+1))
	closeErr := archive.Close()

	if readErr != nil {
		return readErr
	}

	if closeErr != nil {
		return closeErr
	}

	if int64(len(body)) > hostedCheckpointLimit {
		return errHostedCheckpointLimit
	}

	identity.ZIPBytes = int64(len(body))
	identity.ZIPSHA256 = fmt.Sprintf("sha256:%x", sha256.Sum256(body))

	prefix := hostedEvidencePrefix(identity.RequestedRunID, identity.ArtifactID)
	if err := writeSnapshotEvidence(root, prefix+".zip", body); err != nil {
		return err
	}

	return writeHostedImageJSON(root, prefix+"-identity.json", identity)
}

func writeHostedImageJSON(root, name string, value any) error {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}

	if len(body) > 1<<20 {
		return errHostedReceiptLimit
	}

	return writeSnapshotEvidence(root, name, append(body, '\n'))
}

func (trial *GitHubTrial) retainHostedReadback(runID int64, name string, value any) {
	trial.tb.Helper()

	if err := writeHostedImageJSON(trial.hostedImageEvidenceRoot, fmt.Sprintf("hosted-image-run-%d-%s.json", runID, name), value); err != nil {
		trial.tb.Fatalf("could not retain hosted image oracle readback: %v", err)
	}
}
