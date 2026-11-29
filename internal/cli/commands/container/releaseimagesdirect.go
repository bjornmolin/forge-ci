// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	appconfig "github.com/diggsweden/forge-ci/internal/app/config"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/git"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/domain/projecttype"
	"github.com/diggsweden/forge-ci/internal/domain/version"
	"github.com/diggsweden/forge-ci/internal/listval"
	"github.com/urfave/cli/v3"
)

// Direct inputs contain only native build and evidence policy.
type directReleaseImageInputs struct {
	Name          string `json:"name"`
	ContainerFile string `json:"container-file"`
	Context       string `json:"context"`
	Target        string `json:"target"`
	Platforms     string `json:"platforms"`
	BuildArgs     string `json:"build-args"`
	BuildSecrets  string `json:"build-secrets"`
	BinaryPaths   string `json:"binary-paths"`
	ArtifactTypes string `json:"artifact-types"`
	MavenName     string `json:"maven-artifact-name"`
	MavenDir      string `json:"maven-working-directory"`
	NPMName       string `json:"npm-artifact-name"`
	GradleName    string `json:"gradle-artifact-name"`
	GradleDir     string `json:"gradle-working-directory"`
	GoName        string `json:"go-artifact-name"`
	CargoName     string `json:"cargo-artifact-name"`
	SignImage     bool   `json:"sign-image"`
	SLSA          bool   `json:"enable-slsa"`
	SBOM          bool   `json:"enable-analyzed-container-sbom"`
	Severity      string `json:"scan-severity"`
	Method        string `json:"sign-method"`
	Key           string `json:"sign-key"`
	Issuer        string `json:"sign-oidc-issuer"`
	Transparency  string `json:"transparency-log"`
}

func releaseImagesDirectPlanCmd() *cli.Command {
	return &cli.Command{
		Name: "direct-plan", Usage: "plan native image builds and source-bound publication",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "policy-json", Required: true},
			&cli.StringFlag{Name: flagImageRepository, Required: true},
			&cli.StringFlag{Name: flagReleaseTag, Required: true},
			&cli.StringFlag{Name: "ref-type", Value: flagTag},
			&cli.StringFlag{Name: flagReleaseSHA, Required: true},
			&cli.StringFlag{Name: flagReleasePlatforms, Sources: cli.EnvVars("RELEASE_PLATFORMS")},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if !git.ValidCommitSHA(cmd.String(flagReleaseSHA)) || (cmd.String("ref-type") != flagTag && cmd.String("ref-type") != "branch") {
				return fmt.Errorf("publication requires a full source SHA and branch or tag ref type: %w", errs.ErrUsage)
			}

			var in directReleaseImageInputs

			decoder := json.NewDecoder(strings.NewReader(cmd.String("policy-json")))
			decoder.DisallowUnknownFields()

			if err := decoder.Decode(&in); err != nil {
				return err
			}

			if err := decoder.Decode(new(any)); err != io.EOF {
				return fmt.Errorf("policy-json must contain one object: %w", errs.ErrUsage)
			}

			return deps.FromCmd(ctx, cmd, func(dep *deps.Deps) error {
				return emitDirectReleaseImagePlan(ctx, cmd, dep, in)
			})
		},
	}
}

func emitDirectReleaseImagePlan(ctx context.Context, cmd *cli.Command, dep *deps.Deps, in directReleaseImageInputs) error {
	_, err := domaincontainer.ImageFileNames(listval.Tokens(in.BinaryPaths))
	if in.BinaryPaths != "" && err != nil {
		return err
	}

	name := cmp.Or(in.Name, "container")

	containers := []pipeline.PlannedContainer{directPlannedContainer(name, in)}
	scope := cmd.String(flagReleaseTag)
	input := pipeline.ReleaseImagesInput{ImageRepository: cmd.String(flagImageRepository), ReleaseTag: scope, ReleasePlatforms: cmd.String(flagReleasePlatforms)}

	var plan pipeline.ReleaseImagesPlan
	if _, release := version.ParseSemverTag(scope); release && cmd.String("ref-type") == flagTag {
		plan, err = pipeline.PlanReleaseImages(containers, input)
	} else {
		source := pipeline.ImagePublication{Ref: scope, RefType: cmd.String("ref-type"), SHA: cmd.String(flagReleaseSHA)}
		plan, err = pipeline.PlanImagePublication(containers, input, source)
		scope = source.Scope()
	}

	if err != nil {
		return err
	}

	plan.Images[0].SignImage = new(in.SignImage)
	// Direct callers express build arguments as the same literal newline
	// list used by container build; no YAML or shell expansion is added.
	for i := range plan.Builds {
		plan.Builds[i].BuildArgs = in.BuildArgs
	}

	body, err := json.Marshal(plan)
	if err != nil {
		return err
	}

	if _, err := pipeline.ReadImageBuildPlan(string(body), cmd.String(flagImageRepository), scope); err != nil {
		return err
	}

	if in.SignImage && in.Method != "sigstore" && in.Method != "kms" {
		return fmt.Errorf("shared image signing requires sigstore or kms: %w", errs.ErrUsage)
	}

	sign, err := json.Marshal(map[string]any{"sign": map[string]any{"method": in.Method, "key": in.Key, "oidc_issuer": in.Issuer, "transparency": in.Transparency, "uses_key_secret": in.Key == "env://COSIGN_KEY"}})
	if err != nil {
		return err
	}

	for key, value := range map[string]string{"publication-scope": scope, "image-plan": string(body), "sign-plan": string(sign), "image-name": name, "image-reference": plan.Images[0].ImageRepository + ":" + plan.Images[0].FinalTagName} {
		if err := dep.OutputSink.Set(ctx, key, value); err != nil {
			return err
		}
	}

	return appconfig.EmitReleaseImagesOutputs(ctx, dep.OutputSink, plan)
}

func directPlannedContainer(name string, in directReleaseImageInputs) pipeline.PlannedContainer {
	tokens := listval.Tokens(in.ArtifactTypes)

	var kinds []projecttype.Type
	if len(tokens) > 0 {
		kinds = make([]projecttype.Type, 0, len(tokens))
	}

	for _, kind := range tokens {
		kinds = append(kinds, projecttype.Type(kind))
	}

	return pipeline.PlannedContainer{
		Name: name, ContainerFile: in.ContainerFile, Context: in.Context, Target: in.Target, Platforms: in.Platforms,
		BuildArgsString: in.BuildArgs, BuildSecrets: listval.Tokens(in.BuildSecrets), ArtifactTypes: kinds,
		EnableSLSA: in.SLSA, EnableAnalyzedContainerSBOM: in.SBOM, ScanSeverity: in.Severity,
		MavenArtifactName: in.MavenName, MavenWorkingDirectory: in.MavenDir, NPMArtifactName: in.NPMName,
		GradleArtifactName: in.GradleName, GradleWorkingDirectory: in.GradleDir, GoArtifactName: in.GoName, CargoArtifactName: in.CargoName,
		ExtractBinaryPaths: listval.Tokens(in.BinaryPaths),
	}
}
