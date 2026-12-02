// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/fakeoutputsink"
)

func TestResolveMetadata_OverrideName(t *testing.T) {
	t.Parallel()
	sink := fakeoutputsink.New(t)

	var stderr bytes.Buffer

	err := apprelease.ResolveMetadata(context.Background(), sink, &stderr, apprelease.ResolveMetadataInput{
		Version: "v1.2.3", Repository: "owner/repo", ArtifactName: "custom",
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := sink.Single("project-name"); got != "custom" {
		t.Errorf("project-name = %q", got)
	}

	if got := sink.Single("version"); got != "v1.2.3" {
		t.Errorf("version = %q", got)
	}

	if got := sink.Single("version-no-v"); got != "1.2.3" {
		t.Errorf("version-no-v = %q", got)
	}

	if !strings.Contains(stderr.String(), "Using artifact name: custom") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestResolveMetadata_DerivesFromRepo(t *testing.T) {
	t.Parallel()
	sink := fakeoutputsink.New(t)

	var stderr bytes.Buffer

	err := apprelease.ResolveMetadata(context.Background(), sink, &stderr, apprelease.ResolveMetadataInput{
		Version: "1.0.0", Repository: "group/sub/myproject",
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := sink.Single("project-name"); got != "myproject" {
		t.Errorf("project-name = %q", got)
	}

	if got := sink.Single("version-no-v"); got != "1.0.0" {
		t.Errorf("version-no-v = %q (no leading v to strip)", got)
	}

	if !strings.Contains(stderr.String(), "Using repository name: myproject") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestResolveMetadata_RequiresVersionAndRepo(t *testing.T) {
	t.Parallel()

	sink := fakeoutputsink.New(t)
	if err := apprelease.ResolveMetadata(context.Background(), sink, &bytes.Buffer{}, apprelease.ResolveMetadataInput{
		Repository: "owner/repo",
	}); !errors.Is(err, errs.ErrUsage) || !strings.Contains(err.Error(), "version is required") {
		t.Errorf("missing version err = %v, want ErrUsage", err)
	}

	if err := apprelease.ResolveMetadata(context.Background(), sink, &bytes.Buffer{}, apprelease.ResolveMetadataInput{
		Version: "v1.0.0",
	}); !errors.Is(err, errs.ErrUsage) || !strings.Contains(err.Error(), "repository is required") {
		t.Errorf("missing repository err = %v, want ErrUsage", err)
	}
}
