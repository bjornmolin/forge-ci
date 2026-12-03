// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package validate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	appenforcement "github.com/diggsweden/forge-ci/internal/app/enforcement"
	"github.com/diggsweden/forge-ci/internal/docslink"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/enforcement"
	"github.com/diggsweden/forge-ci/internal/domain/output"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// restrictedPoolsGuide is the page that says what a restricted pool refuses
// and how to move a step off it.
const restrictedPoolsGuide = "runners.md#restricted-pools"

var (
	errWorkflowDirectory = errors.New("expected a workflow directory")
	errLocalAction       = errors.New("repository-local action is not inspected; check the referenced action or reusable workflow for restricted profile compatibility")
	errGitLabScript      = errors.New("GitLab script value could not be resolved; check the expanded pipeline")
	errGitLabExtends     = errors.New("extends was not resolved; check the expanded pipeline")
)

// restrictedRule is one rule of the restricted-profile check: what a finding
// means on a restricted pool and what to do about it.
type restrictedRule struct {
	id, name string
	// subject is the first sentence, a format of the job (%[1]q) and the
	// matched token (%[2]s); why says what the pool refuses; fix says what
	// to do instead.
	subject, why, fix string
	// warnOnly findings are warnings whatever the setting says.
	warnOnly bool
}

const (
	jobSets               = "Job %[1]q sets %[2]s."
	jobRuns               = "Job %[1]q runs %[2]s."
	assignedRestrictedUID = "OpenShift restricted-v2 selects a non-root UID from the project's range; restricted-v3 selects a non-root UID inside a required pod user namespace."
)

var (
	ruleContainerOption = restrictedRule{
		id: "R1", name: "container user, host access or privilege", subject: jobSets,
		why: assignedRestrictedUID + " Neither profile permits host access, privileged containers or arbitrary capabilities.",
		fix: "Remove it; the pool grants no host access, other user or privilege.",
	}
	ruleSudo = restrictedRule{
		id: "R2", name: commandSudo, subject: jobRuns,
		why: assignedRestrictedUID + " Neither profile permits privilege escalation, so sudo fails.",
		fix: "Use a job image that already carries what the step needs.",
	}
	rulePackageInstall = restrictedRule{
		id: "R3", name: "package install", subject: jobRuns,
		why: assignedRestrictedUID + " Neither allows a job to install system packages as root.",
		fix: "Bake the package into the job image; a non-root job cannot install one.",
	}
	ruleNestedEngine = restrictedRule{
		id: "R4", name: "nested container engine", subject: jobRuns,
		why: "OpenShift restricted-v2 does not require a pod user namespace. Restricted-v3 requires one (hostUsers: false), but it still does not grant root or the privileges of a build pool.",
		fix: "Run the image build on a dedicated builder pool. Use CI_RUNNER_LABEL_CONTAINER, CI_RUNNER_TAG_CONTAINER, or the appropriate build-runs-on-linux-<arch> or build-runner-tags-linux-<arch> input.",
	}

	// containerfileRules are the rules of a Containerfile's final stage, by
	// the domain's rule id.
	containerfileRules = map[string]restrictedRule{
		domaincontainer.ProfileRootUser: {
			id: "C1", name: "image runs as root", subject: "The final stage sets %[2]s.",
			why: assignedRestrictedUID + " Neither runs the image as root; nonroot-v2 and runAsNonRoot refuse a root image user unless a non-root UID is provided.",
			fix: numericUser,
		},
		domaincontainer.ProfileNamedUser: {
			id: "C2", name: "named USER", subject: "The final stage sets %[2]s.",
			why:      assignedRestrictedUID + " Neither relies on the image's named user; nonroot-v2 and runAsNonRoot need a verifiable non-root UID.",
			fix:      "Set the numeric UID instead, such as USER 65532.",
			warnOnly: true,
		},
		domaincontainer.ProfileWorldWritable: {
			id: "C3", name: "world-writable path", subject: "The final stage runs %[2]s.",
			why: "Any process in the job can then replace what is there, and no pool needs it: restricted-v2 and restricted-v3 run the image's UID in group 0.",
			fix: "Grant group 0 instead: chgrp 0 && chmod g=u, with no world write.",
		},
		domaincontainer.ProfileForeignGroup: {
			id: "C4", name: "group other than 0", subject: "The final stage runs %[2]s without chgrp 0 and chmod g=u.",
			why:      assignedRestrictedUID + " With group 0, a job cannot rely on write permissions granted only to another group.",
			fix:      "Give such paths group 0 and the owner's rights: chgrp 0 && chmod g=u.",
			warnOnly: true,
		},
		domaincontainer.ProfileNoUser: {
			id: "C5", name: "no USER", subject: "The final stage has %[2]s.",
			why:      assignedRestrictedUID + " Neither relies on the base image's user; nonroot-v2 and runAsNonRoot need a verifiable non-root UID.",
			fix:      numericUser,
			warnOnly: true,
		},
	}
)

// numericUser is the fix of an image that runs as root or may.
const numericUser = "Set a numeric USER, such as USER 1000, and make what it writes chgrp 0 && chmod g=u."

// restrictedFinding is one place a workflow asks for what a restricted pool
// refuses. It holds the matched token only, never the line it was found
// on: a run line can carry a secret or an environment value.
type restrictedFinding struct {
	file  string
	line  int
	job   string
	rule  restrictedRule
	token string
}

// RestrictedProfileInput drives the restricted-profile check.
type RestrictedProfileInput struct {
	// Workspace is the checkout whose workflow files are read.
	Workspace string
	// Forge is the forge the check runs on: it reads the workflow files that
	// forge runs, and all of them on any other runner.
	Forge provider.RunnerKind
	// PublishResult optionally publishes a repository-data-free summary.
	PublishResult func(string) error
}

