// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package security_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/security"
)

// trivy 0.76.1's `trivy version --format json` after a scan that read a Java
// archive.
const trivyVersionWithJava = `{"Version":"0.76.1","VulnerabilityDB":{"Version":2,"NextUpdate":"2026-11-27T01:07:25.616331684Z","UpdatedAt":"2026-11-26T01:07:25.616332095Z","DownloadedAt":"2026-11-26T05:50:43.38716046Z"},"JavaDB":{"Version":1,"NextUpdate":"2026-11-29T00:58:37Z","UpdatedAt":"2026-11-25T00:58:37Z","DownloadedAt":"2026-11-26T05:51:02Z"},"CheckBundle":{"Digest":"sha256:b591e9190cff4aa4e385b1a25bccfd9ecf178d3c77fd194e1410b7ce7e1df058"}}`

func TestParseTrivyDatabases_NamesEachDatabase(t *testing.T) {
	t.Parallel()

	dbs, err := security.ParseTrivyDatabases([]byte(trivyVersionWithJava))
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		"Trivy vulnerability DB v2, updated 2026-11-26T01:07:25Z",
		"Trivy Java DB v1, updated 2026-11-25T00:58:37Z",
	}
	if got := dbs.Lines(); !slices.Equal(got, want) {
		t.Fatalf("Lines() = %q, want %q", got, want)
	}

	dbs, err = security.ParseTrivyDatabases([]byte(`{"VulnerabilityDB":{"Version":2,"UpdatedAt":"2026-11-26T01:07:25Z"}}`))
	if err != nil || dbs.Java != nil || len(dbs.Lines()) != 1 {
		t.Fatalf("a scan without a Java archive: %+v, %v", dbs, err)
	}
}

// A verdict that cannot name its vulnerability database is not evidence.
func TestParseTrivyDatabases_RefusesAnUnnamedVulnerabilityDB(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"not JSON":       `Version: 0.76.1`,
		"no database":    `{"Version":"0.76.1"}`,
		"no version":     `{"VulnerabilityDB":{"UpdatedAt":"2026-11-26T01:07:25Z"}}`,
		"no update time": `{"VulnerabilityDB":{"Version":2}}`,
	} {
		if _, err := security.ParseTrivyDatabases([]byte(body)); !errors.Is(err, errs.ErrMalformedInput) {
			t.Errorf("%s: err = %v, want malformed input", name, err)
		}
	}
}

func TestTransforms_RecordTheDatabases(t *testing.T) {
	t.Parallel()

	dbs, err := security.ParseTrivyDatabases([]byte(trivyVersionWithJava))
	if err != nil {
		t.Fatal(err)
	}

	opts := security.Options{Databases: dbs}

	driver := security.TrivyToSARIF(sample(), opts).Runs[0].Tool.Driver
	if driver.Properties == nil {
		t.Fatal("SARIF driver records no databases")
	}

	if got, _ := driver.Properties.Properties["databases"].([]string); !slices.Equal(got, dbs.Lines()) {
		t.Errorf("SARIF databases = %v, want %q", driver.Properties.Properties["databases"], dbs.Lines())
	}

	scan := security.TrivyToGitLabContainer(sample(), opts).Scan

	got := make([]string, 0, len(scan.Messages))

	for _, message := range scan.Messages {
		if message.Level != "info" {
			t.Errorf("message level = %q, want info", message.Level)
		}

		got = append(got, message.Value)
	}

	if !slices.Equal(got, dbs.Lines()) {
		t.Errorf("GitLab scan.messages = %q, want %q", got, dbs.Lines())
	}

	// Without databases, the reports keep their former shape.
	if driver := security.TrivyToSARIF(sample(), security.Options{}).Runs[0].Tool.Driver; driver.Properties != nil {
		t.Errorf("SARIF driver properties without databases: %+v", driver.Properties)
	}

	body, err := json.Marshal(security.TrivyToGitLabContainer(sample(), security.Options{}))
	if err != nil {
		t.Fatal(err)
	}

	var raw struct {
		Scan map[string]json.RawMessage `json:"scan"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}

	if _, ok := raw.Scan["messages"]; ok {
		t.Errorf("GitLab scan.messages without databases: %s", body)
	}
}
