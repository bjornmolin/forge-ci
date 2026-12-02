// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"encoding/json"
	"strings"
	"testing"
)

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
