// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// oneDigest is a well-formed image digest the build tests share.
const oneDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// fakeBuilder records the request it was handed for either build path.
type fakeBuilder struct {
	got         container.BuildRequest
	builtLayout bool
	calls       int
	layout      string
}

func (f *fakeBuilder) Build(_ context.Context, req container.BuildRequest, _ io.Writer) error {
	f.got = req
	f.calls++

	return nil
}

func (f *fakeBuilder) BuildToLayout(_ context.Context, req container.BuildRequest, directory string, _ io.Writer) error {
	f.got = req
	f.layout = directory
	f.builtLayout = true
	f.calls++

	return nil
}

// TestBuildImage_HandsTheBuilderEveryInput pins that the request the builder
// receives carries every input it was given.
//
// The request is compared whole. It was checked five fields at a time with a
// condition that reported the whole struct, and the fields it did not name --
// build arguments and labels among them -- could have been dropped without
// failing anything, despite being the flags in the old name.
func TestBuildImage_HandsTheBuilderEveryInput(t *testing.T) {
	t.Parallel()

	builder := &fakeBuilder{}

	in := appcontainer.BuildImageInput{
		AuthFile:        "explicit-auth.json",
		Context:         ".",
		Containerfile:   "Containerfile",
		Target:          "build",
		Platform:        "linux/arm64",
		HostArch:        "arm64",
		BuildArgs:       []string{"VERSION=1.2.3"},
		Secrets:         []string{"id=db,src=/run/secrets/db"},
		Labels:          []string{"org.opencontainers.image.version=1.2.3"},
		SourceDateEpoch: "1700000000",
		CacheRepo:       "ghcr.io/org/buildcache",
		CachePush:       true,
		Mode:            container.BuildModeLoad,
		ImageRef:        "ghcr.io/org/repo",
	}

	if err := appcontainer.BuildImage(context.Background(), builder, io.Discard, in); err != nil {
		t.Fatal(err)
	}

	wantRequest := container.BuildRequest{
		AuthFile:        "explicit-auth.json",
		Context:         ".",
		Containerfile:   "Containerfile",
		Target:          "build",
		Platform:        "linux/arm64",
		BuildArgs:       []string{"VERSION=1.2.3"},
		Secrets:         []string{"id=db,src=/run/secrets/db"},
		Labels:          []string{"org.opencontainers.image.version=1.2.3"},
		SourceDateEpoch: "1700000000",
		CacheRepo:       "ghcr.io/org/buildcache",
		CachePush:       true,
		Mode:            container.BuildModeLoad,
		ImageRef:        "ghcr.io/org/repo",
	}
	if !reflect.DeepEqual(builder.got, wantRequest) {
		t.Errorf("build request =\n%+v\nwant\n%+v", builder.got, wantRequest)
	}
}

// TestBuildImage_InPlaceModesBuildInPlace covers the two modes that build in
// place: the image stays in local storage or a directory, never a layout.
func TestBuildImage_InPlaceModesBuildInPlace(t *testing.T) {
	t.Parallel()

	for name, in := range map[string]appcontainer.BuildImageInput{
		"load":  {Context: ".", Mode: container.BuildModeLoad, ImageRef: "local:verify"},
		"local": {Context: ".", Mode: container.BuildModeLocal, OutputDir: "out"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			builder := &fakeBuilder{}

			if err := appcontainer.BuildImage(context.Background(), builder, io.Discard, in); err != nil {
				t.Fatal(err)
			}

			if builder.calls != 1 || builder.builtLayout {
				t.Errorf("builder calls = %d, layout = %v; want one in-place build", builder.calls, builder.builtLayout)
			}
		})
	}
}

func TestBuildImage_RejectsInvalidRequestBeforeBuilding(t *testing.T) {
	t.Parallel()

	builder := &fakeBuilder{}

	// load mode without an image ref is a usage error caught before the builder runs.
	err := appcontainer.BuildImage(context.Background(), builder, io.Discard,
		appcontainer.BuildImageInput{Context: ".", Mode: container.BuildModeLoad})
	if !errors.Is(err, errs.ErrUsage) {
		t.Errorf("err = %v, want ErrUsage for load mode without image-ref", err)
	}

	if builder.calls != 0 {
		t.Errorf("builder calls = %d; want none", builder.calls)
	}
}

// A platform of another architecture than the host's would build under CPU
// emulation. Every mode refuses it before the builder runs, and an
// empty platform (Buildah's host default) remains a native build.
func TestBuildImage_RefusesAForeignPlatform(t *testing.T) {
	t.Parallel()

	for name, in := range map[string]appcontainer.BuildImageInput{
		"oci":          {Context: ".", Platform: "linux/arm64", HostArch: "amd64", Mode: container.BuildModeOCI, OutputDir: "layout"},
		"load":         {Context: ".", Platform: "linux/amd64", HostArch: "arm64", Mode: container.BuildModeLoad, ImageRef: "local:verify"},
		"unknown host": {Context: ".", Platform: "linux/amd64", Mode: container.BuildModeLoad, ImageRef: "local:verify"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			builder := &fakeBuilder{}

			err := appcontainer.BuildImage(context.Background(), builder, io.Discard, in)
			if !errors.Is(err, errs.ErrValidation) || !strings.Contains(err.Error(), "runner of that architecture") {
				t.Errorf("err = %v, want a validation refusal naming the native-runner remedy", err)
			}

			if builder.calls != 0 {
				t.Errorf("builder calls = %d; want none", builder.calls)
			}
		})
	}
}
