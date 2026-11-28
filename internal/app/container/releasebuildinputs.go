// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

type releaseBuildInputsRecord struct {
	Parents   map[string]string `json:"parents"`
	SourceSHA string            `json:"sourceSHA"`
	Arch      string            `json:"arch"`
}

// FetchReleaseBuildInputs is the credential-holding half of image builds. It
// writes only run-scoped layouts, with no checkout or executable consumer code.
func FetchReleaseBuildInputs(ctx context.Context, registry RegistryInputReader, input SignerImageBuildArchInput, parents map[string]string, directory string) error {
	if err := pipeline.ValidateRegistryInputs(pipeline.ReleaseImageBuild{BuildArgs: strings.Join(input.BuildArgs, "\n"), RegistryInputs: parents}); err != nil {
		return err
	}

	if _, err := deriveSignerImageArch(input, false); err != nil {
		return err
	}

	// The directory is new, as the build's metadata directory is renewed,
	// and its missing parents are created as real directories: the build
	// reads <inputs-dir>/<name>-arch-<arch>, so a run fetches into that.
	if err := newBuildInputsDir(directory); err != nil {
		return err
	}

	for _, key := range registryInputKeys(parents) {
		if err := FetchRegistryInput(ctx, registry, parents[key], "linux/"+input.Arch, filepath.Join(directory, key)); err != nil {
			return fmt.Errorf("fetch image build input %s: %w", key, err)
		}
	}

	body, err := json.Marshal(releaseBuildInputsRecord{parents, input.SourceSHA, input.Arch})
	if err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(directory, "inputs.json"), body, 0o600)
}

// newBuildInputsDir creates directory, which must not exist yet, under its
// parents, creating those that are missing and refusing a link among them.
func newBuildInputsDir(directory string) error {
	root, err := pathsafe.MkdirRoot(filepath.Dir(directory), 0o700)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	return root.Mkdir(filepath.Base(directory), 0o700)
}

// StageReleaseBuildWithInputs consumes the fetch job's layouts without registry
// access. Every parent is verified before the first builder operation.
func StageReleaseBuildWithInputs(ctx context.Context, tool SignerImageTool, loader RegistryInputLoader, registry LayoutInspector, out io.Writer, input SignerImageBuildArchInput, parents map[string]string, directory string) (*SignerImageArchMetadata, error) {
	if err := CheckSignerImageBuilderIdentity(tool, input.BuilderMaterialID); err != nil {
		return nil, err
	}

	if err := pipeline.ValidateRegistryInputs(pipeline.ReleaseImageBuild{BuildArgs: strings.Join(input.BuildArgs, "\n"), RegistryInputs: parents}); err != nil {
		return nil, err
	}

	if input.AuthFile != "" {
		return nil, fmt.Errorf("prepared image builds must not receive registry credentials: %w", errs.ErrUsage)
	}

	derived, err := deriveSignerImageArch(input, false)
	if err != nil {
		return nil, err
	}

	body, err := cliio.ReadRegularFile(filepath.Join(directory, "inputs.json"))
	if err != nil {
		return nil, err
	}

	var prepared releaseBuildInputsRecord

	if err = json.Unmarshal(body, &prepared); err != nil {
		return nil, err
	}

	if prepared.SourceSHA != input.SourceSHA || prepared.Arch != input.Arch || !reflect.DeepEqual(prepared.Parents, parents) {
		return nil, fmt.Errorf("prepared registry inputs differ from admitted build policy: %w", errs.ErrValidation)
	}

	for _, key := range registryInputKeys(parents) {
		if _, err = VerifyRegistryInput(ctx, registry, parents[key], derived.Platform, filepath.Join(directory, key)); err != nil {
			return nil, fmt.Errorf("verify image build input %s: %w", key, err)
		}
	}

	arguments, err := importReleaseBuildParents(ctx, loader, registry, out, input.BuildArgs, parents, derived.Platform, directory)
	if err != nil {
		return nil, err
	}

	input.BuildArgs = arguments

	return StageSignerImageArch(ctx, tool, registry, out, input)
}

func importReleaseBuildParents(ctx context.Context, loader RegistryInputLoader, registry LayoutInspector, out io.Writer, buildArgs []string, parents map[string]string, platform, directory string) ([]string, error) {
	arguments := append([]string(nil), buildArgs...)

	for _, key := range registryInputKeys(parents) {
		if loader == nil {
			return nil, fmt.Errorf("native builder cannot import prepared registry inputs: %w", errs.ErrUsage)
		}

		local, importErr := ImportRegistryInput(ctx, registry, loader, out, parents[key], platform, filepath.Join(directory, key))
		if importErr != nil {
			return nil, importErr
		}

		found := false

		for index, argument := range arguments {
			if argument == key+"="+parents[key] {
				arguments[index] = key + "=" + local
				found = true
			}
		}

		if !found {
			return nil, fmt.Errorf("prepared parent has no matching build argument: %w", errs.ErrInvalidConfig)
		}
	}

	return arguments, nil
}

func registryInputKeys(parents map[string]string) []string {
	keys := make([]string, 0, len(parents))
	for key := range parents {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	return keys
}
