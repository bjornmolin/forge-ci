// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"
)

func TestEndpointsRoad_IsTheOneRoadTheHostsAreOn(t *testing.T) {
	t.Parallel()

	endpoint := func(name, host string) labcontract.Endpoint {
		return labcontract.Endpoint{Name: labcontract.EndpointName(name), APIBaseURL: "https://" + host + "/api/v4"}
	}

	for _, test := range []struct {
		endpoints map[string]labcontract.Endpoint
		road      string
	}{
		{map[string]labcontract.Endpoint{"gitlab": endpoint("gitlab", "gitlab.compose.forgelab:8443"), "forgejo": endpoint("forgejo", "forgejo.compose.forgelab:8443")}, "compose"},
		{map[string]labcontract.Endpoint{"forgejo": endpoint("arbinel", "arbinel.k3s.forgelab")}, "k3s"},
		{map[string]labcontract.Endpoint{"gitlab": endpoint("gitlab", "gitlab.compose.forgelab"), "forgejo": endpoint("forgejo", "forgejo.k3s.forgelab")}, ""},
		{map[string]labcontract.Endpoint{"gitlab": endpoint("gitlab", "gitlab.example.org")}, ""},
		{map[string]labcontract.Endpoint{}, ""},
	} {
		road, err := endpointsRoad(test.endpoints)
		if road != test.road || (test.road == "") != (err != nil) {
			t.Fatalf("%v: road %q, err %v; want %q", test.endpoints, road, err, test.road)
		}
	}
}

// The refusal quotes what Forge Lab failed, each filesystem with its free
// GiB and the floor, and leaves out what passed.
func TestVerifyFullReleaseHeadroom_QuotesForgeLabsFailures(t *testing.T) {
	bin := t.TempDir()
	report := `shared:
  ok    git found
  WARN  Forge Lab data root disk headroom: 70 GiB free on /data
        -> thin for a full release run; 96 GiB or more is comfortable

compose road (port 8443):
  FAIL  Podman graph storage disk headroom: 47 GiB free on /graph
        -> a full release run can write tens of GiB and needs 64 GiB free here; free space on this filesystem before starting one
  ok    lab CA is trusted by the system store
`

	if err := os.WriteFile(filepath.Join(bin, "report"), []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}

	script := "#!/bin/sh\n" +
		`test "$*" = 'host verify --full-release compose' || exit 2` + "\n" +
		`cat "$(dirname "$0")/report"; exit "${FAKE_STATUS:-1}"` + "\n"
	if err := os.WriteFile(filepath.Join(bin, "forge-labctl"), []byte(script), 0o700); err != nil { //nolint:gosec // G306: the fake must be executable.
		t.Fatal(err)
	}

	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

	_, err := verifyFullReleaseHeadroom(t.Context(), "compose")
	if err == nil {
		t.Fatal("a failed check was accepted")
	}

	for _, want := range []string{
		"a run of the full set needs Forge Lab's full-release host check to pass",
		"forge-labctl host verify --full-release compose failed:",
		"FAIL  Podman graph storage disk headroom: 47 GiB free on /graph",
		"needs 64 GiB free here",
		"nothing was built or started",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal lacks %q:\n%v", want, err)
		}
	}

	if strings.Contains(err.Error(), "data root") || strings.Contains(err.Error(), "lab CA") {
		t.Fatalf("refusal quotes findings that did not fail:\n%v", err)
	}

	t.Setenv("FAKE_STATUS", "0")

	if fact, err := verifyFullReleaseHeadroom(t.Context(), "compose"); err != nil || !strings.Contains(fact, "passed") {
		t.Fatalf("a passed check: %q, %v", fact, err)
	}

	if _, err := verifyFullReleaseHeadroom(t.Context(), "k3s"); err == nil || !strings.Contains(err.Error(), "update forge-labctl") {
		t.Fatalf("a refused request: %v", err)
	}

	t.Setenv("PATH", t.TempDir())

	if _, err := verifyFullReleaseHeadroom(t.Context(), "compose"); err == nil || !strings.Contains(err.Error(), "forge-labctl is not on PATH") {
		t.Fatalf("a missing forge-labctl: %v", err)
	}
}
