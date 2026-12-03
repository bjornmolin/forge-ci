// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package validate

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/diggsweden/forge-ci/internal/domain/enforcement"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/output"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// found renders findings as file:line job rule token, for comparison.
func found(findings []restrictedFinding) []string {
	lines := make([]string, 0, len(findings))
	for _, finding := range findings {
		lines = append(lines, fmt.Sprintf("%s:%d %s %s %s", finding.file, finding.line, finding.job, finding.rule.id, finding.token))
	}

	return lines
}

// scanOne scans one file as a run outside any forge does, which reads every
// forge's workflow files.
func scanOne(t *testing.T, file, body string) []string {
	t.Helper()

	var out bytes.Buffer

	findings, complete := scanRestrictedProfile(output.NewAnnotator(&out, output.FormatText), fstest.MapFS{file: {Data: []byte(body)}}, provider.RunnerLocal)
	if out.Len() != 0 || !complete {
		t.Fatalf("%s not checked: %s", file, out.String())
	}

	return found(findings)
}

func TestRestrictedProfile_ActionsRules(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, file, body string
		want             []string
	}{
		{
			name: "R1 container options",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  build:\n    runs-on: docker\n    container:\n      image: alpine\n      options: --user 0:0 --cap-add=SYS_ADMIN --privileged --security-opt seccomp=unconfined -u 1\n",
			want: []string{
				".forgejo/workflows/ci.yml:6 build R1 the container option --user",
				".forgejo/workflows/ci.yml:6 build R1 the container option --cap-add",
				".forgejo/workflows/ci.yml:6 build R1 the container option --privileged",
				".forgejo/workflows/ci.yml:6 build R1 the container option --security-opt",
				".forgejo/workflows/ci.yml:6 build R1 the container option -u",
			},
		},
		{
			name: "R1 harmless options",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  build:\n    runs-on: docker\n    container:\n      image: alpine\n      options: --cpus 2 --userns-remap-off --env USER=x\n",
		},
		{
			name: "R1 host namespaces, devices and host paths",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  build:\n    runs-on: docker\n    container:\n      image: alpine\n" +
				"      options: --network=host --net host --pid host --ipc=host --uts=host --userns host --device /dev/fuse -v /var/run/docker.sock:/var/run/docker.sock --mount type=bind,source=/etc,target=/etc\n",
			want: []string{
				".forgejo/workflows/ci.yml:6 build R1 the container option --network=host",
				".forgejo/workflows/ci.yml:6 build R1 the container option --net=host",
				".forgejo/workflows/ci.yml:6 build R1 the container option --pid=host",
				".forgejo/workflows/ci.yml:6 build R1 the container option --ipc=host",
				".forgejo/workflows/ci.yml:6 build R1 the container option --uts=host",
				".forgejo/workflows/ci.yml:6 build R1 the container option --userns=host",
				".forgejo/workflows/ci.yml:6 build R1 the container option --device",
				".forgejo/workflows/ci.yml:6 build R1 the container option -v with the host path /var/run/docker.sock",
				".forgejo/workflows/ci.yml:6 build R1 the container option --mount with the host path /etc",
			},
		},
		{
			name: "R1 no-new-privileges, other networks and named volumes are not findings",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  build:\n    runs-on: docker\n    container:\n      image: alpine\n" +
				"      options: --security-opt=no-new-privileges --security-opt no-new-privileges:true --network bridge -v cache:/cache -v /data --volume=tmp:/tmp --mount type=volume,source=cache,target=/c\n",
		},
		{
			name: "R1 container and service volumes with a host path",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  build:\n    runs-on: docker\n    container:\n      image: alpine\n      volumes:\n        - /var/run/docker.sock:/var/run/docker.sock\n        - cache:/cache\n        - /data\n" +
				"    services:\n      db:\n        image: postgres\n        volumes: [/srv/db:/var/lib/postgresql]\n",
			want: []string{
				".forgejo/workflows/ci.yml:7 build R1 the volume with the host path /var/run/docker.sock",
				".forgejo/workflows/ci.yml:13 build R1 the volume with the host path /srv/db",
			},
		},
		{
			name: "R3 package managers, options before the verb",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: docker\n    steps:\n      - run: |\n          apk --no-cache add jq\n          apt -y install jq\n          microdnf install -y jq\n          zypper --non-interactive in jq\n          apk -U info; apt -q list\n",
			want: []string{
				".forgejo/workflows/ci.yml:6 a R3 apk add",
				".forgejo/workflows/ci.yml:7 a R3 apt install",
				".forgejo/workflows/ci.yml:8 a R3 microdnf",
				".forgejo/workflows/ci.yml:9 a R3 zypper",
			},
		},
		{
			name: "R2 to R4 as commands, with the line of each",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  lint:\n    runs-on: docker\n    steps:\n      - run: |\n          sudo true\n          apt-get update && apt install -y jq\n          FOO=1 docker build .\n          echo ok; podman ps | buildah images\n          x=$(unshare -r id)\n          /kaniko/executor --context .\n          env -i dnf install x\n          if yum list; then apk add jq; fi\n",
			want: []string{
				".forgejo/workflows/ci.yml:6 lint R2 sudo",
				".forgejo/workflows/ci.yml:7 lint R3 apt-get",
				".forgejo/workflows/ci.yml:7 lint R3 apt install",
				".forgejo/workflows/ci.yml:8 lint R4 docker",
				".forgejo/workflows/ci.yml:9 lint R4 podman",
				".forgejo/workflows/ci.yml:9 lint R4 buildah",
				".forgejo/workflows/ci.yml:10 lint R4 unshare",
				".forgejo/workflows/ci.yml:11 lint R4 kaniko executor",
				".forgejo/workflows/ci.yml:12 lint R3 dnf",
				".forgejo/workflows/ci.yml:13 lint R3 yum",
				".forgejo/workflows/ci.yml:13 lint R3 apk add",
			},
		},
		{
			name: "sudo before a command reports both",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  lint:\n    runs-on: docker\n    steps:\n      - run: sudo -E apt-get install -y jq\n",
			want: []string{".forgejo/workflows/ci.yml:5 lint R2 sudo", ".forgejo/workflows/ci.yml:5 lint R3 apt-get"},
		},
		{
			name: "words that are not commands",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  lint:\n    runs-on: docker\n    steps:\n      - run: |\n          # docker build . and sudo apt-get\n          echo \"docker run; sudo x\" 'apt-get install'\n          echo docker podman # sudo\n          make docker-image apt\n          apt list --installed\n          apk info\n          ./docker.sh\n          IMAGE=/kaniko/executor make\n          printf '%s' sudo \\\n            docker\n",
		},
		{
			name: "command -v and case patterns are not commands",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  lint:\n    runs-on: docker\n    steps:\n      - run: |\n          if command -v sudo >/dev/null; then echo; fi\n          command -V docker || exit 1\n          x=$(command -v podman)\n          case \"$engine\" in\n            podman) echo p ;;\n            docker)\n              echo d ;;\n          esac\n          echo $(date) apt-get\n",
		},
		{
			name: "a case arm's command and command without -v are commands",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  lint:\n    runs-on: docker\n    steps:\n      - run: |\n          case x in\n            podman) podman build . ;;\n          esac\n          command docker ps\n",
			want: []string{".forgejo/workflows/ci.yml:7 lint R4 podman", ".forgejo/workflows/ci.yml:9 lint R4 docker"},
		},
		{
			name: "a command after a continued line",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  lint:\n    runs-on: docker\n    steps:\n      - run: |\n          make build && \\\n            sudo apt-get install -y jq\n          env FOO=1 \\\n            docker ps\n          echo build \\\n            podman\n",
			want: []string{
				".forgejo/workflows/ci.yml:7 lint R2 sudo",
				".forgejo/workflows/ci.yml:7 lint R3 apt-get",
				".forgejo/workflows/ci.yml:9 lint R4 docker",
			},
		},
		{
			name: "R1 service options",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  test:\n    runs-on: docker\n    services:\n      db:\n        image: postgres\n        options: --privileged\n      cache:\n        image: redis\n        options: --health-cmd true\n",
			want: []string{".forgejo/workflows/ci.yml:7 test R1 the container option --privileged"},
		},
		{
			name: "R3 and R4 on the build pool are not findings; R2 is",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  image:\n    runs-on: ${{ vars.CI_RUNNER_LABEL_CONTAINER }}\n    steps:\n      - run: |\n          apt-get install -y x\n          buildah bud .\n          sudo id\n",
			want: []string{".forgejo/workflows/ci.yml:8 image R2 sudo"},
		},
		{
			name: "a build-runs-on-linux input names the build pool",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  image:\n    runs-on: ${{ fromJSON(inputs[format('build-runs-on-linux-{0}', matrix.arch)]) }}\n    steps:\n      - run: buildah bud .\n",
		},
		{
			name: "on GitHub the runner's user in group 0 is not another user",
			file: ".github/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: self-hosted\n    container:\n      image: alpine\n      options: --user ${{ vars.CI_CONTAINER_USER || '1001:0' }}\n" +
				"  b:\n    runs-on: self-hosted\n    container:\n      image: alpine\n      options: --cpus 2 -u 1000:0\n" +
				"  c:\n    runs-on: self-hosted\n    container:\n      image: alpine\n      options: --user 0:0 -u 1001:1001 --user ${{ inputs.user }} --user ${{ vars.CI_CONTAINER_USER || '0:0' }}\n",
			want: []string{
				".github/workflows/ci.yml:16 c R1 the container option --user",
				".github/workflows/ci.yml:16 c R1 the container option -u",
			},
		},
		{
			name: "on Forgejo the runner's user is a fixed user",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: docker\n    container:\n      image: alpine\n      options: --user ${{ vars.CI_CONTAINER_USER || '1001:0' }} --privileged\n",
			want: []string{
				".forgejo/workflows/ci.yml:6 a R1 the container option --user",
				".forgejo/workflows/ci.yml:6 a R1 the container option --privileged",
			},
		},
		{
			name: "a single-line run has its own line",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: [self-hosted, linux]\n    steps:\n      - uses: actions/checkout@v5\n      - run: docker ps\n",
			want: []string{".forgejo/workflows/ci.yml:6 a R4 docker"},
		},
		{
			name: "GitHub-hosted labels are skipped on GitHub",
			file: ".github/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: sudo apt-get install -y x\n  b:\n    runs-on: [macos-15]\n    steps:\n      - run: docker ps\n  c:\n    runs-on: self-hosted\n    steps:\n      - run: docker ps\n",
			want: []string{".github/workflows/ci.yml:13 c R4 docker"},
		},
		{
			name: "an ubuntu label on Forgejo is a self-hosted runner",
			file: ".forgejo/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - run: docker ps\n",
			want: []string{".forgejo/workflows/ci.yml:5 a R4 docker"},
		},
		{
			name: "an expression label is not hosted",
			file: ".github/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: ${{ inputs.runs-on }}\n    steps:\n      - run: docker ps\n",
			want: []string{".github/workflows/ci.yml:5 a R4 docker"},
		},
		{
			name: "a matrix of GitHub-hosted labels is skipped",
			file: ".github/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: ${{ matrix.os }}\n    strategy:\n      matrix:\n        os: [ubuntu-24.04, macos-15, windows-2025]\n    steps:\n      - run: docker ps\n",
		},
		{
			name: "a matrix with a self-hosted label is checked",
			file: ".github/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: ${{ matrix.os }}\n    strategy:\n      matrix:\n        os: [ubuntu-24.04, self-hosted]\n    steps:\n      - run: docker ps\n",
			want: []string{".github/workflows/ci.yml:8 a R4 docker"},
		},
		{
			name: "a matrix include with a self-hosted label is checked",
			file: ".github/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: ${{ matrix.os }}\n    strategy:\n      matrix:\n        os: [ubuntu-24.04]\n        include:\n          - os: [self-hosted, linux]\n    steps:\n      - run: docker ps\n",
			want: []string{".github/workflows/ci.yml:10 a R4 docker"},
		},
		{
			name: "a matrix that is not a literal list is checked",
			file: ".github/workflows/ci.yml",
			body: "jobs:\n  a:\n    runs-on: ${{ matrix.os }}\n    strategy:\n      matrix:\n        os: ${{ fromJSON(inputs.oses) }}\n    steps:\n      - run: docker ps\n",
			want: []string{".github/workflows/ci.yml:8 a R4 docker"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := scanOne(t, test.file, test.body); strings.Join(got, "\n") != strings.Join(test.want, "\n") {
				t.Fatalf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(test.want, "\n"))
			}
		})
	}
}

