// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package artifact

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	domainartifact "github.com/diggsweden/forge-ci/internal/domain/artifact"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/projecttype"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

// DownloadContext assembles exact producer uploads in a new secret-free root.
// All mapping admission precedes transport. Each producer is downloaded alone;
// conflicts fail rather than selecting a last writer. The final handoff digest
// uses manifest-root '.', so native builds can verify it before overlaying it.
func DownloadContext(ctx context.Context, downloader provider.RunArtifactDownloader, out io.Writer, inputs []domainartifact.ContextInput, request provider.RunArtifactDownload) (string, error) {
	if err := domainartifact.ValidateContextInputs(inputs); err != nil {
		return "", err
	}

	if len(inputs) == 0 || request.Dir == "" || request.Name != "" || request.Pattern != "" || request.MergeMultiple {
		return "", fmt.Errorf("context download requires nonempty inputs and a destination, without another selector: %w", errs.ErrUsage)
	}

	if _, err := os.Lstat(request.Dir); !os.IsNotExist(err) {
		return "", fmt.Errorf("context destination must not exist: %w", errs.ErrValidation)
	}

	stage, err := pathsafe.NewArtifactStaging(request.Dir)
	if err != nil {
		return "", err
	}

	defer func() { _ = stage.Close() }()
	// Staging's root is private; source trees live beside it, never below the
	// output root or a consumer checkout. No consumer command is executed.
	temporary, err := os.MkdirTemp("", "forge-ci-context-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(temporary) }()

	for index, input := range inputs {
		root := filepath.Join(temporary, strconv.Itoa(index))
		if err := downloadContextProducer(ctx, downloader, out, input, request, root); err != nil {
			return "", err
		}

		destination := filepath.Join(stage.Root().Name(), input.Directory)
		if err := apprelease.GatherExports(ctx, apprelease.GatherExportsInput{Sources: []string{root}, Destination: destination, Enabled: true}); err != nil {
			return "", err
		}
	}

	digest, err := apprelease.DistDigestWithManifestRoot(stage.Root().Name(), ".")
	if err != nil {
		return "", err
	}

	if err := stage.Install(); err != nil {
		return "", err
	}

	return digest, nil
}

func downloadContextProducer(ctx context.Context, downloader provider.RunArtifactDownloader, out io.Writer, input domainartifact.ContextInput, request provider.RunArtifactDownload, root string) error {
	producer := request
	producer.Name, producer.Dir = input.Name, root

	info, err := Download(ctx, downloader, nil, out, producer)
	if err != nil {
		return err
	}

	if info.FileCount == 0 {
		return fmt.Errorf("context producer %q is empty: %w", input.Name, errs.ErrMissingInput)
	}

	producerRoot, err := pathsafe.OpenRoot(root)
	if err != nil {
		return err
	}

	admissionErr := admitContextProducer(input, producerRoot.FS())
	closeErr := producerRoot.Close()

	if admissionErr != nil {
		return admissionErr
	}

	if closeErr != nil {
		return closeErr
	}

	if input.Type == projecttype.NPM {
		return unpackContextNPM(out, root, input.Name)
	}

	return nil
}

// admitContextProducer refuses links and special files, and an upload with no
// build output that has content: a lost or truncated output would otherwise
// become an image that ships nothing.
func admitContextProducer(input domainartifact.ContextInput, fsys fs.FS) error {
	if err := domainrelease.WalkSafe(fsys); err != nil {
		return err
	}

	delivered := false

	if err := fs.WalkDir(fsys, ".", func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !input.Delivers(entry.Name()) {
			return err
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}

		delivered = delivered || info.Size() > 0

		return nil
	}); err != nil {
		return err
	}

	if !delivered {
		return fmt.Errorf("context producer %q holds no %s build output with content; check what its build job uploaded: %w", input.Name, input.Type, errs.ErrValidation)
	}

	return nil
}

func unpackContextNPM(out io.Writer, root, name string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}

	count := 0

	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tgz") || strings.HasSuffix(entry.Name(), ".tar.gz") {
			count++
		}
	}

	if count != 1 {
		return fmt.Errorf("context producer %q must contain exactly one npm tarball: %w", name, errs.ErrValidation)
	}

	return ExtractNPMTarball(out, ExtractNPMTarballInput{Dir: root})
}
