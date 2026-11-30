// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary_test

import (
	"errors"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/summary"
)

func TestParsePrerequisiteChecks_RefusesWhatTheReportCannotRead(t *testing.T) {
	t.Parallel()

	checks, err := summary.ParsePrerequisiteChecks([]byte(`{"version":1,"checks":[{"name":"token","result":"success"},{"name":"allowlist","result":"failure","reason":"no signer"}],"warnings":["w"]}`))
	if err != nil || len(checks.Failed()) != 1 || checks.Failed()[0].Name != "allowlist" {
		t.Fatalf("valid file: %v %+v", err, checks)
	}

	for name, data := range map[string]string{
		"version":   `{"version":2,"checks":[]}`,
		"nameless":  `{"version":1,"checks":[{"name":" ","result":"success"}]}`,
		"result":    `{"version":1,"checks":[{"name":"a","result":"passed"}]}`,
		"cancelled": `{"version":1,"checks":[{"name":"a","result":"cancelled"}]}`,
		"field":     `{"version":1,"checks":[],"extra":true}`,
		"syntax":    `{`,
	} {
		if _, err := summary.ParsePrerequisiteChecks([]byte(data)); !errors.Is(err, errs.ErrMalformedInput) {
			t.Errorf("%s: err = %v, want ErrMalformedInput", name, err)
		}
	}
}
