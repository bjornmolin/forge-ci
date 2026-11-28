// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

// WriteImagePolicyLedgers binds the whole aggregate ledger to its admitted plan
// before writing one ledger per image. The plan, not a publisher-controlled
// ledger field, remains the source of each signing/evidence policy. The caller
// carries explicit booleans from that trusted plan into each signer invocation.
func WriteImagePolicyLedgers(plan pipeline.ReleaseImagesPlan, directory, repository, releaseTag string) error {
	entries, _, err := LoadReleaseImagesLedger(ReleaseImagesLedgerInput{
		DistDir: directory, Ledger: filepath.Join(directory, imageledger.DefaultBasename),
		ExpectedImageRepository: repository, ReleaseTag: releaseTag, NonEmpty: true,
	})
	if err != nil {
		return err
	}

	bodies, err := imagePolicyLedgerBodies(plan, entries, releaseTag)
	if err != nil {
		return err
	}

	return writeImagePolicyLedgers(directory, bodies)
}

func imagePolicyLedgerBodies(plan pipeline.ReleaseImagesPlan, entries []imageledger.Entry, releaseTag string) (map[string][]byte, error) {
	if len(entries) != len(plan.Images) {
		return nil, fmt.Errorf("publication ledger membership differs from plan: %w", errs.ErrValidation)
	}

	byTag := map[string]imageledger.Entry{}
	for _, entry := range entries {
		if _, duplicate := byTag[entry.FinalTag]; duplicate {
			return nil, fmt.Errorf("publication ledger has duplicate final tags: %w", errs.ErrValidation)
		}

		byTag[entry.FinalTag] = entry
	}

	bodies := map[string][]byte{}

	for _, image := range plan.Images {
		entry, present := byTag[image.ImageRepository+":"+image.FinalTagName]

		var moving []string
		for _, tag := range image.MovingTags(releaseTag) {
			moving = append(moving, image.ImageRepository+":"+tag)
		}

		if !present || entry.CandidateTag != image.ImageRepository+":"+image.CandidateTag || !slices.Equal(entry.MovingTags, moving) {
			return nil, fmt.Errorf("publication ledger does not bind image %q: %w", image.Name, errs.ErrValidation)
		}

		if image.Name == "" || filepath.Base(image.Name) != image.Name || image.Name == "." || image.Name == ".." {
			return nil, fmt.Errorf("invalid image name for policy ledger: %w", errs.ErrValidation)
		}

		name := image.Name + "-release-images.json"
		if _, duplicate := bodies[name]; duplicate {
			return nil, fmt.Errorf("duplicate image name for policy ledger: %w", errs.ErrValidation)
		}

		body, err := imageledger.Marshal([]imageledger.Entry{entry})
		if err != nil {
			return nil, err
		}

		bodies[name] = body
	}

	return bodies, nil
}

func writeImagePolicyLedgers(directory string, bodies map[string][]byte) error {
	root, err := pathsafe.OpenRoot(directory)
	if err != nil {
		return err
	}

	defer func() { _ = root.Close() }()

	for name := range bodies {
		if _, err := root.Lstat(name); !os.IsNotExist(err) {
			return fmt.Errorf("policy ledger %s must not exist: %w", name, errs.ErrValidation)
		}
	}

	for name, body := range bodies {
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}

		_, writeErr := file.Write(body)
		closeErr := file.Close()

		if writeErr != nil {
			return writeErr
		}

		if closeErr != nil {
			return closeErr
		}
	}

	return nil
}
