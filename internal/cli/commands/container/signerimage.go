// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/cli/regflags"
	"github.com/urfave/cli/v3"
	"strings"
)

// Shared native builds and snapshot builds use a destination-bound publisher.
type signerImageTool struct{ imageBuilder }

func multiarchImageParamFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "repository-suffix", Sources: cli.EnvVars("IMAGE_REPOSITORY_SUFFIX"), Usage: "suffix for the derived image repository; unused with image-repository"},
		&cli.StringFlag{Name: flagImageRepository, Sources: cli.EnvVars("IMAGE_REPOSITORY"), Usage: "expected full destination OCI repository"},
		&cli.StringFlag{Name: "tag-prefix", Sources: cli.EnvVars("IMAGE_TAG_PREFIX"), Usage: "prefix prepended to the source-SHA tag"},
		&cli.StringFlag{Name: flagTag, Usage: "expected candidate tag name"},
		&cli.StringFlag{Name: flagName, Value: "image", Sources: cli.EnvVars("IMAGE_METADATA_NAME"), Usage: "planned image name"},
	}
}
func multiarchImageArchsFlag() cli.Flag {
	return &cli.StringFlag{Name: flagArchs, Value: "amd64\narm64", Sources: cli.EnvVars("IMAGE_ARCHS"), Usage: "newline-separated expected native architectures"}
}
func signerImageSourceFlags() []cli.Flag {
	return []cli.Flag{
		regflags.AuthFile(regflags.AuthFileOpts{Env: "FORGE_CI_IMAGE_AUTH_FILE", Usage: "registry authentication for trusted fetch/publication operations"}),
		&cli.StringFlag{Name: flagSourceSHA, Sources: cli.EnvVars("SOURCE_SHA"), Usage: "expected full source commit"},
		&cli.StringFlag{Name: flagServerURL, Sources: cienv.ServerURL(), Usage: "source forge URL"},
		&cli.StringFlag{Name: flagRepository, Sources: cienv.Repository(), Usage: "source owner/repository"},
	}
}
func splitSignerLines(raw string) []string {
	var out []string

	for line := range strings.SplitSeq(raw, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}

	return out
}
