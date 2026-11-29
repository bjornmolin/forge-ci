// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/stretchr/testify/require"
)

func TestMountBuildSecrets_PrivateUniqueDeclaredFilesAndCleanup(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()

	var previous string

	for range 2 {
		mounts, remove, err := appcontainer.MountBuildSecrets(parent, []string{"DB_PASSWORD", "API_TOKEN"}, `{"DB_PASSWORD":"pw-value","API_TOKEN":"tok-value","EXTRA":"ignored"}`)
		require.NoError(t, err)
		t.Cleanup(remove)
		require.Len(t, mounts, 2)
		dir := filepath.Dir(strings.SplitN(mounts[0], ",src=", 2)[1])
		require.Equal(t, parent, filepath.Dir(dir))
		require.NotEqual(t, previous, dir)
		previous = dir
		info, err := os.Stat(dir)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o700), info.Mode().Perm())

		for name, value := range map[string]string{"db_password": "pw-value", "api_token": "tok-value"} {
			path := filepath.Join(dir, name)
			body, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, value, string(body))

			info, err := os.Stat(path)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		}

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, 2)
		require.Equal(t, []string{"id=db_password,src=" + filepath.Join(dir, "db_password"), "id=api_token,src=" + filepath.Join(dir, "api_token")}, mounts)
		remove()
		require.NoDirExists(t, dir)
	}

	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Empty(t, entries)

	mounts, remove, err := appcontainer.MountBuildSecrets(parent, nil, "not JSON")
	require.NoError(t, err)
	require.Empty(t, mounts)
	remove()
}

