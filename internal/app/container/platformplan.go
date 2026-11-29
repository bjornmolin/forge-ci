// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"fmt"
	"github.com/diggsweden/forge-ci/internal/domain/build"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/listval"
	"strings"
)

// PlatformLeg identifies a native build's platform and runner.
type PlatformLeg struct {
	Platform string `json:"platform"`
	Suffix   string `json:"suffix"`
}

func splitPlatforms(value string) ([]string, error) {
	var out []string

	for _, raw := range listval.Tokens(value) {
		platform := strings.TrimSpace(raw)
		if platform == "" {
			continue
		}

		if err := validateNativePlatform(platform); err != nil {
			return nil, err
		}

		out = append(out, platform)
	}

	if len(out) == 0 && strings.TrimSpace(value) == "" {
		out = append(out, build.DefaultPlatform)
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("platforms is empty: %w", errs.ErrUsage)
	}

	return out, nil
}

func validateNativePlatform(platform string) error {
	if !domaincontainer.IsNativePlatform(platform) {
		return fmt.Errorf("unsupported container platform %q: native builds currently support %s: %w", platform, strings.Join(domaincontainer.NativePlatforms(), " and "), errs.ErrValidation)
	}

	return nil
}

// PlatformSuffix names native artifact and cache outputs.
func PlatformSuffix(platform string) string {
	return strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(platform), "linux/"), "/", "-")
}
