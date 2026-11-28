// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/sbom"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

var errHostedCheckpointWorkspace = errors.New("invalid hosted checkpoint workspace or member")

// The publisher API accepts workspace-relative paths. Allocate a private child
// of the caller's existing workspace, without changing process cwd or rewriting
// the ledger. An absolute TMPDIR path is not that API's evidence-root contract.
func (trial *GitHubTrial) hostedCheckpointInventories(archive string, artifactID int64, ledger []byte, entries []imageledger.Entry) string {
	trial.tb.Helper()

	workspace, err := os.MkdirTemp(".", ".forge-ci-hosted-checkpoint-")
	if err != nil {
		trial.tb.Fatalf("checkpoint workspace: %v", err)
	}

	absolute, err := filepath.Abs(workspace)
	if err != nil {
		trial.tb.Fatalf("checkpoint workspace: %v", err)
	}

	trial.tb.Cleanup(func() { _ = os.RemoveAll(absolute) })

	dist := filepath.Join(workspace, "dist")
	if err := os.Mkdir(dist, 0o700); err != nil {
		trial.tb.Fatalf("checkpoint workspace: %v", err)
	}

	if err := restoreHostedCheckpoint(dist, archive, ledger, entries); err != nil {
		trial.tb.Fatalf("checkpoint artifact %d: %v", artifactID, err)
	}

	return dist
}

func restoreHostedCheckpoint(dist, archive string, ledger []byte, entries []imageledger.Entry) error {
	if !pathsafe.Relative(dist) {
		return errHostedCheckpointWorkspace
	}

	root, err := pathsafe.OpenRoot(dist)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	reader, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()

	members, err := hostedCheckpointMembers(reader)
	if err != nil {
		return err
	}

	original, err := members.read("dist/release-images.json")
	if err != nil || !bytes.Equal(original, ledger) {
		return errHostedCheckpointWorkspace
	}

	if err := writeHostedCheckpoint(root, "release-images.json", ledger); err != nil {
		return err
	}

	for _, entry := range entries {
		if err := members.restoreEntry(root, entry); err != nil {
			return err
		}
	}

	return nil
}

type hostedCheckpointFiles map[string]*zip.File

func hostedCheckpointMembers(reader *zip.ReadCloser) (hostedCheckpointFiles, error) {
	members := hostedCheckpointFiles{}

	for _, file := range reader.File {
		name := strings.TrimSuffix(file.Name, "/")
		if !pathsafe.Relative(name) || filepath.ToSlash(filepath.Clean(name)) != name || strings.Contains(name, "\\") || members[file.Name] != nil || (!file.Mode().IsRegular() && !file.FileInfo().IsDir()) {
			return nil, fmt.Errorf("%w: %s", errHostedCheckpointWorkspace, file.Name)
		}

		members[file.Name] = file
	}

	return members, nil
}

func (members hostedCheckpointFiles) read(name string) ([]byte, error) {
	file := members[name]
	if file == nil || !file.Mode().IsRegular() || file.UncompressedSize64 > maxDevelopmentArtifactBytes {
		return nil, fmt.Errorf("%w: %s", errHostedCheckpointWorkspace, name)
	}

	stream, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = stream.Close() }()

	body, err := io.ReadAll(io.LimitReader(stream, maxDevelopmentArtifactBytes+1))
	if err != nil || len(body) > maxDevelopmentArtifactBytes {
		return nil, errHostedCheckpointWorkspace
	}

	return body, nil
}

func writeHostedCheckpoint(root *os.Root, name string, body []byte) error {
	if !pathsafe.Relative(name) || filepath.Base(name) != name {
		return errHostedCheckpointWorkspace
	}

	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}

	_, err = file.Write(body)

	return errors.Join(err, file.Close())
}

func (members hostedCheckpointFiles) restoreEntry(root *os.Root, entry imageledger.Entry) error {
	if entry.SBOM != "dist/"+filepath.Base(entry.SBOM) {
		return errHostedCheckpointWorkspace
	}

	inventory, err := members.read(entry.SBOM)
	if err != nil {
		return err
	}

	if err := writeHostedCheckpoint(root, filepath.Base(entry.SBOM), inventory); err != nil {
		return err
	}

	_, children, ok, err := sbom.IndexBOMInventories(inventory)
	if err != nil || !ok {
		return errHostedCheckpointWorkspace
	}

	names := []string{"index-" + entry.Role + ".json"}
	for _, child := range children {
		names = append(names, child.Name)
	}

	for _, name := range names {
		body, err := members.read("dist/" + name)
		if err != nil {
			return err
		}

		if err := writeHostedCheckpoint(root, name, body); err != nil {
			return err
		}
	}

	return nil
}
