// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package security_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	appsecurity "github.com/diggsweden/forge-ci/internal/app/security"
	"github.com/diggsweden/forge-ci/internal/domain/security"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"
)

func TestGeneratedContainerReportsMatchPinnedGitLabSchema(t *testing.T) {
	t.Setenv("SOURCE_DATE_EPOCH", "1767225600")
	require.Equal(t, "15.2.1", security.GitLabSchemaVersion)

	body, err := os.ReadFile("testdata/gitlab-15.2.1/container-scanning-report-format.json")
	require.NoError(t, err)
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	require.NoError(t, err)

	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(jsonschema.SchemeURLLoader{}) // No network or filesystem resolution.
	require.NoError(t, compiler.AddResource("container.json", document))
	schema, err := compiler.Compile("container.json")
	require.NoError(t, err)

	for _, tc := range []struct {
		name, metadata, url, wantOS string
		clean                       bool
	}{
		{name: "clean", clean: true},
		{name: "scratch language finding", wantOS: "unknown"},
		{name: "distribution with advisory", metadata: `,"Metadata":{"OS":{"Family":"alpine","Name":"3.22"}}`, url: "https://example.org/CVE-2026-1234", wantOS: "alpine 3.22"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			input, output := filepath.Join(dir, "trivy.json"), filepath.Join(dir, "gitlab.json")

			findings := `{"VulnerabilityID":"CVE-2026-1234","PkgName":"example","InstalledVersion":"1.0","Severity":"CRITICAL","PrimaryURL":"` + tc.url + `"}`
			if tc.clean {
				findings = ""
			}

			raw := `{"Results":[{"Target":"app","Vulnerabilities":[` + findings + `]}]` + tc.metadata + `}`
			require.NoError(t, os.WriteFile(input, []byte(raw), 0o600))
			_, err := appsecurity.TrivyToGitLabContainer(appsecurity.TransformInput{InputPath: input, OutputPath: output, ImageRef: "registry.example/app:staging-v1-amd64"})
			require.NoError(t, err)
			body, err := os.ReadFile(output)
			require.NoError(t, err)
			instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
			require.NoError(t, err)
			require.NoError(t, schema.Validate(instance))

			var report security.GitLabReport
			require.NoError(t, json.Unmarshal(body, &report))

			if tc.clean {
				require.Empty(t, report.Vulnerabilities)

				return
			}

			require.Len(t, report.Vulnerabilities, 1)
			require.Equal(t, tc.wantOS, report.Vulnerabilities[0].Location.OperatingSystem)
			require.Equal(t, tc.url, report.Vulnerabilities[0].Identifiers[0].URL)

			// Prove the upstream schema rejects both regressions, rather than
			// merely accepting JSON or a report with no findings.
			finding := instance.(map[string]any)["vulnerabilities"].([]any)[0].(map[string]any)
			location := finding["location"].(map[string]any)
			delete(location, "operating_system")
			require.Error(t, schema.Validate(instance))

			location["operating_system"] = tc.wantOS
			identifier := finding["identifiers"].([]any)[0].(map[string]any)
			identifier["url"] = ""

			require.Error(t, schema.Validate(instance))
		})
	}
}
