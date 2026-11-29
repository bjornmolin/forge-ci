// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/buildah"
	"github.com/diggsweden/forge-ci/internal/adapters/kaniko"
	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

func TestBootstrapRuntimeIsAnExplicitKanikoCLIContract(t *testing.T) {
	t.Setenv("KANIKO_DIR", "/untrusted/kaniko-bootstrap")

	for _, explicit := range []bool{false, true} {
		cmd := &cli.Command{Name: "build", Flags: imageBuilderFlags(), Action: func(_ context.Context, cmd *cli.Command) error {
			builder, err := imageBuilderFromCmd(cmd)
			require.NoError(t, err)

			adapter := builder.(*kaniko.Adapter)
			if explicit {
				require.Equal(t, "/kaniko-bootstrap", adapter.BootstrapRuntimeDir)
			} else {
				require.Empty(t, adapter.BootstrapRuntimeDir)
			}

			return nil
		}}

		args := []string{"build", "--image-builder", "kaniko", "--kaniko-executor", "/kaniko-bootstrap/executor"}
		if explicit {
			args = append(args, "--kaniko-bootstrap-runtime-dir", "/kaniko-bootstrap")
		}

		require.NoError(t, cmd.Run(t.Context(), args))
	}

	cmd := &cli.Command{Name: "build", Flags: imageBuilderFlags(), Action: func(_ context.Context, cmd *cli.Command) error {
		_, err := imageBuilderFromCmd(cmd)

		return err
	}}
	require.ErrorContains(t, cmd.Run(t.Context(), []string{"build", "--image-builder", "buildah", "--kaniko-bootstrap-runtime-dir", "/kaniko-bootstrap"}), "requires kaniko")
}

func TestNewImageBuilder_SelectsTheAdapterByName(t *testing.T) {
	t.Parallel()

	defaultBuilder, err := newImageBuilder("", "")
	require.NoError(t, err)
	require.IsType(t, &buildah.Adapter{}, defaultBuilder, "the default is Buildah")

	named, err := newImageBuilder("Buildah", "")
	require.NoError(t, err)
	require.IsType(t, &buildah.Adapter{}, named)

	kan, err := newImageBuilder("kaniko", "/opt/kaniko/executor")
	require.NoError(t, err)
	require.Equal(t, &kaniko.Adapter{Executor: "/opt/kaniko/executor", Filesystem: ociregistry.NewAnonymous()}, kan)

	_, err = newImageBuilder("docker", "")
	require.ErrorIs(t, err, errs.ErrUsage)
}

func TestImageBuilderIdentity_UsesTheSelectedAdapterExecutable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "builder")
	body := []byte("#!/bin/sh\nexit 99\n")
	require.NoError(t, os.WriteFile(binary, body, 0o700))
	expected := fmt.Sprintf("%x", sha256.Sum256(body))

	for kind, builder := range map[string]imageBuilder{
		"buildah": &buildah.Adapter{Bin: binary},
		"kaniko":  &kaniko.Adapter{Executor: binary},
	} {
		identity, err := builder.Identity()
		require.NoError(t, err)
		require.Equal(t, kind, identity.Kind)
		require.Equal(t, expected, identity.SHA256)
	}
}
