// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package bootstrap

import (
	"os"
	"regexp"
	"testing"
)

// The bootstrap jobs install jq with install-jq.sh before the signer image
// exists; the image then carries its own. Both are one pin.
func TestJQPinMatchesTheSignerImage(t *testing.T) {
	t.Parallel()

	script, err := os.ReadFile("install-jq.sh")
	if err != nil {
		t.Fatal(err)
	}

	containerfile, err := os.ReadFile("../../containers/signer/Containerfile")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ script, image string }{
		{`readonly JQ_VERSION="([^"]+)"`, `(?m)^ARG JQ_VERSION=(\S+)$`},
		{`readonly JQ_SHA256_LINUX_AMD64="([^"]+)"`, `(?m)^ARG JQ_SHA256_AMD64=(\S+)$`},
		{`readonly JQ_SHA256_LINUX_ARM64="([^"]+)"`, `(?m)^ARG JQ_SHA256_ARM64=(\S+)$`},
	} {
		own := regexp.MustCompile(tc.script).FindSubmatch(script)
		image := regexp.MustCompile(tc.image).FindSubmatch(containerfile)

		if own == nil || image == nil {
			t.Fatalf("pin %s or %s not found", tc.script, tc.image)
		}

		if string(own[1]) != string(image[1]) {
			t.Errorf("install-jq.sh pins %s, the signer image %s", own[1], image[1])
		}
	}
}
