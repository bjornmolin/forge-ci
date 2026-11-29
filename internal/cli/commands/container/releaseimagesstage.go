// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/cli/regflags"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

const (
	flagStageRegistryUsername     = "stage-registry-username"
	flagStageRegistryPasswordFile = "stage-registry-password-file"
	stageRegistryUserEnv          = "STAGE_REGISTRY_USER"
	stageRegistryPasswordEnv      = "STAGE_REGISTRY_PASSWORD"
)

func releaseImagesStageFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    flagStage,
		Value:   imageledger.ReleaseStageName,
		Sources: cli.EnvVars("PROMOTE_STAGE"),
		Usage:   "promotion stage: 'release' promotes each image to its final and moving tags; another ASCII alphanumeric token (at most 63 characters, no punctuation) such as 'dev' retains immutable finals and moves <repository>:stage-<stage><image-suffix>, with a journal of its own. --tag must match the release prefix. sign takes 'release' only",
	}
}

func releaseImagesStageFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "stage-registry", Usage: "optional expected destination registry hostname; must match the stage repository"},
		&cli.StringFlag{Name: flagStageRepo, Usage: stageRepoUsage + "; for a named stage only, defaulting to $" + stageRepoEnv},
		&cli.StringFlag{Name: flagStageRegistryUsername, Usage: "user the destination registry's token logs in as, when a named stage's --stage-repo is on another registry; defaults to $" + stageRegistryUserEnv},
		&cli.StringFlag{Name: flagStageRegistryPasswordFile, Usage: "file holding the destination registry's token (\"-\" reads stdin) when a named stage's --stage-repo is on another registry; defaults to $" + stageRegistryPasswordEnv},
	}
}

// releaseImagesStage is the stage promote, rollback and cleanup act on and
// the repository it puts the release images in.
type releaseImagesStage struct {
	imageledger.Stage

	Repository string
	Host       string
	// OtherRegistry says Host is not the release images' registry, so it is
	// logged in to with credentials of its own and deletes its own tags.
	OtherRegistry bool
	Username      string
	PasswordFile  string
}

func releaseImagesStageFromCmd(cmd *cli.Command, common releaseImagesCommon) (releaseImagesStage, error) {
	name := cmd.String(flagStage)
	if name == "" {
		return releaseImagesStage{}, fmt.Errorf("release images: --stage must be a nonempty ASCII alphanumeric token: %w", errs.ErrUsage)
	}

	if err := (imageledger.Stage{Name: name}).Validate(); err != nil {
		return releaseImagesStage{}, err
	}

	// The release reads no stage variable; a named stage defaults to them.
	targetRepo := strings.TrimSpace(cmd.String(flagStageRepo))
	if name != imageledger.ReleaseStageName && targetRepo == "" {
		targetRepo = strings.TrimSpace(os.Getenv(stageRepoEnv))
	}

	stage := imageledger.Stage{
		Name:                   name,
		TargetRepo:             targetRepo,
		UseEntryReleaseTags:    name == imageledger.ReleaseStageName,
		AllowDigestRefFallback: true,
	}
	if err := stage.Validate(); err != nil {
		return releaseImagesStage{}, err
	}

	username := strings.TrimSpace(cmd.String(flagStageRegistryUsername))
	passwordFile := cmd.String(flagStageRegistryPasswordFile)

	// The ledger, provenance and release notes name the build repository, so
	// the release's final and moving tags stay there. Only the flags are
	// refused: a workflow may set the stage registry's variables once for its
	// named-stage jobs, and the release never reads them.
	if stage.IsRelease() {
		if stage.TargetRepo != "" || username != "" || passwordFile != "" || cmd.String("stage-registry") != "" {
			return releaseImagesStage{}, fmt.Errorf("release images: the release stage stays in the build repository: --stage-repo, --%s and --%s are for a named stage; use an alphanumeric stage such as production for another destination: %w", flagStageRegistryUsername, flagStageRegistryPasswordFile, errs.ErrUsage)
		}

		return releaseImagesStage{Stage: stage, Repository: common.ExpectedImageRepository}, nil
	}

	if username == "" {
		username = strings.TrimSpace(os.Getenv(stageRegistryUserEnv))
	}

	repository := stage.DestinationRepository(common.ExpectedImageRepository)

	host, err := appcontainer.RegistryHost(repository)
	if err != nil {
		return releaseImagesStage{}, err
	}

	if expected := cmd.String("stage-registry"); expected != "" && !strings.EqualFold(expected, host) {
		return releaseImagesStage{}, fmt.Errorf("stage registry %q differs from destination %q: %w", expected, host, errs.ErrValidation)
	}

	return releaseImagesStage{
		Stage:         stage,
		Repository:    repository,
		Host:          host,
		OtherRegistry: !strings.EqualFold(host, common.Registry),
		Username:      username,
		PasswordFile:  passwordFile,
	}, nil
}

// login adds the destination registry to the Docker config when the stage is
// on another registry; on the release images' registry their login serves.
func (s releaseImagesStage) login(authFile string) error {
	if !s.OtherRegistry {
		return nil
	}

	if s.Username == "" {
		return errs.CredentialRequired(errs.Credential{What: "destination registry user", Flag: flagStageRegistryUsername, Env: stageRegistryUserEnv})
	}

	password, err := regflags.FileOrEnv(s.PasswordFile, stageRegistryPasswordEnv)
	if err != nil {
		return err
	}

	if password == "" {
		return errs.CredentialRequired(errs.Credential{What: "destination registry token", Flag: flagStageRegistryPasswordFile, Env: stageRegistryPasswordEnv})
	}

	return appcontainer.RegistryLogin(os.Stderr, appcontainer.RegistryLoginInput{
		Registry: s.Host,
		Username: s.Username,
		Password: password,
		AuthFile: authFile,
	})
}

// tagDeleter deletes the tags the stage promoted: through the release
// images' own deleter on their registry, and through the destination
// registry's on another one.
func (s releaseImagesStage) tagDeleter(cmd *cli.Command, common releaseImagesCommon, authFile string) (imageledger.TagDeleter, error) {
	if s.OtherRegistry {
		return externalTagDeleter(s.Host, s.Username, "", ociregistry.WithAuthFile(authFile))
	}

	return releaseImagesTagDeleter(cmd, common, authFile)
}

// requireJournalStage refuses a journal another stage wrote, before any tag
// is touched.
func requireJournalStage(records []imageledger.PromotionRecord, stage string) error {
	for idx, record := range records {
		if record.StageName() != stage {
			return fmt.Errorf("release images: promotion journal entry %d is for stage %q, not %q: %w", idx, record.StageName(), stage, errs.ErrValidation)
		}
	}

	return nil
}
