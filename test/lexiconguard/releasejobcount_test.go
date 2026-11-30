// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package lexiconguard

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/app/gitlabpipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The visible jobs of a container-first Go service release
// (examples/go-service), computed from the workflow definitions. A run page
// lists each job, planned or skipped; these counts are what a reader scans.
//
//   - GitHub: a skipped reusable-workflow call is one row; a call that runs
//     shows the called workflow's jobs. A matrix job is one row that expands
//     to its legs, so rows and legs are counted apart.
//   - Forgejo (and Arbinel, which runs the Forgejo workflows): every job of a
//     called workflow is listed in one flat list, a matrix leg per row.
//   - GitLab: only the jobs whose rules match are created; the parent
//     pipeline's plan and trigger, then the child pipeline's jobs.
//
// The ceilings hold the gain of the release-readability work; raise one only
// with a reason in the commit.
const (
	// GitHub was 66 rows before the work: one promotion call and one
	// changelog call took off 8.
	githubReleaseRowCeiling  = 58
	forgejoReleaseJobCeiling = 21
	// GitLab creates the on_failure "Summary: release failed" on every run
	// and shows it skipped when the release passed.
	gitlabReleaseJobCeiling = 21
)

// goServiceTargets are the plan targets a container-first Go service runs.
var goServiceTargets = []string{"version_bump", "containers", "go_container_first"}

// goServiceArchitectures is the number of platforms the service builds.
const goServiceArchitectures = 2

type countedJob struct {
	Name     string            `yaml:"name"`
	If       string            `yaml:"if"`
	Uses     string            `yaml:"uses"`
	With     map[string]any    `yaml:"with"`
	Strategy map[string]any    `yaml:"strategy"`
	Extends  any               `yaml:"extends"`
	Rules    []map[string]any  `yaml:"rules"`
	Trigger  map[string]any    `yaml:"trigger"`
	Stage    string            `yaml:"stage"`
	Needs    any               `yaml:"needs"`
	Env      map[string]string `yaml:"env"`
}

// visibleJob is one listed job: its displayed path and matrix legs.
type visibleJob struct {
	Path string
	File string
	Legs int
}

// names are the job's name and the names of the calls above it.
func (j visibleJob) names() []string { return strings.Split(j.Path, " / ") }

func TestGoServiceReleaseVisibleJobs(t *testing.T) {
	t.Parallel()

	root := reporoot.Path(t)

	github := githubVisibleJobs(t, root, ".github/workflows/release-orchestrator.yml", "", nil, false)
	forgejo := forgejoVisibleJobs(t, root, "examples/go-service/forgejo/release-workflow.yml")
	gitlab := gitlabVisibleJobs(t, root)

	legs := 0
	for _, job := range github {
		legs += job.Legs
	}

	t.Logf("GitHub: %d rows, %d jobs with matrix legs", len(github), legs)

	forgejoJobs := 0
	for _, job := range forgejo {
		forgejoJobs += job.Legs
	}

	t.Logf("Forgejo and Arbinel: %d jobs (%d job definitions)", forgejoJobs, len(forgejo))
	t.Logf("GitLab: %d jobs", len(gitlab))

	if testing.Verbose() {
		for _, job := range github {
			t.Logf("  github  %s (x%d)", job.Path, job.Legs)
		}

		for _, job := range forgejo {
			t.Logf("  forgejo %s (x%d)", job.Path, job.Legs)
		}

		for _, job := range gitlab {
			t.Logf("  gitlab  %s", job.Path)
		}
	}

	require.LessOrEqual(t, len(github), githubReleaseRowCeiling, "GitHub release rows grew; see docs/reading-a-release-run.md")
	require.LessOrEqual(t, forgejoJobs, forgejoReleaseJobCeiling, "Forgejo release jobs grew")
	require.LessOrEqual(t, len(gitlab), gitlabReleaseJobCeiling, "GitLab release jobs grew")
}

var plannedTarget = regexp.MustCompile(`targets\.([a-z_]+)\.runs`)

