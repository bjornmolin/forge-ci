// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"time"
)

const blobStageCommit = "4dd846a274b6134e729bb130865e8a692de8c87d"

// Approved canonical tool-image role only: source revision d02dfe0c, not a
// final-source runtime. Its exact cached bytes reproduced both 4dd canonical
// files offline; fresh cold preparation and native delivery remain live checks.
const blobStageBuilder = "ghcr.io/hanklankorg/cp2-forge-ci/forge-ci-runtime-go-1.27@sha256:af3cbd457e4ede021b83f67fc085f1fda6d591698501041fdc29bbc8fd34c7a3"
const blobStageCanonical = ".github/workflows/canonical-cli-bootstrap.yml"

var blobStagePins = map[string]string{
	".engine/bin/forge-ci-linux-amd64.sha256": "7f091ea4df927d291f9ed6a03599b8172051f3d7ae631d88bede3df601fc24c9  bin/forge-ci\n",
	".engine/bin/forge-ci-linux-arm64.sha256": "81cf7198fb123653f5cffd9bcee143a92903756018d0e6b663857f72c7fcd812  bin/forge-ci\n",
}

type blobStageRepository struct {
	Name string `json:"name"`
	ID   int64  `json:"id"`
}

// One child of one Forge Lab session owns this whole lifetime. No operation
// acquires an organization lock, publishes a package or adopts an existing repo.
// create returns an acknowledged ID even on a subsequent visibility error.
type blobStageOperations struct {
	create func(context.Context) (blobStageRepository, error)
	stage  func(context.Context, blobStageRepository) error
	remove func(context.Context, blobStageRepository) error
}

func withBlobStage(ctx context.Context, ops blobStageOperations, consume func(blobStageRepository) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}

	repo, err := ops.create(ctx)
	if repo.ID > 0 {
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			defer cancel()

			err = errors.Join(err, ops.remove(cleanup, repo))
		}()
	}

	if err != nil {
		return err
	}

	if repo.ID <= 0 || repo.Name == "" {
		return errors.New("staging creation lacks acknowledged identity")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := ops.stage(ctx, repo); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	return consume(repo)
}
