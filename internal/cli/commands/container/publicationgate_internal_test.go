// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"testing"

	appenforcement "github.com/diggsweden/forge-ci/internal/app/enforcement"
	"github.com/diggsweden/forge-ci/internal/domain/enforcement"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/output"
)

// highFindingTrivy reports one HIGH finding with a fixed package at the path
// the scan asks Trivy to write, and answers the scan's `trivy version` query.
type highFindingTrivy struct{}

func (highFindingTrivy) RunInherit(_ context.Context, out, _ io.Writer, args ...string) (int, error) {
	if len(args) > 0 && args[0] == "version" {
		_, err := io.WriteString(out, `{"VulnerabilityDB":{"Version":2,"UpdatedAt":"2026-11-26T01:07:25Z"}}`)

		return 0, err
	}

	for index, arg := range args {
		if arg == "--output" && index+1 < len(args) {
			return 0, os.WriteFile(args[index+1], []byte(`{"ArtifactName":"img","Results":[{"Target":"debian","Vulnerabilities":[
{"VulnerabilityID":"CVE-H","PkgName":"git","InstalledVersion":"2.47","FixedVersion":"2.48","Severity":"HIGH"}]}]}`), 0o600)
		}
	}

	return 1, errors.New("fake trivy: no --output")
}

// The release-images gate blocks at the planned threshold, and the
// administrator's report-only policy overrides it.
func TestThresholdGateBlocksAtThePlannedThreshold(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		severity string
		enforced bool
		blocks   bool
	}{
		"default reports a fixable high":      {enforced: true},
		"CRITICAL reports a fixable high":     {severity: "CRITICAL", enforced: true},
		"HIGH blocks a fixable high":          {severity: "HIGH", enforced: true, blocks: true},
		"report-only overrides the threshold": {severity: "HIGH"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := appenforcement.WithAdmin(t.Context(), enforcement.Admin{enforcement.Vulnerabilities: strconv.FormatBool(tc.enforced)})

			err := thresholdGate(highFindingTrivy{}, output.Annotator{})(ctx, t.TempDir(), "linux/amd64", tc.severity)
			if blocked := errors.Is(err, errs.ErrValidation); blocked != tc.blocks || (!tc.blocks && err != nil) {
				t.Fatalf("err = %v, want blocking %v", err, tc.blocks)
			}
		})
	}
}