// RestrictedProfile reads the workflow files the forge runs and reports each
// step a restricted job profile (OpenShift restricted-v2 or restricted-v3)
// refuses. The administrator's enforce-restricted-profile decides whether
// the findings fail the job; every finding is listed before that decision.
// A file that cannot be read or parsed makes the result incomplete.
//
// The rules, by job:
//
//   - R1: container.options or services.*.options with --user (or -u),
//     --privileged, --cap-add, --device, --security-opt other than
//     no-new-privileges, --network, --net, --pid, --ipc, --uts or --userns
//     set to host, or a -v, --volume or --mount with an absolute host
//     source; a container or service volume with an absolute host source;
//     a GitLab image whose docker: or kubernetes: user is root or 0; and a
//     GitLab include that sets a non-empty job-user. On GitHub a --user
//     that names the runner's user in group 0, UID:0 with a UID other than
//     0 or ${{ vars.CI_CONTAINER_USER || 'UID:0' }}, is not reported: a
//     GitHub job container needs it to write its workspace, and the pool
//     runs the runner in group 0 too.
//   - R2: sudo as a command.
//   - R3: package installs (apt-get, apt install, dnf, microdnf, yum,
//     zypper, apk add) and
//   - R4: nested container engines (docker, podman, buildah, kaniko and its
//     executor, unshare) as commands, and a GitLab docker:dind service, both
//     only in a job whose runs-on or tags does not name the build pool via
//     a supported selector. Unresolved expressions get advisory findings.
//
// On GitHub a job using only recognized standard GitHub-hosted labels,
// also through a matrix value, is not checked: it never runs on a
// restricted pool.
//
// The final stage of each Containerfile, Dockerfile, *.Containerfile and
// *.Dockerfile outside hidden, node_modules, vendor and testdata directories
// is read too, not a Dockerfile.prod or Containerfile.dev (see
// container.ContainerfileProfile):
//
//   - C1: USER root or 0;
//   - C2: a USER that is a name, not a number;
//   - C3: chmod or COPY/ADD --chmod that grants world write;
//   - C4: chown to a group other than 0 while the stage has no chgrp 0 and
//     chmod g=u;
//   - C5: no USER.
//
// C2, C4 and C5 are warnings whatever the setting says: neither restricted
// SCC rejects an image just because it has one of these findings.
//
// A GitLab job's tags count with << merge keys followed, and a job without
// tags takes default: tags unless its inherit: default leaves them out. A job
// that extends another without its own tags runs on a pool the check cannot
// see, so R3 and R4 remain advisory for it.
//
// It is a heuristic over the text, not a shell parser. A command is a word
// at the start of a line, after ; & | ( or $(, or after a prefix such as
// if, then, do, env or sudo, also on the next line when \ continues the
// line there; a line that starts with # and the rest of a line after a word
// that starts with # are comments, and a word in quotes, the word after
// command -v and a case pattern (podman)) are never commands. Of a key
// given twice the last counts, as GitLab reads it. Commands inside quotes
// ("$(docker ps)"), behind a variable ($SUDO), in a heredoc body or in a
// script file the step calls are not seen, and a heredoc line that starts
// with a matched word is reported. Of .gitlab-ci.yml only the file itself is
// read, every document of it: includes, extends, !reference, default:
// scripts and hidden (.name) jobs are not resolved.
func RestrictedProfile(ctx context.Context, out io.Writer, annot output.Annotator, in RestrictedProfileInput) error {
	policy, err := appenforcement.Resolve(ctx)
	if err != nil {
		return err
	}

	return restrictedProfile(out, annot, in, policy)
}

func restrictedProfile(out io.Writer, annot output.Annotator, in RestrictedProfileInput, policy enforcement.Policy) error {
	root, err := os.OpenRoot(in.Workspace)
	if err != nil {
		return fmt.Errorf("the restricted-profile check cannot open the workspace, set it with --workspace: %w", err)
	}
	defer func() { _ = root.Close() }()

	findings, complete := scanRestrictedProfile(annot, root.FS(), in.Forge)
	eligible := 0

	for _, finding := range findings {
		report, verdict := annot.WarningAt, "Reported only: enforce-restricted-profile=false."

		switch {
		case finding.rule.warnOnly:
			verdict = "Reported only: rule " + finding.rule.id + " is a warning under either setting."
		case policy.EnforceRestrictedProfile:
			report, verdict = annot.ErrorAt, "Blocking: enforce-restricted-profile=true."
		}

		if !finding.rule.warnOnly {
			eligible++
		}

		report(output.Annotation{File: finding.file, Line: finding.line, Title: "restricted-profile " + finding.rule.id + ": " + finding.rule.name},
			"%s: %s %s %s See %s. %s", finding.rule.id, fmt.Sprintf(finding.rule.subject, finding.job, finding.token),
			finding.rule.why, finding.rule.fix, docslink.URL(restrictedPoolsGuide), verdict)
	}

	outcome := ""
	if !complete {
		outcome = "incomplete"
	}

	var publishErr error

	if in.PublishResult != nil {
		status := "clean"

		switch {
		case !complete:
			status = "incomplete"
		case len(findings) > 0:
			status = "findings"
		}

		publishErr = in.PublishResult(fmt.Sprintf("%s (%d findings)", status, len(findings)))
	}

	return errors.Join(publishErr, appenforcement.FindingsCountsFor(out, policy, enforcement.RestrictedProfile, len(findings), eligible, outcome))
}

// gitlabCI is GitLab's pipeline file.
const gitlabCI = ".gitlab-ci.yml"

