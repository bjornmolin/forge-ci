// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/diggsweden/forge-ci/internal/pathsafe"
	sdk "github.com/google/go-github/v91/github"
)

const finalArtifactLimit = 64 << 20
const finalMemberLimit = 1 << 20
const finalInvalidDiagnostic = "invalid"

var (
	errFinalEvidenceLimit      = errors.New("final evidence body exceeds 1 MiB limit")
	errFinalEvidenceRetention  = errors.New("cannot retain final evidence body")
	errFinalDownloadRequest    = errors.New("cannot prepare final artifact download")
	errFinalDownload           = errors.New("final artifact download failed")
	errFinalDownloadLocation   = errors.New("final artifact location failed")
	errFinalArchiveDestination = errors.New("invalid final artifact evidence destination")
	errFinalArchiveDirectory   = errors.New("cannot open final artifact evidence directory")
	errFinalArchivePrivate     = errors.New("final artifact evidence directory must be private")
	errFinalArchiveCreate      = errors.New("cannot create final artifact evidence ZIP")
	errFinalArchiveMetadata    = errors.New("cannot retain final artifact metadata")
	errFinalArchiveIncomplete  = errors.New("final artifact retention incomplete")
	errFinalArchiveMismatch    = errors.New("final evidence mismatch")
	errFinalArchiveMember      = errors.New("final artifact member failed")
	errFinalArchiveClose       = errors.New("cannot close final artifact evidence directory")
)

func retainFinalEvidenceBody(filename string, body []byte) error {
	if len(body) > finalMemberLimit {
		return errFinalEvidenceLimit
	}

	if err := writeSnapshotEvidence(snapshotEvidenceRoot(), filename, body); err != nil {
		return errFinalEvidenceRetention
	}

	return nil
}

// Final runtime evidence ZIPs contain public ledger/index/SBOM or smoke receipts
// from the frozen producer, never credentials. Persist exact bytes, not signed
// download locations or raw SDK metadata/errors. An artifact is run-bound before
// download; its transport digest is checked only AFTER the ZIP is safely saved.
func (s *finalStage) downloadFinalEvidence(ctx context.Context, artifact *sdk.Artifact) (string, error) {
	location, response, err := s.trial.api.Actions.DownloadArtifact(ctx, finalOrg, s.repo.name, artifact.GetID(), 3)
	if err != nil || location == nil {
		return "", fmt.Errorf("%w: artifact_id=%d %s", errFinalDownloadLocation, artifact.GetID(), finalAPIStatus(response, err))
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return "", errFinalDownloadRequest
	}
	// The signed location authorizes this read. Never forward API credentials.
	download, err := hostedReads.Do(request)
	if err != nil {
		return "", fmt.Errorf("%w: artifact_id=%d error=transport", errFinalDownload, artifact.GetID())
	}

	path, retainErr := s.retainFinalDownload(artifact, download)

	closeErr := download.Body.Close()
	if closeErr != nil {
		return path, errors.Join(retainErr, fmt.Errorf("%w: artifact_id=%d error=close", errFinalDownload, artifact.GetID()))
	}

	return path, retainErr
}

func (s *finalStage) retainFinalDownload(artifact *sdk.Artifact, download *http.Response) (string, error) {
	if download.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: artifact_id=%d status=%d", errFinalDownload, artifact.GetID(), download.StatusCode)
	}

	return retainFinalArchive(snapshotEvidenceRoot(), s.repo, s.runID, artifact, download.Body)
}

func retainFinalArchive(root string, repo finalRepository, runID int64, artifact *sdk.Artifact, source io.Reader) (string, error) {
	if !filepath.IsAbs(root) || artifact.GetID() <= 0 {
		return "", errFinalArchiveDestination
	}

	dir, err := pathsafe.MkdirRoot(root, 0700)
	if err != nil {
		return "", errFinalArchiveDirectory
	}

	path, retainErr := retainFinalArchiveInRoot(dir, root, repo, runID, artifact, source)
	if err := dir.Close(); err != nil {
		return path, errors.Join(retainErr, errFinalArchiveClose)
	}

	return path, retainErr
}

