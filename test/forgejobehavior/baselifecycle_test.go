// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A stage of siblings is authenticated whole, each flavor at the ref its
// promotion returned, before any evidence leaves the job.
func TestBaseLifecycle_ExposesEvidenceOnlyAfterExactAuthentication(t *testing.T) {
	t.Parallel()

	run := workflowStep(t, "base-image-lifecycle.yml", "authenticate", "Authenticate promoted bases").Run
	for _, mode := range []string{"success", "missing-promoted", "missing-ledger", "missing-token", "login-failure", "verification-failure", "cleanup-failure"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			box := newSandbox(t, "base-lifecycle")
			box.write(".engine/bin/forge-ci", `#!/usr/bin/env bash
set -euo pipefail
test -z "${REGISTRY_TOKEN:-}"
case "$1 $2" in
'container login')
  test "$(cat)" = fixture-token
  test "$MODE" != login-failure || exit 73
  ;;
'container base-images')
  if [ "$3" = cleanup ]; then
    # The candidate goes with the token that pushed it, from the ledger
    # publication returned, after authentication.
    test "${FORGEJO_TOKEN:-}" = fixture-token
    test -s "${SIGNER_WORKSPACE:?}/parent-authenticated"
    args=" $* "
    case "${args}" in *" --ledger ${SIGNER_WORKSPACE}/base-images.ledger.json "*) ;; *) exit 98 ;; esac
    case "${args}" in *" --expected-repository registry.example/owner/base "*) ;; *) exit 98 ;; esac
    case "${args}" in *" --auth-file ${SIGNER_WORKSPACE}/registry-auth.json "*) ;; *) exit 98 ;; esac
    test "$(cat "${SIGNER_WORKSPACE}/base-images.ledger.json")" = '[{"flavor":"go"},{"flavor":"java"}]'
    test "$MODE" != cleanup-failure || exit 75
    exit 0
  fi
  test -z "${FORGEJO_TOKEN:-}"
  test "$3" = authenticate-promoted
  test "$4" = --auth-file
  test "$6" = --promoted-json
  test "$7" = "${PROMOTED_JSON:?}"
  test "$8" = --base-inputs-json
  test "$9" = "${BASE_INPUTS_JSON:?}"
  test "$MODE" != verification-failure || exit 74
  printf 'yes\n' >"${SIGNER_WORKSPACE:?}/parent-authenticated"
  printf '%s\n' '{"go":{"ref":"authenticated-go","input_id":"go-id"},"java":{"ref":"authenticated-java","input_id":"java-id"}}'
  ;;
*) exit 99 ;;
esac
`, 0o700)

			for _, dir := range []string{"private", "consumer"} {
				if err := os.Mkdir(filepath.Join(box.root, dir), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			promoted := `[{"flavor":"go","ref":"registry.example/owner/base@sha256:` + strings.Repeat("a", 64) +
				`"},{"flavor":"java","ref":"registry.example/owner/base@sha256:` + strings.Repeat("b", 64) + `"}]`
			ledger, token := `[{"flavor":"go"},{"flavor":"java"}]`, "fixture-token"

			switch mode {
			case "missing-promoted":
				promoted = ""
			case "missing-ledger":
				ledger = ""
			case "missing-token":
				token = ""
			}

			out := filepath.Join(box.root, "output")
			box.write("output", "", 0o600)
			got := box.run(run, "STAGE_REQUIRED=true", "HELPERS_DIR="+box.root, "SIGNER_WORKSPACE="+filepath.Join(box.root, "private"),
				"CONSUMER_WORKSPACE="+filepath.Join(box.root, "consumer"), "MODE="+mode, "FORGEJO_OUTPUT="+out,
				"TRUSTED_KEY_INPUT=fixture-key", "TRUSTED_KEY_SHA256_INPUT=fixture-digest", "PROMOTED_JSON="+promoted, "LEDGER_JSON="+ledger,
				`BASE_INPUTS_JSON=[{"flavor":"go","base_input_id":"go-id"},{"flavor":"java","base_input_id":"java-id"}]`,
				"EXPECTED_REPOSITORY=registry.example/owner/base", "FORGEJO_SERVER=https://forge.example", "FORGEJO_REPO=owner/app",
				"REGISTRY_USER=owner", "REGISTRY_TOKEN="+token)

			body, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}

			switch mode {
			case "success":
				want := "ledger_json=" + ledger + "\nparent_bases_json=" +
					`{"go":{"ref":"authenticated-go","input_id":"go-id"},"java":{"ref":"authenticated-java","input_id":"java-id"}}` + "\n"
				if got.status != 0 || string(body) != want {
					t.Fatalf("status=%d output=%s stderr=%s", got.status, body, got.stderr)
				}
			case "cleanup-failure":
				// The base is authenticated; a cleanup that fails still fails
				// the job, so the caller's completion does not run.
				if got.status == 0 {
					t.Fatal("a failed staging cleanup passed")
				}
			default:
				if got.status == 0 || len(body) != 0 {
					t.Fatalf("%s exposed unverified output: status=%d output=%s", mode, got.status, body)
				}
			}

			if strings.Contains(got.stdout+got.stderr, "fixture-token") {
				t.Fatal("credential escaped into diagnostics")
			}
		})
	}
}