// forgejoWorkflowDirs are the directories Forgejo reads workflows from, in
// its order: it reads the first that exists and no other.
var forgejoWorkflowDirs = []string{".forgejo/workflows", ".gitea/workflows", ".github/workflows"}

// workflowFiles returns the workflow files forge runs: GitHub's
// .github/workflows/*.yml and *.yaml; Forgejo's first directory of
// forgejoWorkflowDirs, subdirectories included, as Forgejo reads it; GitLab's
// .gitlab-ci.yml. On any other runner it returns those of every forge.
func workflowFiles(fsys fs.FS, forge provider.RunnerKind, missed func(string, error)) []string {
	switch forge {
	case provider.RunnerGitHub:
		return yamlFiles(fsys, ".github/workflows", missed)
	case provider.RunnerGitLab:
		return []string{gitlabCI}
	case provider.RunnerForgejo:
		for _, dir := range forgejoWorkflowDirs {
			if info, err := fs.Stat(fsys, dir); err == nil {
				if !info.IsDir() {
					missed(dir, errWorkflowDirectory)

					return nil
				}

				return yamlTree(fsys, dir, missed)
			} else if !errors.Is(err, fs.ErrNotExist) {
				missed(dir, err)

				return nil
			}
		}

		return nil
	default:
		return slices.Concat(yamlFiles(fsys, ".forgejo/workflows", missed), yamlFiles(fsys, ".github/workflows", missed), []string{gitlabCI})
	}
}

// yamlFiles returns the *.yml and *.yaml files of dir, in name order.
func yamlFiles(fsys fs.FS, dir string, missed func(string, error)) []string {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			missed(dir, err)
		}

		return nil
	}

	var files []string

	for _, entry := range entries {
		if !entry.IsDir() && isWorkflowYAML(entry.Name()) {
			files = append(files, path.Join(dir, entry.Name()))
		}
	}

	return files
}

// yamlTree returns the *.yml and *.yaml files under dir, in path order.
func yamlTree(fsys fs.FS, dir string, missed func(string, error)) []string {
	var files []string

	_ = fs.WalkDir(fsys, dir, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			missed(file, err)
		} else if !entry.IsDir() && isWorkflowYAML(file) {
			files = append(files, file)
		}

		return nil
	})

	return files
}

func isWorkflowYAML(file string) bool {
	return strings.HasSuffix(file, ".yml") || strings.HasSuffix(file, ".yaml")
}

// scanRestrictedProfile returns the findings of every workflow file forge
// runs and every Containerfile in fsys, in file order, and whether every
// file was read. A file that cannot be read or parsed is named as not
// checked, a warning; the forge refuses to run such a workflow anyway.
func scanRestrictedProfile(annot output.Annotator, fsys fs.FS, forge provider.RunnerKind) ([]restrictedFinding, bool) {
	var findings []restrictedFinding

	complete := true

	missed := func(file string, err error) {
		notChecked(annot, file, err)

		complete = false
	}
	for _, file := range workflowFiles(fsys, forge, missed) {
		body, err := fs.ReadFile(fsys, file)
		if errors.Is(err, fs.ErrNotExist) && file == gitlabCI {
			continue
		}

		// A .github file runs on GitHub, unless the forge is Forgejo, which
		// reads it when it has no directory of its own: there ubuntu-latest
		// names a self-hosted runner.
		github := forge == provider.RunnerGitHub || (forge != provider.RunnerForgejo && strings.HasPrefix(file, ".github/"))

		var found []restrictedFinding
		if err == nil {
			found, err = scanWorkflowFile(file, body, github, func(err error) { missed(file, err) })
		}

		if err != nil {
			missed(file, err)

			continue
		}

		findings = append(findings, found...)
	}

	images, read := scanContainerfiles(annot, fsys)

	return append(findings, images...), complete && read
}

// notChecked warns that a file was not checked. The file name and the error,
// which can repeat it, come from the repository: the annotator keeps them on
// the warning's own line, so a name with a line break cannot start a runner
// command.
func notChecked(annot output.Annotator, file string, err error) {
	annot.Warningf("restricted-profile: %q not checked: %v", file, err)
}

// skippedDirs are directories whose Containerfiles are not the project's
// images: dependencies and test fixtures. Hidden directories are skipped too.
var skippedDirs = []string{"node_modules", "vendor", "testdata"}

// isContainerfile reports whether a file name is a Containerfile or a
// Dockerfile: Containerfile, Dockerfile, *.Containerfile, *.Dockerfile.
func isContainerfile(name string) bool {
	return name == "Containerfile" || name == "Dockerfile" ||
		strings.HasSuffix(name, ".Containerfile") || strings.HasSuffix(name, ".Dockerfile")
}

// scanContainerfiles returns the findings of every Containerfile in fsys, in
// path order, and whether every one was read. One that cannot be read is
// named as not checked.
func scanContainerfiles(annot output.Annotator, fsys fs.FS) ([]restrictedFinding, bool) {
	var findings []restrictedFinding

	complete := true

	_ = fs.WalkDir(fsys, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			notChecked(annot, file, err)

			complete = false

			return nil
		}

		name := entry.Name()
		if entry.IsDir() {
			if file != "." && (strings.HasPrefix(name, ".") || slices.Contains(skippedDirs, name)) {
				return fs.SkipDir
			}

			return nil
		}

		if !entry.Type().IsRegular() || !isContainerfile(name) {
			return nil
		}

		body, readErr := fs.ReadFile(fsys, file)
		if readErr != nil {
			notChecked(annot, file, readErr)

			complete = false

			return nil
		}

		for _, finding := range domaincontainer.ContainerfileProfile(string(body)) {
			findings = append(findings, restrictedFinding{file: file, line: finding.Line, rule: containerfileRules[finding.Rule], token: finding.Token})
		}

		return nil
	})

	return findings, complete
}