func retainFinalArchiveInRoot(dir *os.Root, root string, repo finalRepository, runID int64, artifact *sdk.Artifact, source io.Reader) (string, error) {
	info, err := dir.Stat(".")
	if err != nil || info.Mode().Perm()&0077 != 0 {
		return "", errFinalArchivePrivate
	}

	basename := fmt.Sprintf("final-runtime-artifact-%d", artifact.GetID())

	file, err := dir.OpenFile(basename+".zip", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", errFinalArchiveCreate
	}

	hash := sha256.New()
	count, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(source, finalArtifactLimit+1))
	closeErr := file.Close()
	digest := fmt.Sprintf("sha256:%x", hash.Sum(nil))
	complete := copyErr == nil && closeErr == nil && count <= finalArtifactLimit

	expectedDigest := artifact.GetDigest()
	if !pinnedImage.MatchString("x@" + expectedDigest) {
		expectedDigest = finalInvalidDiagnostic
	}
	// All strings here are local constants/caller-admitted coordinates or strict
	// digests, not provider URLs, artifact labels or server error messages.
	metadata := struct {
		RepositoryID   int64  `json:"repository_id"`
		RunID          int64  `json:"run_id"`
		Attempt        int    `json:"attempt"`
		Source         string `json:"source"`
		ArtifactID     int64  `json:"artifact_id"`
		ExpectedDigest string `json:"expected_archive_digest"`
		ObservedDigest string `json:"observed_archive_digest"`
		ExpectedBytes  int64  `json:"expected_archive_bytes"`
		ObservedBytes  int64  `json:"observed_archive_bytes"`
		Complete       bool   `json:"download_complete"`
	}{repo.id, runID, 1, FinalGitHubCommit, artifact.GetID(), expectedDigest, digest, artifact.GetSizeInBytes(), count, complete}

	body, err := json.Marshal(metadata)
	if err != nil || writeSnapshotEvidence(root, basename+".json", body) != nil {
		return "", errFinalArchiveMetadata
	}

	path := filepath.Join(root, basename+".zip")
	if !complete {
		return path, fmt.Errorf("%w: artifact_id=%d field=archive.bytes", errFinalArchiveIncomplete, artifact.GetID())
	}

	if digest != expectedDigest {
		return path, fmt.Errorf("%w: artifact_id=%d field=archive.digest", errFinalArchiveMismatch, artifact.GetID())
	}

	if count != artifact.GetSizeInBytes() {
		return path, fmt.Errorf("%w: artifact_id=%d field=archive.size", errFinalArchiveMismatch, artifact.GetID())
	}

	return path, nil
}

func finalEvidenceMember(root, archivePath string, artifactID int64, member string) ([]byte, error) {
	fail := func(field string) ([]byte, error) {
		return nil, fmt.Errorf("%w: artifact_id=%d field=%s", errFinalArchiveMember, artifactID, field)
	}
	if filepath.Base(member) != member {
		return fail("member.name")
	}

	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		return fail("archive.zip")
	}

	body, readErr := readFinalEvidenceMember(archive, member, fail)
	closeErr := archive.Close()

	if readErr != nil {
		return nil, readErr
	}

	if closeErr != nil {
		return fail("archive.close")
	}

	if err := writeSnapshotEvidence(root, fmt.Sprintf("final-runtime-artifact-%d-%s", artifactID, member), body); err != nil {
		return fail("member.retention")
	}

	return body, nil
}

func readFinalEvidenceMember(archive *zip.ReadCloser, member string, fail func(string) ([]byte, error)) ([]byte, error) {
	var selected *zip.File

	for _, file := range archive.File {
		if file.Name == member {
			if selected != nil {
				return fail("member.duplicate")
			}

			selected = file
		}
	}

	if selected == nil {
		return fail("member.missing")
	}

	if selected.UncompressedSize64 > finalMemberLimit {
		return fail("member.size")
	}

	reader, err := selected.Open()
	if err != nil {
		return fail("member.open")
	}

	body, err := io.ReadAll(io.LimitReader(reader, finalMemberLimit+1))

	closeErr := reader.Close()
	if err != nil || closeErr != nil || len(body) > finalMemberLimit {
		return fail("member.bytes")
	}

	return body, nil
}