func TestBuildSecrets_RefusalsBeforeWritingOrMasking(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t-canary-value"
	for name, tc := range map[string]struct {
		names          []string
		envelope, want string
		kind           error
	}{
		"empty":        {[]string{"DB_PASSWORD"}, "", "FORGE_CI_BUILD_SECRETS_JSON", errs.ErrMissingInput},
		"missing key":  {[]string{"DB_PASSWORD", "API_TOKEN"}, `{"DB_PASSWORD":"` + secret + `"}`, "API_TOKEN", errs.ErrInvalidConfig},
		"truncated":    {[]string{"DB_PASSWORD"}, `{"DB_PASSWORD":"` + secret, "{name: value}", errs.ErrInvalidConfig},
		"array":        {[]string{"DB_PASSWORD"}, `["` + secret + `"]`, "{name: value}", errs.ErrInvalidConfig},
		"string":       {[]string{"DB_PASSWORD"}, `"` + secret + `"`, "{name: value}", errs.ErrInvalidConfig},
		"number":       {[]string{"DB_PASSWORD"}, `{"DB_PASSWORD":1234}`, "{name: value}", errs.ErrInvalidConfig},
		"object":       {[]string{"DB_PASSWORD"}, `{"DB_PASSWORD":{"value":"` + secret + `"}}`, "{name: value}", errs.ErrInvalidConfig},
		"value list":   {[]string{"DB_PASSWORD"}, `{"DB_PASSWORD":["` + secret + `"]}`, "{name: value}", errs.ErrInvalidConfig},
		"trailing":     {[]string{"DB_PASSWORD"}, `{"DB_PASSWORD":"` + secret + `"} extra`, "{name: value}", errs.ErrInvalidConfig},
		"null":         {[]string{"DB_PASSWORD"}, `null`, `does not contain key "DB_PASSWORD"`, errs.ErrInvalidConfig},
		"null value":   {[]string{"DB_PASSWORD"}, `{"DB_PASSWORD":null}`, `does not contain key "DB_PASSWORD"`, errs.ErrInvalidConfig},
		"empty object": {[]string{"DB_PASSWORD"}, `{}`, `does not contain key "DB_PASSWORD"`, errs.ErrInvalidConfig},
		"repeated":     {[]string{"DB_PASSWORD", "DB_PASSWORD"}, `{"DB_PASSWORD":"` + secret + `"}`, "declared more than once", errs.ErrInvalidConfig},
		"path":         {[]string{"../KEY"}, `{"../KEY":"` + secret + `"}`, "not a valid env-var name", errs.ErrInvalidConfig},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent := t.TempDir()
			mounts, remove, err := appcontainer.MountBuildSecrets(parent, tc.names, tc.envelope)
			require.ErrorIs(t, err, tc.kind)
			require.Contains(t, err.Error(), tc.want)
			require.NotContains(t, err.Error(), secret)
			require.Nil(t, mounts)
			require.Nil(t, remove)
			require.ErrorIs(t, appcontainer.CheckBuildSecrets(tc.names, tc.envelope), tc.kind)

			var log bytes.Buffer
			require.ErrorIs(t, appcontainer.MaskBuildSecrets(&log, tc.names, tc.envelope), tc.kind)
			require.Empty(t, log.String())

			entries, err := os.ReadDir(parent)
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}

func TestMountBuildSecrets_RejectsSymlinkedParent(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(parent, link))
	_, _, err := appcontainer.MountBuildSecrets(link, []string{"A"}, `{"A":"value"}`)
	require.ErrorIs(t, err, errs.ErrValidation)
	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestMountBuildSecrets_LateWriteFailureRemovesEverySecret(t *testing.T) {
	t.Parallel()
	// Valid declared names, but the second exceeds the filesystem's component
	// length limit. The first file is written before the second open fails.
	longName := strings.Repeat("A", 256)
	names := []string{"FIRST", longName}
	body, err := json.Marshal(map[string]string{"FIRST": "first-canary", longName: "second-canary"})
	require.NoError(t, err)
	require.NoError(t, appcontainer.CheckBuildSecrets(names, string(body)))
	parent := t.TempDir()
	mounts, remove, err := appcontainer.MountBuildSecrets(parent, names, string(body))
	require.Error(t, err)
	require.Contains(t, err.Error(), "write ")
	require.Contains(t, err.Error(), strings.ToLower(longName))
	require.NotContains(t, err.Error(), "canary")
	require.Nil(t, mounts)
	require.Nil(t, remove)

	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Empty(t, entries, "partial materialization must remove the first secret too")
}

// secretReadingTool reads the actual mount files while the build runs.
type secretReadingTool struct {
	stagingSignerTool

	seen map[string]string
}

func (tool *secretReadingTool) BuildSignerImage(ctx context.Context, req domaincontainer.SignerImageBuildToolRequest, out io.Writer) error {
	tool.seen = map[string]string{}

	for _, mount := range req.Secrets {
		id, src, _ := strings.Cut(strings.TrimPrefix(mount, "id="), ",src=")

		body, err := os.ReadFile(src)
		if err != nil {
			return err
		}

		tool.seen[id] = string(body)
	}

	return tool.stagingSignerTool.BuildSignerImage(ctx, req, out)
}

func TestMountBuildSecrets_ReachTheBuildAloneAndNeverTheLayout(t *testing.T) {
	const secret = "fake-secret-7f3a9c"

	t.Chdir(t.TempDir())
	parent := t.TempDir()
	mounts, remove, err := appcontainer.MountBuildSecrets(parent, []string{"PRIVATE_TOKEN"}, `{"PRIVATE_TOKEN":"`+secret+`","OTHER":"x"}`)
	require.NoError(t, err)
	t.Cleanup(remove)
	require.Len(t, mounts, 1)
	require.True(t, strings.HasPrefix(mounts[0], "id=private_token,src="+parent+string(filepath.Separator)), mounts[0])

	tool := &secretReadingTool{}
	tool.t = t

	var log bytes.Buffer

	_, err = appcontainer.StageSignerImageArch(t.Context(), tool, ociregistry.NewAnonymous(), &log, appcontainer.SignerImageBuildArchInput{
		Arch: "amd64", HostArch: "amd64", SourceSHA: strings.Repeat("b", 40), ServerURL: "https://registry.example", Repository: "org/image",
		BuildArgs: []string{"A=1"}, Secrets: mounts,
	})
	require.NoError(t, err)
	remove()
	require.Equal(t, map[string]string{"private_token": secret}, tool.seen)
	request := tool.buildReqs[0]
	require.Equal(t, mounts, request.Secrets)
	require.NotContains(t, strings.Join(slices.Concat(request.BuildArgs, request.Labels), "\n"), secret)
	require.NotContains(t, log.String(), secret)

	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Empty(t, entries)
	require.NoError(t, filepath.WalkDir(".", func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}

		body, readErr := os.ReadFile(path)
		require.NoError(t, readErr)
		require.NotContains(t, string(body), secret, "%s holds the secret", path)

		return nil
	}))
	require.FileExists(t, "image-arch-amd64/layout/index.json")
}

func TestMaskBuildSecrets_MasksEachLineOfTheDeclaredValues(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	require.NoError(t, appcontainer.MaskBuildSecrets(&out, []string{"KEY"}, `{"KEY":"line-1\n\n50%\r\n","OTHER":"undeclared"}`))
	require.Equal(t, "::add-mask::line-1\n::add-mask::50%25\n", out.String())
	out.Reset()
	require.NoError(t, appcontainer.MaskBuildSecrets(&out, nil, ""))
	require.Empty(t, out.String())
	require.ErrorIs(t, appcontainer.MaskBuildSecrets(&out, []string{"KEY"}, `{}`), errs.ErrInvalidConfig)
}