// scanWorkflowFile scans each document of a workflow file: a GitLab file
// can start with a spec: header document. github says whether the file
// runs on GitHub (see restrictedScan.actions).
func scanWorkflowFile(file string, body []byte, github bool, missed func(error)) ([]restrictedFinding, error) {
	scan := &restrictedScan{file: file, missed: missed}
	decoder := yaml.NewDecoder(bytes.NewReader(body))

	for {
		var doc yaml.Node

		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return scan.findings, nil
		}

		if err != nil {
			return nil, fmt.Errorf("parse workflow YAML: %w", err)
		}

		if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
			continue
		}

		if file == gitlabCI {
			scan.gitlab(doc.Content[0])
		} else {
			scan.actions(doc.Content[0], github)
		}
	}
}

type restrictedScan struct {
	file     string
	findings []restrictedFinding
	missed   func(error)
}

func (scan *restrictedScan) add(line int, job string, rule restrictedRule, token string) {
	finding := restrictedFinding{file: scan.file, line: line, job: job, rule: rule, token: token}
	if !slices.Contains(scan.findings, finding) {
		scan.findings = append(scan.findings, finding)
	}
}

// actions scans a Forgejo or GitHub Actions workflow. On GitHub, which
// github says, a job on GitHub-hosted labels is skipped and a container
// may run as the runner's user.
func (scan *restrictedScan) actions(top *yaml.Node, github bool) {
	jobs := mappingValue(top, "jobs")

	for job, spec := range mappingPairs(jobs) {
		runsOn := mappingValue(spec, "runs-on")
		if github && hostedJob(spec) {
			continue
		}

		scan.localAction(mappingValue(spec, "uses"), job)
		scan.container(mappingValue(spec, "container"), job, github)

		for _, service := range mappingPairs(mappingValue(spec, "services")) {
			scan.container(service, job, github)
		}

		route := runnerRoute(runsOn)

		steps := mappingValue(spec, "steps")
		if steps == nil || steps.Kind != yaml.SequenceNode {
			continue
		}

		for _, step := range steps.Content {
			scan.localAction(mappingValue(step, "uses"), job)
			scan.script(mappingValue(step, "run"), job, route)
		}
	}
}

func (scan *restrictedScan) localAction(uses *yaml.Node, job string) {
	uses = unalias(uses)
	if value, ok := resolvedScalar(uses); ok && strings.HasPrefix(strings.TrimSpace(value), "./") {
		scan.missed(fmt.Errorf("job %q line %d: %w", job, uses.Line, errLocalAction))
	}
}

// container reports the options and volumes of a job's container or
// service that a restricted pool refuses: another user, host access or
// privileges. On GitHub, which github says, the runner's user is not
// another user.
func (scan *restrictedScan) container(container *yaml.Node, job string, github bool) {
	if options := mappingValue(container, "options"); options != nil {
		if text, ok := resolvedScalar(options); ok {
			for _, option := range refusedOptions(text, github) {
				scan.add(options.Line, job, ruleContainerOption, "the container option "+option)
			}
		}
	}

	volumes := mappingValue(container, "volumes")
	if volumes == nil || volumes.Kind != yaml.SequenceNode {
		return
	}

	for _, volume := range volumes.Content {
		value, _ := resolvedScalar(volume)
		if source := hostSource(value); source != "" {
			scan.add(volume.Line, job, ruleContainerOption, "the volume with the host path "+source)
		}
	}
}

// gitlabInclude is the key of .gitlab-ci.yml's includes.
const gitlabInclude = "include"

// gitlabKeywords are the top-level keys of .gitlab-ci.yml that are not jobs.
var gitlabKeywords = []string{"default", gitlabInclude, "stages", "variables", "workflow", "spec", "image", "services", "cache", "before_script", "after_script"}

// gitlab scans .gitlab-ci.yml.
func (scan *restrictedScan) gitlab(top *yaml.Node) {
	defaults := mappingValue(top, "default")
	defaultTags := mappingValue(defaults, "tags")

	for name, spec := range mappingPairs(top) {
		if name == gitlabInclude {
			scan.includes(spec)

			continue
		}

		if strings.HasPrefix(name, ".") || slices.Contains(gitlabKeywords, name) || spec.Kind != yaml.MappingNode {
			continue
		}

		if extends := mappingValue(spec, "extends"); extends != nil {
			scan.missed(fmt.Errorf("job %q line %d: %w", name, extends.Line, errGitLabExtends))
		}

		route := gitlabRoute(spec, defaultTags)
		scan.gitlabImage(gitlabJobValue(spec, defaults, "image"), name)

		if route != routeBuilder {
			scan.gitlabServices(gitlabJobValue(spec, defaults, "services"), name, route)
		}

		for _, key := range []string{"before_script", "script", "after_script"} {
			value := mappingValue(spec, key)
			if key != "script" {
				value = gitlabJobValue(spec, defaults, key)
			}

			scan.gitlabScript(value, name, route, 0, make(map[*yaml.Node]int))
		}
	}
}

func gitlabJobValue(spec, defaults *yaml.Node, key string) *yaml.Node {
	if value := mappingValue(spec, key); value != nil {
		return value
	}

	if mappingValue(spec, "extends") != nil || !inheritsGitLabDefault(spec, key) {
		return nil
	}

	return mappingValue(defaults, key)
}

