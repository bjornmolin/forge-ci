// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestImageExtractionStep_UsesRetainedBytesWithoutABuilder(t *testing.T) {
	t.Parallel()
	box, env := engineSandbox(t, "image-file-extraction", map[string]string{"buildah": "#!/bin/sh\nexit 99\n", "docker": "#!/bin/sh\nexit 99\n"})

	var buffer bytes.Buffer

	archive := tar.NewWriter(&buffer)

	const expected = "executable bytes from the retained image"
	if err := archive.WriteHeader(&tar.Header{Name: "usr/bin/tool", Mode: 0o755, Size: int64(len(expected))}); err != nil {
		t.Fatal(err)
	}

	if _, err := archive.Write([]byte(expected)); err != nil {
		t.Fatal(err)
	}

	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}

	image, err := mutate.AppendLayers(empty.Image, static.NewLayer(buffer.Bytes(), types.OCIUncompressedLayer))
	if err != nil {
		t.Fatal(err)
	}

	root, err := layout.Write(filepath.Join(box.root, "image-layout"), empty.Index)
	if err != nil {
		t.Fatal(err)
	}

	if err = root.AppendImage(image); err != nil {
		t.Fatal(err)
	}

	got := box.run(`forge-ci container layout extract-files --layout-dir image-layout --paths /usr/bin/tool --output-dir extracted-binaries`, env...)
	if got.status != 0 {
		t.Fatalf("image extraction step failed: %d\n%s\n%s", got.status, got.stdout, got.stderr)
	}

	body, err := os.ReadFile(filepath.Join(box.root, "extracted-binaries", "tool"))
	if err != nil || string(body) != expected {
		t.Fatalf("workflow extracted different bytes: %q %v", body, err)
	}
}

func TestForgejoBehavior_ImageExtractionModeAdmission(t *testing.T) {
	t.Parallel()

	admission := jobStep(t, ".github/workflows/publish-container.yml", "prep", "Plan shared native publication")
	for _, test := range []struct {
		name, paths string
		accepted    bool
	}{
		{"path traversal", "../usr/bin/tool", false},
		{"retained image", "/usr/bin/tool", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			box, env := engineSandbox(t, "image-mode", nil)

			input, err := json.Marshal(map[string]any{"binary-paths": test.paths, "container-file": "Containerfile", "context": ".", "platforms": "linux/amd64"})
			if err != nil {
				t.Fatal(err)
			}

			got := box.run(admission.Run, append(env, "DIRECT_POLICY="+string(input), "IMAGE_REPOSITORY=registry.example/org/app", "RELEASE_TAG=v1.2.3", "REF_TYPE=tag", "RELEASE_SHA="+strings.Repeat("a", 40), "RELEASE_PLATFORMS=", "FORGE_CI_PROVIDER=local")...)
			if (got.status == 0) != test.accepted {
				t.Fatalf("status=%d accepted=%v stderr=%s", got.status, test.accepted, got.stderr)
			}
		})
	}
}
