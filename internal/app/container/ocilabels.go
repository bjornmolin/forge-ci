// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// OCIReleaseIdentityInput is the read-side identity predicate for release
// labels. Source is compared case-insensitively to tolerate forge owner-case
// drift while revision, version, and ref.name remain exact pins.
type OCIReleaseIdentityInput struct {
	Revision string
	Version  string
	RefName  string
	Source   string
}

// OCIImageLabelsRegistry is the registry surface needed to read image config
// labels without shelling out to skopeo/jq.
type OCIImageLabelsRegistry interface {
	Labels(ctx context.Context, ref string) (map[string]string, error)
}

// OCIReleaseIdentityMatches returns true when labelsJSON identifies the
// expected release identity.
func OCIReleaseIdentityMatches(labelsJSON string, in OCIReleaseIdentityInput) (bool, error) {
	var labels map[string]string
	if err := json.Unmarshal([]byte(labelsJSON), &labels); err != nil {
		return false, fmt.Errorf("parse OCI labels JSON: %w: %w", err, errs.ErrMalformedInput)
	}

	required := []struct {
		name  string
		value string
	}{
		{name: "revision", value: in.Revision},
		{name: "version", value: in.Version},
		{name: "ref name", value: in.RefName},
		{name: "source", value: in.Source},
	}
	for _, field := range required {
		if strings.TrimSpace(field.value) == "" {
			return false, fmt.Errorf("expected OCI release identity %s is empty: %w", field.name, errs.ErrUsage)
		}
	}

	return labels["org.opencontainers.image.revision"] == in.Revision &&
		labels["org.opencontainers.image.version"] == in.Version &&
		labels["org.opencontainers.image.ref.name"] == in.RefName &&
		strings.EqualFold(labels["org.opencontainers.image.source"], in.Source), nil
}