// GitLab permits command arrays nested up to ten levels. visited records
// the shallowest completed visit to a sequence, or -1 while it is active.
func (scan *restrictedScan) gitlabScript(node *yaml.Node, job string, route profileRoute, depth int, visited map[*yaml.Node]int) {
	value := unalias(node)
	if value == nil || value.Tag == "!!null" {
		return
	}

	previous, seen := visited[value]
	switch {
	case depth > 10 || (seen && previous == -1) || value.Tag == "!reference" || (value.Kind != yaml.SequenceNode && value.Kind != yaml.ScalarNode):
		scan.missed(fmt.Errorf("job %q line %d: %w", job, node.Line, errGitLabScript))
	case value.Kind == yaml.SequenceNode:
		if seen && previous <= depth {
			return
		}

		visited[value] = -1
		for _, item := range value.Content {
			scan.gitlabScript(item, job, route, depth+1, visited)
		}

		visited[value] = depth
	default:
		scan.script(value, job, route)
	}
}

// gitlabImage reports an image: whose docker: or kubernetes: user is root.
func (scan *restrictedScan) gitlabImage(image *yaml.Node, job string) {
	for _, executor := range []string{"docker", "kubernetes"} {
		user := mappingValue(mappingValue(image, executor), "user")
		value, _ := resolvedScalar(user)

		if name, _, _ := strings.Cut(strings.TrimSpace(value), ":"); name == "root" || name == "0" {
			scan.add(user.Line, job, ruleContainerOption, "image: "+executor+": user: "+name)
		}
	}
}

// gitlabServices reports a Docker-in-Docker service, an image name that
// contains dind, such as docker:27-dind.
func (scan *restrictedScan) gitlabServices(services *yaml.Node, job string, route profileRoute) {
	if services == nil || services.Kind != yaml.SequenceNode {
		return
	}

	for _, service := range services.Content {
		image := service
		if mappingValue(service, "name") != nil {
			image = mappingValue(service, "name")
		}

		if name, ok := resolvedScalar(image); ok && strings.Contains(name, "dind") {
			scan.add(image.Line, job, ruleForRoute(ruleNestedEngine, route), "a DinD service")
		}
	}
}

// gitlabRoute classifies a job's runner pool from its
// own tags, merged ones included, or else from default: tags. A job whose
// inherit: default is false, or a list without
// tags, does not take default: tags. A job that extends another without its
// own tags takes them from a template the check does not resolve; its pool
// is unknown, so R3 and R4 are advisory for it.
func gitlabRoute(spec, defaultTags *yaml.Node) profileRoute {
	tags := mappingValue(spec, "tags")

	switch {
	case tags != nil:
		return runnerRoute(tags)
	case mappingValue(spec, "extends") != nil:
		return routeUnknown
	case inheritsGitLabDefault(spec, "tags"):
		return runnerRoute(defaultTags)
	default:
		return routeOrdinary
	}
}

// inheritsGitLabDefault reads inherit: default for one supported keyword.
func inheritsGitLabDefault(spec *yaml.Node, name string) bool {
	inherit := mappingValue(mappingValue(spec, "inherit"), "default")

	switch {
	case inherit == nil:
		return true
	case inherit.Kind == yaml.SequenceNode:
		return slices.ContainsFunc(inherit.Content, func(key *yaml.Node) bool {
			value, ok := resolvedScalar(key)

			return ok && value == name
		})
	default:
		return inherit.Value != "false"
	}
}

// includes reports each include that passes a component a non-empty
// job-user, the UID a forge-ci component's job runs as.
func (scan *restrictedScan) includes(node *yaml.Node) {
	entries := []*yaml.Node{node}
	if node.Kind == yaml.SequenceNode {
		entries = node.Content
	}

	for _, entry := range entries {
		user := mappingValue(mappingValue(entry, "inputs"), "job-user")
		if value, ok := resolvedScalar(user); ok && strings.TrimSpace(value) != "" {
			component, _ := resolvedScalar(mappingValue(entry, "component"))
			scan.add(user.Line, componentName(component), ruleContainerOption, "job-user")
		}
	}
}

// componentName is the component's name without its host, path or
// version: check for $CI_SERVER_FQDN/group/forge-ci/check@<sha>.
func componentName(component string) string {
	name, _, _ := strings.Cut(path.Base(component), "@")
	if name == "" || name == "." {
		return gitlabInclude
	}

	return name
}

// script scans one run: or script: value for commands.
func (scan *restrictedScan) script(node *yaml.Node, job string, route profileRoute) {
	text, ok := resolvedScalar(node)
	if !ok {
		return
	}

	// A block scalar's text starts on the line after its indicator.
	first := node.Line
	if node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		first++
	}

	for _, hit := range scriptCommands(text) {
		if route.permits(hit) {
			continue
		}

		scan.add(first+hit.line, job, ruleForRoute(hit.rule, route), hit.token)
	}
}

func ruleForRoute(rule restrictedRule, route profileRoute) restrictedRule {
	if rule != ruleSudo && route == routeUnknown {
		rule.warnOnly = true
		rule.why = "Runner pool unresolved; verify the job's effective runner configuration. " + rule.why
	}

	if rule.id == ruleNestedEngine.id {
		switch route {
		case routeKaniko:
			rule.why = "The kaniko-userns lane supports Kaniko, not nested container engines or DinD."
			rule.fix = "Use Kaniko here, route rootless Buildah or Podman to nested-container, or move Docker-only work to a Docker-capable runner."
		case routeNested:
			rule.why = "The nested-container lane supports rootless Buildah or Podman; it is not a Docker or privileged DinD lane."
			rule.fix = "Use rootless Buildah or Podman here, route Kaniko to kaniko-userns, or move Docker-only work to a Docker-capable runner."
		case routeOrdinary, routeBuilder, routeUnknown:
		}
	}

	return rule
}