func readOrderedJobs(t *testing.T, path string) ([]string, map[string]countedJob) {
	t.Helper()

	body, err := os.ReadFile(path)
	require.NoError(t, err)

	var doc struct {
		Jobs yaml.Node `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(body, &doc), path)

	var order []string

	jobs := map[string]countedJob{}

	for i := 0; i+1 < len(doc.Jobs.Content); i += 2 {
		var job countedJob
		require.NoError(t, doc.Jobs.Content[i+1].Decode(&job), path)

		order = append(order, doc.Jobs.Content[i].Value)
		jobs[doc.Jobs.Content[i].Value] = job
	}

	return order, jobs
}

func displayName(id string, job countedJob) string {
	if job.Name != "" {
		return job.Name
	}

	return id
}

// skippedForGoService reports whether a job's condition names a plan target
// the Go service does not run.
func skippedForGoService(condition string) bool {
	for _, match := range plannedTarget.FindAllStringSubmatch(condition, -1) {
		if !slices.Contains(goServiceTargets, match[1]) {
			return true
		}
	}

	return false
}

func matrixLegs(strategy map[string]any) int {
	matrix, ok := strategy["matrix"]
	if !ok {
		return 1
	}

	if text, isText := matrix.(string); isText && strings.Contains(text, "build-matrix") {
		return goServiceArchitectures
	}

	return 1
}

// githubVisibleJobs lists a workflow's jobs as a Go service release shows
// them; with every set, the jobs of skipped calls too.
func githubVisibleJobs(t *testing.T, root, file, prefix string, with map[string]any, every bool) []visibleJob {
	t.Helper()

	order, jobs := readOrderedJobs(t, filepath.Join(root, filepath.FromSlash(file)))
	with = withDefaults(t, filepath.Join(root, filepath.FromSlash(file)), with)

	var visible []visibleJob

	for _, id := range order {
		job := jobs[id]
		name := displayName(id, job)

		if strings.HasPrefix(job.Uses, "./.github/workflows/") && (every || !skippedForGoService(job.If)) {
			called := strings.TrimPrefix(job.Uses, "./")
			passed := map[string]any{}

			for key, value := range job.With {
				if text, ok := value.(string); ok {
					value = resolveInputs(text, with)
				}

				passed[key] = value
			}

			visible = append(visible, githubVisibleJobs(t, root, called, prefix+resolveInputs(name, with)+" / ", passed, every)...)

			continue
		}

		visible = append(visible, visibleJob{Path: prefix + resolveInputs(name, with), File: file, Legs: matrixLegs(job.Strategy)})
	}

	return visible
}

// withDefaults adds a called workflow's input defaults to the caller's inputs.
func withDefaults(t *testing.T, path string, with map[string]any) map[string]any {
	t.Helper()

	body, err := os.ReadFile(path)
	require.NoError(t, err)

	var doc struct {
		On struct {
			Call struct {
				Inputs map[string]struct {
					Default any `yaml:"default"`
				} `yaml:"inputs"`
			} `yaml:"workflow_call"`
		} `yaml:"on"`
	}
	require.NoError(t, yaml.Unmarshal(body, &doc), path)

	merged := map[string]any{}

	for name, input := range doc.On.Call.Inputs {
		if input.Default != nil {
			merged[name] = input.Default
		}
	}

	maps.Copy(merged, with)

	return merged
}

var callerInput = regexp.MustCompile(`\$\{\{ inputs(?:\['([a-z-]+)'\]|\.([a-z-]+)) \}\}`)

// resolveInputs fills the caller's literal inputs into a called job's name,
// such as the job-name of every reusable workflow's pin check.
func resolveInputs(name string, with map[string]any) string {
	return callerInput.ReplaceAllStringFunc(name, func(match string) string {
		groups := callerInput.FindStringSubmatch(match)
		if value, ok := with[groups[1]+groups[2]].(string); ok && !strings.Contains(value, "${{") {
			return value
		}

		return match
	})
}

func forgejoVisibleJobs(t *testing.T, root, file string) []visibleJob {
	t.Helper()

	order, jobs := readOrderedJobs(t, filepath.Join(root, filepath.FromSlash(file)))

	var visible []visibleJob

	for _, id := range order {
		job := jobs[id]
		name := displayName(id, job)

		if index := strings.Index(job.Uses, "/.forgejo/workflows/"); index >= 0 {
			called, _, _ := strings.Cut(job.Uses[index+1:], "@")
			calledOrder, calledJobs := readOrderedJobs(t, filepath.Join(root, filepath.FromSlash(called)))

			for _, calledID := range calledOrder {
				calledJob := calledJobs[calledID]
				visible = append(visible, visibleJob{Path: name + " / " + displayName(calledID, calledJob), File: called, Legs: forgejoLegs(calledJob.Strategy)})
			}

			continue
		}

		visible = append(visible, visibleJob{Path: name, File: file, Legs: forgejoLegs(job.Strategy)})
	}

	return visible
}

// forgejoLegs counts a matrix job's rows; Forgejo lists each row.
func forgejoLegs(strategy map[string]any) int {
	matrix, ok := strategy["matrix"]
	if !ok {
		return 1
	}

	if text, isText := matrix.(string); isText && (strings.Contains(text, "build-matrix") || strings.Contains(text, "fetch-matrix")) {
		return goServiceArchitectures
	}

	return 1
}

// goServiceGitLabInputs are the release policy inputs a Go service image
// release sets: release images, two build runners, no exports or bases.
var goServiceGitLabInputs = map[string]string{
	"release-images":                "true",
	"export-files":                  "false",
	"base-stages":                   "",
	"build-runner-tags-linux-arm64": `["arm64"]`,
	"image-builder":                 "buildah",
}

var gitlabInput = regexp.MustCompile(`\$\[\[ inputs\.([a-z0-9-]+) \]\]`)

func gitlabVisibleJobs(t *testing.T, root string) []visibleJob {
	t.Helper()

	var visible []visibleJob

	for _, file := range []string{"templates/release.yml", "templates/release-jobs.yml"} {
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		require.NoError(t, err)

		documents := strings.SplitN(string(body), "\n---\n", 2)
		require.Len(t, documents, 2, file)

		var parsed yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(documents[1]), &parsed), file)

		mapping := parsed.Content[0]
		raw := map[string]countedJob{}

		var order []string

		for i := 0; i+1 < len(mapping.Content); i += 2 {
			key := mapping.Content[i].Value

			var job countedJob
			if mapping.Content[i+1].Kind == yaml.MappingNode {
				require.NoError(t, mapping.Content[i+1].Decode(&job), file)
			}

			raw[key] = job
			order = append(order, key)
		}

		for _, key := range order {
			if strings.HasPrefix(key, ".") || slices.Contains([]string{"stages", "include", "variables", "default", "workflow", "spec"}, key) {
				continue
			}

			if gitlabRulesMatch(gitlabRules(raw, key)) {
				visible = append(visible, visibleJob{Path: key, File: file, Legs: 1})
			}
		}
	}

	families := gitlabpipeline.ReleaseFamilies{SBOM: []string{"go"}}
	for _, name := range families.JobNames() {
		visible = append(visible, visibleJob{Path: name, Legs: 1})
	}

	return visible
}

// gitlabRules returns a job's rules, inherited through extends.
func gitlabRules(jobs map[string]countedJob, key string) []map[string]any {
	job := jobs[key]
	if job.Rules != nil {
		return job.Rules
	}

	var parents []string

	switch extends := job.Extends.(type) {
	case string:
		parents = []string{extends}
	case []any:
		for _, parent := range extends {
			parents = append(parents, fmt.Sprint(parent))
		}
	}

	for _, extended := range slices.Backward(parents) {
		parent := gitlabInput.ReplaceAllStringFunc(extended, func(match string) string {
			return goServiceGitLabInputs[gitlabInput.FindStringSubmatch(match)[1]]
		})
		if rules := gitlabRules(jobs, parent); rules != nil {
			return rules
		}
	}

	return nil
}

var gitlabComparison = regexp.MustCompile(`^['"]([^'"]*)['"] (==|!=) ['"]([^'"]*)['"]$`)

// gitlabRulesMatch evaluates the literal comparisons the release child's
// rules make of its inputs; a condition on a CI variable counts as true.
func gitlabRulesMatch(rules []map[string]any) bool {
	if rules == nil {
		return true
	}

	for _, rule := range rules {
		condition, ok := rule["if"].(string)
		if !ok {
			return true
		}

		condition = gitlabInput.ReplaceAllStringFunc(condition, func(match string) string {
			return goServiceGitLabInputs[gitlabInput.FindStringSubmatch(match)[1]]
		})

		matched := true

		for part := range strings.SplitSeq(condition, "&&") {
			comparison := gitlabComparison.FindStringSubmatch(strings.TrimSpace(part))
			if comparison == nil {
				continue
			}

			if (comparison[1] == comparison[3]) != (comparison[2] == "==") {
				matched = false
			}
		}

		if matched {
			return true
		}
	}

	return false
}