func TestRestrictedProfile_GitLabRules(t *testing.T) {
	t.Parallel()

	body := `include:
  - component: $CI_SERVER_FQDN/team/forge-ci/check@0123456789abcdef0123456789abcdef01234567
    inputs:
      job-user: "65532:65532"
  - component: $CI_SERVER_FQDN/team/forge-ci/nanolinter@0123456789abcdef0123456789abcdef01234567
    inputs:
      job-user: ""
  - local: ci/more.yml
default:
  before_script:
    - sudo true
.template:
  script:
    - docker ps
build:
  script:
    - apt-get install -y jq
    - |
      echo "docker"
      podman ps
  after_script: sudo rm -rf x
container-build:
  tags: [$CI_RUNNER_TAG_CONTAINER]
  script:
    - docker build .
    - sudo id
input-build:
  tags: $[[ inputs.build-runner-tags-linux-amd64 ]]
  script:
    - buildah bud .
`

	want := []string{
		".gitlab-ci.yml:4 check R1 job-user",
		".gitlab-ci.yml:11 build R2 sudo",
		".gitlab-ci.yml:17 build R3 apt-get",
		".gitlab-ci.yml:20 build R4 podman",
		".gitlab-ci.yml:21 build R2 sudo",
		".gitlab-ci.yml:11 container-build R2 sudo",
		".gitlab-ci.yml:26 container-build R2 sudo",
		".gitlab-ci.yml:11 input-build R2 sudo",
	}

	if got := scanOne(t, ".gitlab-ci.yml", body); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRestrictedProfile_ExplicitBuilderProfiles(t *testing.T) {
	t.Parallel()

	const workflow = `jobs:
  buildah:
    runs-on: nested-container
    steps:
      - run: buildah bud .
      - run: podman build .
      - run: docker build .
`

	got := scanOne(t, ".forgejo/workflows/ci.yml", workflow)
	if want := []string{".forgejo/workflows/ci.yml:7 buildah R4 docker"}; !slices.Equal(got, want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}

	const pipeline = `build:
  tags: [linux, kaniko-userns]
  services: [docker:dind]
  script:
    - /kaniko/executor
    - [kaniko, [buildah bud .]]
`

	got = scanOne(t, ".gitlab-ci.yml", pipeline)
	if want := []string{".gitlab-ci.yml:3 build R4 a DinD service", ".gitlab-ci.yml:6 build R4 buildah"}; !slices.Equal(got, want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
}

func TestRestrictedProfile_GitLabNestedScriptCoverage(t *testing.T) {
	t.Parallel()

	const pipeline = `.template:
  script: [sudo id]
lint:
  script:
    - [[apt-get update]]
    - !reference [.template, script]
    - [docker ps]
`

	var annotations bytes.Buffer

	findings, complete := scanRestrictedProfile(output.NewAnnotator(&annotations, output.FormatText),
		fstest.MapFS{".gitlab-ci.yml": {Data: []byte(pipeline)}}, provider.RunnerGitLab)
	if complete || !strings.Contains(annotations.String(), "GitLab script value could not be resolved") {
		t.Fatalf("complete=%t, annotations=%s", complete, &annotations)
	}

	if got, want := found(findings), []string{".gitlab-ci.yml:5 lint R3 apt-get", ".gitlab-ci.yml:7 lint R4 docker"}; !slices.Equal(got, want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
}

func TestRestrictedProfile_CustomHostedLookalikeIsChecked(t *testing.T) {
	t.Parallel()

	const workflow = `jobs:
  hosted:
    runs-on: ${{ matrix.os }}
    strategy:
      matrix:
        os: [ubuntu-24.04, ubuntu-26.04, ubuntu-26.04-arm]
    steps:
      - run: sudo id
  self-hosted:
    runs-on: ubuntu-restricted
    steps:
      - run: sudo id
`
	if got, want := scanOne(t, ".github/workflows/ci.yml", workflow), []string{".github/workflows/ci.yml:12 self-hosted R2 sudo"}; !slices.Equal(got, want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
}

func TestRestrictedProfile_RouteAndCoverage(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()

	dir := filepath.Join(workspace, ".github", "workflows")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	const workflow = `jobs:
  ambiguous:
    runs-on: ${{ vars.CI_RUNNER_LABEL_CONTAINER || vars.CI_RUNNER_LABEL }}
    steps:
      - run: buildah bud .
      - uses: ./.github/actions/local
`
	if err := os.WriteFile(filepath.Join(dir, "ci.yml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		annotations, report bytes.Buffer
		published           string
	)

	err := restrictedProfile(&report, output.NewAnnotator(&annotations, output.FormatText), RestrictedProfileInput{
		Workspace: workspace, Forge: provider.RunnerGitHub,
		PublishResult: func(s string) error {
			published = s

			return nil
		},
	}, enforcement.Policy{EnforceRestrictedProfile: true})
	if err != nil || published != "incomplete (1 findings)" || !strings.Contains(annotations.String(), "Runner pool unresolved") ||
		!strings.Contains(annotations.String(), "repository-local action is not inspected") {
		t.Fatalf("err=%v, result=%q, annotations=%s", err, published, &annotations)
	}

	if got := scanOne(t, ".forgejo/workflows/ci.yml", "jobs:\n  test:\n    runs-on: not_CI_RUNNER_LABEL_CONTAINER\n    steps:\n      - run: docker ps\n"); len(got) != 1 || !strings.Contains(got[0], "R4 docker") {
		t.Fatalf("literal containing a builder variable name was misclassified: %v", got)
	}

	for forge, dir := range map[provider.RunnerKind]string{
		provider.RunnerGitHub: ".github/workflows", provider.RunnerForgejo: ".forgejo/workflows",
	} {
		annotations.Reset()

		_, complete := scanRestrictedProfile(output.NewAnnotator(&annotations, output.FormatText),
			fstest.MapFS{dir: {Data: []byte("not a directory")}}, forge)
		if complete || !strings.Contains(annotations.String(), dir) {
			t.Errorf("workflow discovery error not reported: complete=%t, annotations=%s", complete, &annotations)
		}
	}
}

func TestRestrictedProfile_UnparsedFileIsNotChecked(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	findings, complete := scanRestrictedProfile(output.NewAnnotator(&out, output.FormatText), fstest.MapFS{
		".forgejo/workflows/bad.yml": {Data: []byte("jobs: [\n")},
		".forgejo/workflows/ok.yaml": {Data: []byte("jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: sudo id\n")},
		".forgejo/workflows/a.txt":   {Data: []byte("sudo id\n")},
	}, provider.RunnerForgejo)

	if !strings.HasPrefix(out.String(), `Warning: restricted-profile: ".forgejo/workflows/bad.yml" not checked: `) || len(findings) != 1 || complete {
		t.Fatalf("out %q findings %v complete %t", out.String(), found(findings), complete)
	}
}

// A file the check could not parse leaves the result incomplete, not
// clean, and does not block on its own.
func TestRestrictedProfile_UnparsedFileMakesTheResultIncomplete(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, ".gitlab-ci.yml"), []byte("j: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer

	err := restrictedProfile(&out, output.Annotator{}, RestrictedProfileInput{Workspace: workspace, Forge: provider.RunnerGitLab}, enforcement.Policy{EnforceRestrictedProfile: true})
	if err != nil || !strings.Contains(out.String(), ": restricted-profile result=incomplete count=0 enforcement=true ") {
		t.Fatalf("err %v decision %q", err, out.String())
	}
}

// Each forge's run reads the workflow files that forge runs, as it finds
// them; GitHub-hosted labels are skipped on GitHub alone.
func TestRestrictedProfile_ReadsTheFilesTheForgeRuns(t *testing.T) {
	t.Parallel()

	job := func(runsOn string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("jobs:\n  a:\n    runs-on: " + runsOn + "\n    steps:\n      - run: sudo id\n")}
	}
	gitlab := &fstest.MapFile{Data: []byte("j:\n  script: [sudo id]\n")}

	all := fstest.MapFS{
		".forgejo/workflows/a.yml":     job("docker"),
		".forgejo/workflows/sub/b.yml": job("docker"),
		".gitea/workflows/c.yml":       job("docker"),
		".github/workflows/d.yml":      job("ubuntu-latest"),
		".github/workflows/e.yaml":     job("self-hosted"),
		".gitlab-ci.yml":               gitlab,
	}
	fallback := fstest.MapFS{
		".github/workflows/d.yml":  job("ubuntu-latest"),
		".github/workflows/e.yaml": job("self-hosted"),
		".gitlab-ci.yml":           gitlab,
	}

	for _, test := range []struct {
		name  string
		forge provider.RunnerKind
		fsys  fstest.MapFS
		want  []string
	}{
		{"GitHub", provider.RunnerGitHub, all, []string{".github/workflows/e.yaml"}},
		{"Forgejo", provider.RunnerForgejo, all, []string{".forgejo/workflows/a.yml", ".forgejo/workflows/sub/b.yml"}},
		{"Forgejo falls back to .github", provider.RunnerForgejo, fallback, []string{".github/workflows/d.yml", ".github/workflows/e.yaml"}},
		{"GitLab", provider.RunnerGitLab, all, []string{".gitlab-ci.yml"}},
		{"no forge", provider.RunnerLocal, all, []string{".forgejo/workflows/a.yml", ".github/workflows/e.yaml", ".gitlab-ci.yml"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			findings, complete := scanRestrictedProfile(output.Annotator{}, test.fsys, test.forge)

			files := make([]string, 0, len(findings))
			for _, finding := range findings {
				files = append(files, finding.file)
			}

			if !complete || strings.Join(files, " ") != strings.Join(test.want, " ") {
				t.Fatalf("files %v, want %v", files, test.want)
			}
		})
	}
}

// writeWorkflow puts one workflow with an apt-get and a --user in a new
// workspace. The run line carries a secret-looking value, which no message
// may repeat.
func writeWorkflow(t *testing.T) string {
	t.Helper()

	workspace := t.TempDir()
	dir := filepath.Join(workspace, ".forgejo", "workflows")

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	body := "jobs:\n  preflight:\n    runs-on: docker\n    container:\n      image: debian\n      options: --user 0\n    steps:\n      - run: TOKEN=s3cr3t apt-get install -y jq\n"
	if err := os.WriteFile(filepath.Join(dir, "release.yml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return workspace
}

func TestRestrictedProfile_ReportsOrBlocksByPolicy(t *testing.T) {
	t.Parallel()

	workspace := writeWorkflow(t)

	for _, enforced := range []bool{false, true} {
		var out, annotations bytes.Buffer

		policy, err := enforcement.Policy{}.WithAdmin(enforcement.Admin{enforcement.RestrictedProfile: strconv.FormatBool(enforced)})
		if err != nil {
			t.Fatal(err)
		}

		err = restrictedProfile(&out, output.NewAnnotator(&annotations, output.FormatGitHub), RestrictedProfileInput{Workspace: workspace}, policy)

		level, verdict := "warning", "Reported only: enforce-restricted-profile=false."
		if enforced {
			level, verdict = "error", "Blocking: enforce-restricted-profile=true."
		}

		lines := strings.Split(strings.TrimSpace(annotations.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("enforced=%t: want both findings listed, got %q", enforced, annotations.String())
		}

		for _, line := range lines {
			if !strings.HasPrefix(line, "::"+level+" file=.forgejo/workflows/release.yml,line=") || !strings.HasSuffix(line, verdict) ||
				!strings.Contains(line, "runners.md#restricted-pools") || strings.Contains(line, "s3cr3t") || strings.Contains(line, "TOKEN") {
				t.Errorf("enforced=%t: annotation %q", enforced, line)
			}
		}

		if !strings.Contains(lines[0], "title=restricted-profile R1%3A container user%2C host access or privilege::R1: Job \"preflight\" sets the container option --user.") ||
			!strings.Contains(lines[1], "line=8,title=restricted-profile R3%3A package install::R3: Job \"preflight\" runs apt-get.") {
			t.Errorf("enforced=%t: annotations %q", enforced, lines)
		}

		if !strings.Contains(lines[1], "restricted-v2 selects a non-root UID from the project's range; restricted-v3 selects a non-root UID inside a required pod user namespace") ||
			!strings.Contains(lines[1], "Bake the package into the job image") {
			t.Errorf("enforced=%t: missing profile distinction or remedy in %q", enforced, lines[1])
		}

		decision := regexp.MustCompile(`(?m)^Enforcement policy default-sha256:[0-9a-f]{64}: restricted-profile result=findings count=2 enforcement=` +
			strconv.FormatBool(enforced) + ` source=flag blocking-count=2$`)
		if !decision.MatchString(out.String()) {
			t.Errorf("enforced=%t: decision line missing from %q", enforced, out.String())
		}

		if errors.Is(err, errs.ErrValidation) != enforced || (!enforced && err != nil) {
			t.Errorf("enforced=%t: err %v", enforced, err)
		}
	}
}

func TestRestrictedProfile_CleanWorkspace(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	if err := restrictedProfile(&out, output.Annotator{}, RestrictedProfileInput{Workspace: t.TempDir()}, enforcement.Policy{EnforceRestrictedProfile: true}); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), ": restricted-profile result=clean count=0 enforcement=true source=embedded-default blocking-count=0\n") {
		t.Fatalf("decision %q", out.String())
	}
}

func TestRestrictedProfile_ReadsContainerfilesFinalStage(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	findings, _ := scanRestrictedProfile(output.NewAnnotator(&out, output.FormatText), fstest.MapFS{
		"Containerfile":                       {Data: []byte("FROM a AS build\nUSER 1000\nFROM b\nRUN chmod 777 /x\n")},
		"deploy/api.Dockerfile":               {Data: []byte("FROM a\nUSER app\n")},
		"deploy/Dockerfile.dev":               {Data: []byte("FROM a\n")},
		"testdata/Containerfile":              {Data: []byte("FROM a\n")},
		".devcontainer/Dockerfile":            {Data: []byte("FROM a\n")},
		"web/node_modules/x/Dockerfile":       {Data: []byte("FROM a\n")},
		"images/worker/worker.Containerfile":  {Data: []byte("FROM a\nRUN chown 1:1 /x\nUSER 1\n")},
		"images/worker/Containerfile.license": {Data: []byte("FROM a\n")},
	}, provider.RunnerLocal)

	want := []string{
		"Containerfile:4  C3 chmod 777",
		"Containerfile:3  C5 no USER",
		"deploy/api.Dockerfile:2  C2 USER app",
		"images/worker/worker.Containerfile:2  C4 chown to group 1",
	}

	if got := found(findings); out.Len() != 0 || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("out %q findings:\n%s\nwant:\n%s", out.String(), strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// What restricted-v2 overrides rather than refuses, C2, C4 and C5, never
// blocks: under an enforcing policy it stays a warning and is not counted
// among the findings that block. USER root (C1) and world write (C3) block.
func TestRestrictedProfile_WarnOnlyRulesNeverBlock(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, body, annotation string
		blocks                 bool
	}{
		{
			name:       "C4 group other than 0",
			body:       "FROM a\nRUN chown 1000:1000 /app\nUSER 1000\n",
			annotation: "Warning: Containerfile:2: C4: The final stage runs chown to group 1000 without chgrp 0 and chmod g=u.",
		},
		{
			name:       "C5 no USER",
			body:       "FROM a\n",
			annotation: "Warning: Containerfile:1: C5: The final stage has no USER. OpenShift restricted-v2 selects a non-root UID from the project's range; restricted-v3 selects a non-root UID inside a required pod user namespace.",
		},
		{
			name:       "C2 named USER",
			body:       "FROM a\nUSER app\n",
			annotation: "Warning: Containerfile:2: C2: The final stage sets USER app. OpenShift restricted-v2 selects a non-root UID from the project's range; restricted-v3 selects a non-root UID inside a required pod user namespace.",
		},
		{name: "C1 USER root", body: "FROM a\nUSER root\n", annotation: "Error: Containerfile:2: C1: The final stage sets USER root.", blocks: true},
		{name: "C3 world write", body: "FROM a\nRUN chmod 777 /x\nUSER 1000\n", annotation: "Error: Containerfile:2: C3: The final stage runs chmod 777.", blocks: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			workspace := t.TempDir()
			if err := os.WriteFile(filepath.Join(workspace, "Containerfile"), []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}

			var out, annotations bytes.Buffer

			err := restrictedProfile(&out, output.NewAnnotator(&annotations, output.FormatForgejo), RestrictedProfileInput{Workspace: workspace},
				enforcement.Policy{EnforceRestrictedProfile: true})
			if errors.Is(err, errs.ErrValidation) != test.blocks || (!test.blocks && err != nil) {
				t.Fatalf("blocks=%t: err %v", test.blocks, err)
			}

			if !strings.HasPrefix(annotations.String(), test.annotation) {
				t.Errorf("annotation %q", annotations.String())
			}

			if !test.blocks && (!strings.HasSuffix(annotations.String(), " is a warning under either setting.\n") ||
				!strings.Contains(out.String(), ": restricted-profile result=findings count=1 enforcement=true source=embedded-default blocking-count=0\n")) {
				t.Errorf("annotation %q decision %q", annotations.String(), out.String())
			}
		})
	}
}

func TestRestrictedProfile_GitLabResolvesKeysAsGitLabDoes(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, body string
		want       []string
	}{
		{
			name: "a key given twice counts by its last value",
			body: "j:\n  script: [echo]\n  script: [sudo id]\n",
			want: []string{".gitlab-ci.yml:3 j R2 sudo"},
		},
		{
			name: "tags and scripts through << merge keys",
			body: ".build: &build\n  tags: [$CI_RUNNER_TAG_CONTAINER]\n.base: &base\n  script: [sudo id]\nbuild-image:\n  <<: [*build, *base]\n  before_script: [docker build .]\nlint:\n  <<: *base\n  after_script: [apt-get install -y x]\n",
			want: []string{".gitlab-ci.yml:4 build-image R2 sudo", ".gitlab-ci.yml:4 lint R2 sudo", ".gitlab-ci.yml:10 lint R3 apt-get"},
		},
		{
			name: "default tags count for a job without its own",
			body: "default:\n  tags: [$CI_RUNNER_TAG_CONTAINER]\nbuild-image:\n  script: [docker build .]\nlint:\n  tags: [small]\n  script: [docker ps]\n",
			want: []string{".gitlab-ci.yml:7 lint R4 docker"},
		},
		{
			name: "inherit default true keeps default tags",
			body: "default:\n  tags: [$CI_RUNNER_TAG_CONTAINER]\nbuild-image:\n  inherit:\n    default: true\n  script: [docker build .]\n",
		},
		{
			name: "inherit default false leaves default tags out",
			body: "default:\n  tags: [$CI_RUNNER_TAG_CONTAINER]\nbuild-image:\n  inherit:\n    default: false\n  script: [docker build .]\n",
			want: []string{".gitlab-ci.yml:6 build-image R4 docker"},
		},
		{
			name: "inherit default list with tags keeps default tags",
			body: "default:\n  tags: [$CI_RUNNER_TAG_CONTAINER]\nbuild-image:\n  inherit:\n    default: [image, tags]\n  script: [docker build .]\n",
		},
		{
			name: "inherit default list without tags leaves default tags out",
			body: "default:\n  tags: [$CI_RUNNER_TAG_CONTAINER]\nbuild-image:\n  inherit:\n    default: [image]\n  script: [docker build .]\n",
			want: []string{".gitlab-ci.yml:6 build-image R4 docker"},
		},
		{
			name: "every document is read, after a spec header",
			body: "spec:\n  inputs:\n    stage:\n      default: test\n---\nj:\n  script: [sudo id]\n",
			want: []string{".gitlab-ci.yml:7 j R2 sudo"},
		},
		{
			name: "an image that runs as root",
			body: "default:\n  image:\n    name: alpine\n    kubernetes:\n      user: root\nj:\n  image:\n    name: alpine\n    docker:\n      user: \"0:0\"\n  script: [echo]\nk:\n  image:\n    name: alpine\n    docker:\n      user: \"1000\"\n  script: [echo]\n",
			want: []string{".gitlab-ci.yml:10 j R1 image: docker: user: 0"},
		},
		{
			name: "default services and scripts follow job inheritance",
			body: "default:\n  services: [docker:dind]\n  before_script: [sudo id]\n  image: {name: alpine, kubernetes: {user: root}}\nrestricted:\n  script: [echo]\nno-defaults:\n  inherit: {default: false}\n  script: [echo]\noverridden:\n  services: []\n  before_script: []\n  inherit: {default: [services, before_script]}\n  script: [echo]\n",
			want: []string{".gitlab-ci.yml:4 restricted R1 image: kubernetes: user: root", ".gitlab-ci.yml:2 restricted R4 a DinD service", ".gitlab-ci.yml:3 restricted R2 sudo"},
		},
		{
			name: "a docker:dind service off the build pool",
			body: "j:\n  services: [docker:27-dind]\n  script: [echo]\nk:\n  services:\n    - name: registry.example/docker:dind\n      alias: docker\n  script: [echo]\nbuild:\n  tags: [$CI_RUNNER_TAG_CONTAINER]\n  services: [docker:dind]\n  script: [echo]\nl:\n  services: [postgres:16]\n  script: [echo]\n",
			want: []string{".gitlab-ci.yml:2 j R4 a DinD service", ".gitlab-ci.yml:6 k R4 a DinD service"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := scanOne(t, ".gitlab-ci.yml", test.body); strings.Join(got, "\n") != strings.Join(test.want, "\n") {
				t.Fatalf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(test.want, "\n"))
			}
		})
	}
}

func TestRestrictedProfile_GitLabExtendsIsIncomplete(t *testing.T) {
	t.Parallel()

	const workflow = `.image:
  tags: [$CI_RUNNER_TAG_CONTAINER]
  before_script: [sudo id]
build-image:
  extends: .image
  script: [docker build ., sudo id]
lint:
  extends: .image
  tags: [small]
  script: [docker ps]
`

	var out bytes.Buffer

	findings, complete := scanRestrictedProfile(output.NewAnnotator(&out, output.FormatText), fstest.MapFS{
		".gitlab-ci.yml": {Data: []byte(workflow)},
	}, provider.RunnerGitLab)

	want := []string{".gitlab-ci.yml:6 build-image R4 docker", ".gitlab-ci.yml:6 build-image R2 sudo", ".gitlab-ci.yml:10 lint R4 docker"}

	if complete || strings.Count(out.String(), errGitLabExtends.Error()) != 2 || !slices.Equal(found(findings), want) {
		t.Fatalf("complete %t; diagnostics %q; findings %v; want %v", complete, out.String(), found(findings), want)
	}
}

// A file name comes from the pull request. Neither a file that is not
// checked nor one with a finding may let its name start a runner command
// line, in any output format.
func TestRestrictedProfile_FileNamesCannotStartACommand(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()
	workflows := filepath.Join(workspace, ".forgejo", "workflows")

	if err := os.MkdirAll(workflows, 0o755); err != nil {
		t.Fatal(err)
	}

	for file, body := range map[string]string{
		filepath.Join(workflows, "y\n::stop-commands::tok\n.yml"):    "jobs: [\n",
		filepath.Join(workspace, "x\n::add-mask::evil\n.Dockerfile"): "FROM a\n",
	} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, format := range []output.Format{output.FormatGitHub, output.FormatForgejo, output.FormatGitLab} {
		var out, annotations bytes.Buffer

		if err := restrictedProfile(&out, output.NewAnnotator(&annotations, format), RestrictedProfileInput{Workspace: workspace}, enforcement.Policy{}); err != nil {
			t.Fatal(err)
		}

		if !strings.Contains(annotations.String(), "not checked") || !strings.Contains(annotations.String(), "no USER") {
			t.Fatalf("format %s: want both files reported, got %q", format, annotations.String())
		}

		for line := range strings.SplitSeq(annotations.String()+out.String(), "\n") {
			if strings.HasPrefix(line, "::stop-commands") || strings.HasPrefix(line, "::add-mask") {
				t.Fatalf("format %s: a file name started a command line:\n%s", format, annotations.String())
			}
		}
	}
}