// valueOptions are the container options read with their value, given
// after = or as the next word.
var valueOptions = []string{"--user", "-u", "--cap-add", "--device", "--security-opt", "--network", "--net", "--pid", "--ipc", "--uts", "--userns", "-v", "--volume", "--mount"}

// refusedOptions returns the container options of an options: value that a
// restricted pool refuses, as they are reported: another user, privileges,
// a device, a host namespace or a host path. --security-opt
// no-new-privileges only hardens the container and is not reported, nor,
// when github is set, a --user that names the runner's user.
func refusedOptions(text string, github bool) []string {
	var refused []string

	words := optionWords(text)

	for at := 0; at < len(words); at++ {
		name, value, inline := strings.Cut(words[at], "=")
		if !slices.Contains(valueOptions, name) {
			if name == "--privileged" {
				refused = append(refused, name)
			}

			continue
		}

		if !inline && at+1 < len(words) {
			at++
			value = words[at]
		}

		if option := refusedOption(name, value, github); option != "" {
			refused = append(refused, option)
		}
	}

	return refused
}

// refusedOption returns how one option of valueOptions with its value is
// reported, or "" when a restricted pool does not refuse it.
func refusedOption(name, value string, github bool) string {
	switch name {
	case "--user", "-u":
		if github && runnersUser.MatchString(value) {
			return ""
		}

		return name
	case "--cap-add", "--device":
		return name
	case "--security-opt":
		if slices.Contains([]string{"no-new-privileges", "no-new-privileges:true", "no-new-privileges=true"}, value) {
			return ""
		}

		return name
	case "-v", "--volume":
		if source := hostSource(value); source != "" {
			return name + " with the host path " + source
		}
	case "--mount":
		if source := mountSource(value); source != "" {
			return name + " with the host path " + source
		}
	default:
		if value == "host" {
			return name + "=host"
		}
	}

	return ""
}

// runnersUser is the --user of a GitHub job container that runs as the
// runner's user in group 0, as forge-ci's GitHub workflows set it: UID:0
// with a UID other than 0, or CI_CONTAINER_USER with such a fallback. The
// job container's workspace and HOME belong to the runner's user, and a
// restricted pool runs the runner in group 0 too; see runtime-images.md,
// GitHub container jobs.
var runnersUser = regexp.MustCompile(`^(?:[1-9][0-9]*:0|\$\{\{\s*vars\.CI_CONTAINER_USER\s*\|\|\s*'[1-9][0-9]*:0'\s*\}\})$`)

// optionWords splits an options: value into words; a ${{ }} expression,
// spaces and all, is one word.
func optionWords(text string) []string {
	var words []string

	for word := range strings.FieldsSeq(text) {
		last := len(words) - 1
		if last >= 0 && strings.Contains(words[last], "${{") && !strings.HasSuffix(words[last], "}}") {
			words[last] += " " + word

			continue
		}

		words = append(words, word)
	}

	return words
}

// hostSource returns the host path of a source:target volume, or "" when
// its source is a volume name or it has none.
func hostSource(volume string) string {
	if source, _, ok := strings.Cut(volume, ":"); ok && strings.HasPrefix(source, "/") {
		return source
	}

	return ""
}

// mountSource returns the host path a --mount value binds, or "".
func mountSource(mount string) string {
	for field := range strings.SplitSeq(mount, ",") {
		if key, value, _ := strings.Cut(field, "="); (key == "source" || key == "src") && strings.HasPrefix(value, "/") {
			return value
		}
	}

	return ""
}

type profileRoute uint8

const (
	routeOrdinary profileRoute = iota
	routeBuilder
	routeUnknown
	routeKaniko
	routeNested
)

func (route profileRoute) permits(hit commandHit) bool {
	if route == routeBuilder {
		return hit.rule != ruleSudo
	}

	if hit.rule != ruleNestedEngine {
		return false
	}

	switch route {
	case routeKaniko:
		return hit.token == "kaniko" || hit.token == "kaniko executor"
	case routeNested:
		return hit.token == "buildah" || hit.token == "podman"
	default:
		return false
	}
}

var builderSelector = regexp.MustCompile(`^(?:\$\{\{\s*(?:vars\.CI_RUNNER_LABEL_CONTAINER(?:_ARM64)?|inputs\['build-runs-on-linux-(?:amd64|arm64)'\]|fromJSON\(\s*inputs\[(?:'build-runs-on-linux-(?:amd64|arm64)'|format\('build-runs-on-linux-\{0\}',\s*matrix\.arch\))\]\s*\))\s*\}\}|\$CI_RUNNER_TAG_CONTAINER(?:_ARM64)?|\$\{CI_RUNNER_TAG_CONTAINER(?:_ARM64)?\}|\$\[\[\s*inputs\.build-runner-tags-linux-(?:amd64|arm64)\s*\]\])$`)

// runnerRoute recognizes whole selectors only. A fallback or other dynamic
// expression can select a different pool, so it is advisory, never exempt.
func runnerRoute(node *yaml.Node) profileRoute {
	node = unalias(node)
	if node == nil {
		return routeOrdinary
	}

	if node.Kind == yaml.SequenceNode {
		route := routeOrdinary

		for _, item := range node.Content {
			itemRoute := scalarRunnerRoute(item)
			switch {
			case itemRoute == routeUnknown:
				return routeUnknown
			case itemRoute == routeOrdinary:
				continue
			case route != routeOrdinary && route != itemRoute:
				return routeUnknown
			default:
				route = itemRoute
			}
		}

		return route
	}

	return scalarRunnerRoute(node)
}

func scalarRunnerRoute(node *yaml.Node) profileRoute {
	value, ok := resolvedScalar(node)
	if !ok {
		return routeUnknown
	}

	value = strings.TrimSpace(value)
	switch value {
	case "kaniko-userns":
		return routeKaniko
	case "nested-container":
		return routeNested
	}

	if builderSelector.MatchString(value) {
		return routeBuilder
	}

	if strings.Contains(value, "$") {
		return routeUnknown
	}

	return routeOrdinary
}

// matrixLabel is a runs-on of one matrix value, ${{ matrix.os }}.
var matrixLabel = regexp.MustCompile(`^\$\{\{\s*matrix\.([A-Za-z0-9_-]+)\s*\}\}$`)

// hostedJob reports whether a job runs only on GitHub-hosted labels: its
// runs-on names only such labels, or it is one matrix value whose literal
// list, with the values include adds, names only such labels.
func hostedJob(spec *yaml.Node) bool {
	runsOn := mappingValue(spec, "runs-on")

	value, _ := resolvedScalar(runsOn)

	key := matrixLabel.FindStringSubmatch(strings.TrimSpace(value))
	if key == nil {
		return hostedLabels(runsOn)
	}

	matrix := mappingValue(mappingValue(spec, "strategy"), "matrix")

	values := mappingValue(matrix, key[1])
	if values == nil || values.Kind != yaml.SequenceNode || len(values.Content) == 0 {
		return false
	}

	labels := slices.Clone(values.Content)

	if include := mappingValue(matrix, "include"); include != nil && include.Kind == yaml.SequenceNode {
		for _, entry := range include.Content {
			if label := mappingValue(entry, key[1]); label != nil {
				labels = append(labels, label)
			}
		}
	}

	return !slices.ContainsFunc(labels, func(label *yaml.Node) bool { return !hostedLabels(label) })
}

// Standard GitHub-hosted image labels. Custom larger-runner labels and new
// labels not listed here are checked rather than inferred from a prefix.
var githubHostedLabels = []string{
	"ubuntu-latest", "ubuntu-22.04", "ubuntu-24.04", "ubuntu-26.04",
	"ubuntu-22.04-arm", "ubuntu-24.04-arm", "ubuntu-26.04-arm", "ubuntu-slim",
	"macos-latest", "macos-14", "macos-15", "macos-26", "macos-15-intel", "macos-26-intel",
	"windows-latest", "windows-2022", "windows-2025", "windows-11-arm",
}

// hostedLabels reports whether runs-on names only standard GitHub-hosted labels.
func hostedLabels(node *yaml.Node) bool {
	labels := []*yaml.Node{node}
	if node != nil && node.Kind == yaml.SequenceNode {
		labels = node.Content
	}

	if len(labels) == 0 {
		return false
	}

	for _, label := range labels {
		value, ok := resolvedScalar(label)
		if !ok || !slices.Contains(githubHostedLabels, strings.ToLower(strings.TrimSpace(value))) {
			return false
		}
	}

	return true
}

// mappingValue returns the value of key in a mapping node, or nil. Of a key
// given twice it returns the last, as GitLab's and most YAML 1.1 parsers
// take it: the first would let a second script: hide from the check.
func mappingValue(node *yaml.Node, key string) *yaml.Node {
	var found *yaml.Node

	for name, value := range mappingPairs(node) {
		if name == key {
			found = value
		}
	}

	return found
}

// mappingPairs yields a mapping node's scalar keys and their values,
// following aliases and << merge keys. A merged mapping's pairs come before
// the mapping's own, and of a merged list the later mapping's before the
// earlier's, so the last pair of a key is the one YAML takes.
func mappingPairs(node *yaml.Node) func(yield func(string, *yaml.Node) bool) {
	return func(yield func(string, *yaml.Node) bool) {
		mappingPairsOnce(node, map[*yaml.Node]bool{}, yield)
	}
}

// mappingPairsOnce is mappingPairs over each mapping at most once, so merge
// keys that refer to each other end. It returns false when yield stopped.
func mappingPairsOnce(node *yaml.Node, seen map[*yaml.Node]bool, yield func(string, *yaml.Node) bool) bool {
	node = unalias(node)
	if node == nil || node.Kind != yaml.MappingNode || seen[node] {
		return true
	}

	seen[node] = true

	for pair := 0; pair+1 < len(node.Content); pair += 2 {
		if node.Content[pair].Tag != "!!merge" {
			continue
		}

		merged := []*yaml.Node{unalias(node.Content[pair+1])}
		if merged[0] != nil && merged[0].Kind == yaml.SequenceNode {
			merged = merged[0].Content
		}

		for _, source := range slices.Backward(merged) {
			if !mappingPairsOnce(source, seen, yield) {
				return false
			}
		}
	}

	for pair := 0; pair+1 < len(node.Content); pair += 2 {
		key, ok := resolvedScalar(node.Content[pair])
		if !ok || node.Content[pair].Tag == "!!merge" {
			continue
		}

		if !yield(key, unalias(node.Content[pair+1])) {
			return false
		}
	}

	return true
}

// unalias returns the node an alias refers to, or node itself.
func unalias(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}

	return node
}

// commandHit is one matched command in a script, by line within the script.
type commandHit struct {
	line  int
	rule  restrictedRule
	token string
}

// commandPrefixes are words after which the next word is still a command.
var commandPrefixes = []string{"if", "then", "else", "elif", "do", "while", "until", "!", "{", "time", "exec", "command", "nohup", "env", "xargs", commandSudo}

// commandSudo is sudo, a command and a prefix of the next one.
const commandSudo = "sudo"

// assignment is a leading NAME=value of a simple command.
var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// scriptCommands returns the matched commands of a script, line by line.
func scriptCommands(text string) []commandHit {
	var hits []commandHit

	start := true

	for index, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			start = true

			continue
		}

		// A line continued with \ goes on with the next one, whose first
		// word is a command only when this line ends where one starts:
		// after && or | or a prefix such as sudo.
		line, continued := strings.CutSuffix(line, `\`)
		words, pending := shellWords(line, start)
		found, open := lineCommands(index, words)
		hits = append(hits, found...)
		start = !continued || pending || open
	}

	return hits
}

// lineCommands returns the matched commands among a line's words. The
// second result says whether the line ends with a prefix, such as sudo,
// whose command is on the next line.
func lineCommands(line int, words []shellWord) ([]commandHit, bool) {
	var hits []commandHit

	for at := 0; at < len(words); at++ {
		if !words[at].command {
			continue
		}

		word := words[at].text
		next := ""

		if at+1 < len(words) {
			next = words[at+1].text
		}

		isAssignment := assignment.MatchString(word)
		if rule, token := commandRule(word, commandArgs(words, at)); token != "" && !isAssignment {
			hits = append(hits, commandHit{line: line, rule: rule, token: token})
		}

		// The word after an assignment or a prefix is a command too; a
		// prefix's own options are skipped. command -v and -V only look a
		// command up.
		lookup := path.Base(word) == "command" && (next == "-v" || next == "-V")
		if !isAssignment && (!slices.Contains(commandPrefixes, path.Base(word)) || lookup) {
			continue
		}

		for at+1 < len(words) && strings.HasPrefix(words[at+1].text, "-") {
			at++
		}

		if at+1 == len(words) {
			return hits, true
		}

		words[at+1].command = true
	}

	return hits, false
}

// commandArgs returns the words after the command at words[at] up to the
// next command.
func commandArgs(words []shellWord, at int) []string {
	var args []string

	for _, word := range words[at+1:] {
		if word.command {
			break
		}

		args = append(args, word.text)
	}

	return args
}

// installVerbs are the subcommands of apt and apk that install packages.
var installVerbs = map[string]string{"apt": "install", "apk": "add"}

// commandRule returns the rule a command word breaks, and the token to
// report, or an empty token when it breaks none. args are its arguments,
// options included: apt -y install and apk --no-cache add install.
func commandRule(word string, args []string) (restrictedRule, string) {
	switch name := path.Base(word); name {
	case commandSudo:
		return ruleSudo, name
	case "apt-get", "dnf", "microdnf", "yum", "zypper":
		return rulePackageInstall, name
	case "apt", "apk":
		if verb := installVerbs[name]; slices.Contains(args, verb) {
			return rulePackageInstall, name + " " + verb
		}
	case "docker", "podman", "buildah", "kaniko", "unshare":
		return ruleNestedEngine, name
	case "executor":
		if strings.Contains(word, "kaniko") {
			return ruleNestedEngine, "kaniko executor"
		}
	}

	return restrictedRule{}, ""
}

// shellWord is one word of a script line and whether it is in command
// position.
type shellWord struct {
	text    string
	command bool
}

// shellWords splits a line into words. Quoted text stays in its word, with
// its quotes, so it never equals a command name; ; & | ( $( and a backtick,
// opening or closing, start a new command, ) ends a word, and a word that
// starts with # starts a comment. A word in command position that a ) with
// no ( or $( open on the line ends is a case pattern, podman), not a
// command; the word after it is one. start says whether the line's first
// word is in command position. The second result says whether the line
// ends where a command starts, after ; & or |.
func shellWords(line string, start bool) ([]shellWord, bool) {
	split := &wordSplitter{command: start}
	runes := []rune(line)

	for index := 0; index < len(runes); index++ {
		char := runes[index]
		if split.quote != 0 || char == '\'' || char == '"' {
			split.quoted(char)

			continue
		}

		switch {
		case char == '#' && split.current.Len() == 0:
			return split.done()
		case char == ')':
			split.closeParen()
		case unicode.IsSpace(char):
			split.flush()
		case char == '$' && index+1 < len(runes) && runes[index+1] == '(', char == '(':
			split.startCommand()
			split.open++

			if char == '$' {
				index++
			}
		case strings.ContainsRune(";&|`", char):
			split.startCommand()
		default:
			split.current.WriteRune(char)
		}
	}

	return split.done()
}

// wordSplitter is the state of shellWords: the words so far, the word being
// read, the quote it is in, whether it is in command position, and how many
// ( and $( are open.
type wordSplitter struct {
	words   []shellWord
	current strings.Builder
	quote   rune
	command bool
	open    int
}

// quoted adds a character of quoted text, or a quote that opens or closes it.
func (split *wordSplitter) quoted(char rune) {
	split.current.WriteRune(char)

	switch {
	case split.quote == 0:
		split.quote = char
	case char == split.quote:
		split.quote = 0
	}
}

// flush ends the word being read; the next one is not in command position.
func (split *wordSplitter) flush() {
	if split.current.Len() > 0 {
		split.words = append(split.words, shellWord{text: split.current.String(), command: split.command})
		split.current.Reset()
		split.command = false
	}
}

// startCommand ends the word being read; the next one is a command.
func (split *wordSplitter) startCommand() {
	split.flush()
	split.command = true
}

// closeParen ends a subshell or command substitution, or a case pattern
// when none is open.
func (split *wordSplitter) closeParen() {
	if split.open > 0 || !split.command || split.current.Len() == 0 {
		split.open = max(split.open-1, 0)
		split.flush()

		return
	}

	split.command = false
	split.flush()
	split.command = true
}

func (split *wordSplitter) done() ([]shellWord, bool) {
	split.flush()

	return split.words, split.command
}
