// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package version

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/domain/ci"
	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/output"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/domain/projecttype"
	domainversion "github.com/diggsweden/forge-ci/internal/domain/version"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

// BumpPlanInput drives BumpPlan.
type BumpPlanInput struct {
	PlanJSON      string
	Version       string
	ChangelogFile string
	MavenCLIOpts  []string
	XcconfigFile  string
	// Patches select prepared native-tool bumps instead of running those
	// tools: one per key-free job, applied together.
	Patches       []PreparedPatch
	ReleasePolicy string
	// ProjectTypes, when set, runs the native tools of these project types
	// alone, for the plan's projects of them: a key-free job whose image
	// carries one toolchain prepares its share of a patch the release job
	// applies whole. It takes no patch.
	ProjectTypes []projecttype.Type
	// PathsFile, with a patch, receives the repository-relative paths the
	// bump wrote besides the root CHANGELOG.md, one a line, for
	// commit-changelog-release --include-paths-file: the native files the
	// patch changed, the changelog copies and the text-written version files.
	PathsFile string
	// PatchOutput, when the native tools run, receives the patch of their
	// changes to the plan's native version files, for a later run's
	// Patches; its digest is the patch-digest output.
	PatchOutput string
}

// PreparedPatch is a key-free job's native version patch and the sha256 that
// job reported for it.
type PreparedPatch struct {
	Path   string
	SHA256 string
}

// defaultChangelogFile is the path the changelog verbs assume when the caller
// names none. Shared so the three defaulting sites cannot drift apart.
const defaultChangelogFile = "CHANGELOG.md"

// BumpPlan applies every planned version mutation in one working tree. This is
// deliberately sequential: one release produces one commit from one authorized
// source SHA rather than a matrix of jobs racing to advance the same branch.
func BumpPlan(ctx context.Context, ops BumpOps, sink ci.OutputSink, out, stderr io.Writer, annot output.Annotator, in BumpPlanInput) error {
	plan, err := parseBumpPlan(in)
	if err != nil {
		return err
	}

	if !plan.Targets.VersionBump.Runs {
		if err := writeNativePatch(ctx, ops.Git, sink, in.PatchOutput, nil); err != nil {
			return err
		}

		return setBumpPlanPattern(ctx, sink, "")
	}

	items := plannedBumpItems(plan.Targets.VersionBump.Items, in.ProjectTypes)

	if err := refuseUnlistedNativeWrites(in, items); err != nil {
		return err
	}

	changelogPath, body, err := readPlanChangelog(in.ChangelogFile)
	if err != nil {
		return err
	}
	// Validate the engine-owned local prerequisites for every item before changing
	// the first project. This is not rollback of later tool or filesystem failures.
	inputs, err := preflightBumpPlan(ops, items, in)
	if err != nil {
		return err
	}

	if err := validatePlanBumpAliases(inputs, changelogPath); err != nil {
		return err
	}

	var written []string

	if len(in.Patches) > 0 {
		native, err := applyPlannedNativeBumps(ctx, ops.Git, inputs, in, out)
		if err != nil {
			return err
		}

		written = native
	}

	pathspecs := pathspecSet{seen: make(map[string]struct{})}

	bumped, err := bumpPlanItems(ctx, ops, out, stderr, annot, in, items, inputs, body, &pathspecs)
	if err != nil {
		return err
	}

	written = append(written, bumped...)

	for pathspec := range strings.FieldsSeq(plan.FilePattern) {
		pathspecs.add(pathspec)
	}

	if err := writeBumpPlanPaths(in.PathsFile, written); err != nil {
		return err
	}

	if err := writeNativePatch(ctx, ops.Git, sink, in.PatchOutput, nativePathspecs(items, inputs)); err != nil {
		return err
	}

	return setBumpPlanPattern(ctx, sink, strings.Join(pathspecs.list, " "))
}

// refuseUnlistedNativeWrites refuses a paths file the engine could not fill:
// native tools may write files the engine cannot list, so their writes must
// come from prepared patches.
func refuseUnlistedNativeWrites(in BumpPlanInput, items []pipeline.PlannedArtifact) error {
	if in.PathsFile != "" && len(in.Patches) == 0 && slices.ContainsFunc(items, func(item pipeline.PlannedArtifact) bool { return nativeBump(item.ProjectType) }) {
		return fmt.Errorf("paths-file names what a prepared patch's bump wrote; give the native projects' patches: %w", errs.ErrUsage)
	}

	return nil
}

// parseBumpPlan reads the prepare-stage plan and checks it and the input.
func parseBumpPlan(in BumpPlanInput) (pipeline.ReleasePrepareStagePlan, error) {
	var plan pipeline.ReleasePrepareStagePlan
	if err := json.Unmarshal([]byte(in.PlanJSON), &plan); err != nil {
		return plan, fmt.Errorf("parse prepare-stage plan: %w: %w", err, errs.ErrMalformedInput)
	}

	if plan.Version != pipeline.ReleasePlanVersion || plan.Stage != "prepare" {
		return plan, fmt.Errorf("unsupported prepare-stage plan version/stage %d/%q: %w", plan.Version, plan.Stage, errs.ErrInvalidConfig)
	}

	return plan, validateBumpPlanInput(in)
}

// readPlanChangelog reads the full changelog every bumped project receives,
// by its absolute path, and refuses an empty one.
func readPlanChangelog(changelog string) (string, []byte, error) {
	if changelog == "" {
		changelog = defaultChangelogFile
	}

	changelogPath, err := filepath.Abs(changelog)
	if err != nil {
		return "", nil, err
	}
	// Use a literal absolute filename, not the CLI stdin sentinel.
	body, err := cliio.ReadFile(changelogPath)
	if err != nil {
		return "", nil, fmt.Errorf("read full changelog %q: %w", changelog, err)
	}

	if len(body) == 0 {
		return "", nil, fmt.Errorf("full changelog %q is empty: %w", changelog, errs.ErrMissingInput)
	}

	return changelogPath, body, nil
}

// bumpPlanItems installs the changelog in each item's directory and bumps the
// items no prepared patch covers. It returns the files written and adds each
// item's pathspecs to pathspecs.
func bumpPlanItems(ctx context.Context, ops BumpOps, out, stderr io.Writer, annot output.Annotator, in BumpPlanInput,
	items []pipeline.PlannedArtifact, inputs []bumpTarget, body []byte, pathspecs *pathspecSet,
) ([]string, error) {
	var written []string

	for index, artifact := range items {
		bump := inputs[index]

		workingDir := bump.WorkingDir
		if err := installPlanChangelog(workingDir, body); err != nil {
			return nil, fmt.Errorf("artifact %q: %w", artifact.Name, err)
		}

		if workingDir != "." {
			written = append(written, path.Join(filepath.ToSlash(workingDir), defaultChangelogFile))
		}

		if len(in.Patches) == 0 || !nativeBump(bump.ProjectType) {
			if err := Bump(ctx, ops, out, stderr, annot, bump.BumpInput); err != nil {
				return nil, fmt.Errorf("bump artifact %q: %w", artifact.Name, err)
			}

			if bump.file != "" {
				written = append(written, path.Join(filepath.ToSlash(workingDir), filepath.ToSlash(bump.file)))
			}
		}

		patterns := strings.Fields(domainversion.FilePattern(artifact.ProjectType))
		if bump.file != "" {
			patterns = append(patterns, bump.file)
		}

		for _, pathspec := range patterns {
			pathspecs.add(prefixPlanPathspec(workingDir, pathspec))
		}
	}

	return written, nil
}

// pathspecSet keeps pathspecs in first-seen order, each once.
type pathspecSet struct {
	seen map[string]struct{}
	list []string
}

func (set *pathspecSet) add(pathspec string) {
	if _, ok := set.seen[pathspec]; ok {
		return
	}

	set.seen[pathspec] = struct{}{}
	set.list = append(set.list, pathspec)
}

// writeBumpPlanPaths writes each path once, in the order the bump wrote them.
func writeBumpPlanPaths(file string, paths []string) error {
	if file == "" {
		return nil
	}

	var body strings.Builder

	seen := make(map[string]bool, len(paths))

	for _, written := range paths {
		if seen[written] || written == defaultChangelogFile {
			continue
		}

		seen[written] = true

		body.WriteString(written + "\n")
	}

	if err := os.WriteFile(file, []byte(body.String()), 0o600); err != nil {
		return fmt.Errorf("write the bumped paths: %w", err)
	}

	return nil
}

// plannedBumpItems is the plan's projects of the selected types, or every
// project when none is selected.
func plannedBumpItems(items []pipeline.PlannedArtifact, types []projecttype.Type) []pipeline.PlannedArtifact {
	if len(types) == 0 {
		return items
	}

	selected := make([]pipeline.PlannedArtifact, 0, len(items))
	for _, item := range items {
		if slices.Contains(types, item.ProjectType) {
			selected = append(selected, item)
		}
	}

	return selected
}

func validateBumpPlanInput(in BumpPlanInput) error {
	if strings.TrimSpace(in.Version) == "" {
		return fmt.Errorf("version is required: %w", errs.ErrUsage)
	}

	for _, kind := range in.ProjectTypes {
		if !nativeBump(kind) {
			return fmt.Errorf("project-type %q has no native version tool to run: %w", kind, errs.ErrUsage)
		}
	}

	if len(in.ProjectTypes) > 0 && len(in.Patches) > 0 {
		return fmt.Errorf("project-type selects native tools to run; a prepared patch runs none: %w", errs.ErrUsage)
	}

	if in.PatchOutput != "" && len(in.Patches) > 0 {
		return fmt.Errorf("patch-output records the native tools' changes; a prepared patch runs none: %w", errs.ErrUsage)
	}

	for _, patch := range in.Patches {
		if patch.Path == "" || patch.SHA256 == "" {
			return fmt.Errorf("each prepared version patch needs its file and the sha256 its job reported: %w", errs.ErrUsage)
		}
	}

	return nil
}

// Compare the changelog source and engine-owned destinations, not native outputs.
// Prerequisites have been read-checked; identity checks assume a single writer
// and stable paths. Follow input symlinks just as cliio.ReadFile does.
//
//nolint:cyclop,gocognit // one bounded inventory and pairwise contract check, without a general writer framework.
func validatePlanBumpAliases(inputs []bumpTarget, changelogPath string) error {
	type fileRole struct {
		path   string
		info   os.FileInfo
		writer projecttype.Type // Empty for changelog source/copies, which may share a file.
		source bool
	}

	sourceInfo, err := os.Stat(changelogPath)
	if err != nil {
		return planBumpReadError(err)
	}

	files := make([]fileRole, 0, len(inputs)*2+1)
	files = append(files, fileRole{path: changelogPath, info: sourceInfo, source: true})

	for _, in := range inputs {
		for index, file := range []string{defaultChangelogFile, in.file} {
			if file == "" {
				continue
			}

			path, err := filepath.Abs(filepath.Join(in.WorkingDir, file))
			if err != nil {
				return err
			}

			info, err := os.Stat(path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return planBumpReadError(err)
			}

			target := fileRole{path: path, info: info}
			if index == 1 {
				target.writer = in.ProjectType
			}

			files = append(files, target)
		}
	}

	for index, left := range files {
		for _, right := range files[index+1:] {
			if left.writer == "" && right.writer == "" {
				continue
			}

			same := left.path == right.path || (left.info != nil && right.info != nil && os.SameFile(left.info, right.info))
			if !same {
				continue
			}

			if left.source || right.source {
				return fmt.Errorf("preflight primary version target/changelog source alias: %q and %q: %w", left.path, right.path, errs.ErrValidation)
			}

			if left.writer == "" || right.writer == "" {
				return fmt.Errorf("preflight primary version target/changelog destination alias: %q and %q: %w", left.path, right.path, errs.ErrValidation)
			}
			// Cargo requires TOML strings; property writers emit unquoted values.
			// Gradle, Android and Xcode otherwise write distinct property keys.
			if (left.writer == projecttype.Cargo) != (right.writer == projecttype.Cargo) {
				return fmt.Errorf("preflight incompatible primary version writers %s and %s share %q and %q: %w", left.writer, right.writer, left.path, right.path, errs.ErrValidation)
			}
		}
	}

	return nil
}

func preflightPlanBump(ops BumpOps, in bumpTarget, prepared bool) error {
	if _, err := readPlanBumpFile(in.WorkingDir, defaultChangelogFile, true); err != nil {
		return err
	}
	// Prepared patches skip native-tool admission, never destination admission.
	// Cargo's existing file/content preflight below is already tool-free.
	if prepared && (in.ProjectType == projecttype.Maven || in.ProjectType == projecttype.NPM) {
		files, _ := domainversion.BumpPatchFiles(in.ProjectType)
		_, err := readPlanBumpFile(in.WorkingDir, files[0], false)

		return err
	}

	switch in.ProjectType {
	case projecttype.Maven:
		if ops.Maven == nil {
			return fmt.Errorf("maven adapter not provided: %w", errs.ErrUsage)
		}
		// Maven may select another POM through CLI options or native config.
		return nil
	case projecttype.NPM:
		if ops.NPM == nil {
			return fmt.Errorf("npm adapter not provided: %w", errs.ErrUsage)
		}
		// Native npm prefix/workspace selection remains the tool's contract.
		return nil
	default:
	}

	if in.file == "" {
		return nil
	}

	body, err := readPlanBumpFile(in.WorkingDir, in.file, in.ProjectType == projecttype.XcodeIOS)
	if err != nil {
		return err
	}

	if in.ProjectType == projecttype.Cargo {
		_, _, err = domainversion.UpdateCargoVersion(string(body), in.Version)
	}

	return err
}

// Missing output files are allowed, but parents must already be real directories.
// Existing inputs/outputs must be readable, regular and nonlinked. These checks
// make no writes and cannot freeze external tools or concurrent filesystem changes.
func readPlanBumpFile(dir, relative string, optional bool) ([]byte, error) {
	if !pathsafe.Relative(relative) || filepath.Clean(relative) == "." {
		return nil, fmt.Errorf("version/changelog file must be relative to the project: %w", errs.ErrUsage)
	}

	root, err := openPlanBumpParent(filepath.Join(dir, filepath.Dir(relative)))
	if err != nil {
		return nil, planBumpReadError(err)
	}

	defer func() { _ = root.Close() }()

	name := filepath.Base(relative)

	info, err := root.Lstat(name)
	if optional && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read version/changelog file %q: %w", relative, planBumpReadError(err))
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("version/changelog file %q must be nonlinked and regular: %w", relative, errs.ErrValidation)
	}

	return cliio.ReadFileInRoot(root, name)
}

// System-layout links may precede the checkout, but no repository-controlled
// directory is a system-layout exception, even when the job runs as root.
func openPlanBumpParent(relative string) (*os.Root, error) {
	if !pathsafe.Relative(relative) {
		return nil, fmt.Errorf("version/changelog parent must stay inside the checkout: %w", errs.ErrValidation)
	}

	root, err := pathsafe.OpenRoot(".")
	if err != nil {
		return nil, err
	}

	for component := range strings.SplitSeq(filepath.Clean(relative), string(filepath.Separator)) {
		if component == "." {
			continue
		}

		info, err := root.Lstat(component)
		if err != nil {
			_ = root.Close()

			return nil, err
		}

		if !info.IsDir() {
			_ = root.Close()

			return nil, fmt.Errorf("version/changelog parent %q must be a nonlinked directory: %w", relative, errs.ErrValidation)
		}

		child, err := root.OpenRoot(component)
		if err != nil {
			_ = root.Close()

			return nil, err
		}

		opened, openedErr := child.Stat(".")
		current, currentErr := root.Lstat(component)
		_ = root.Close()

		if openedErr != nil || currentErr != nil || !current.IsDir() || !os.SameFile(info, opened) || !os.SameFile(current, opened) {
			_ = child.Close()

			return nil, fmt.Errorf("version/changelog parent %q changed while opening: %w", relative, errs.ErrValidation)
		}

		root = child
	}

	return root, nil
}

func planBumpReadError(err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%w: %w", err, errs.ErrMissingInput)
	case errors.Is(err, os.ErrPermission):
		return fmt.Errorf("%w: %w", err, errs.ErrPermissionDenied)
	default:
		return err
	}
}

func normalizedPlanWorkingDir(dir string) (string, error) {
	// Reject raw whitespace rather than selecting a different directory by trimming.
	if !supportedPlanLiteralPath(dir) {
		return "", fmt.Errorf("working directory cannot be represented by file-pattern: %w", errs.ErrInvalidConfig)
	}

	dir = filepath.Clean(dir) // Exactly empty retains the current-directory default.
	if !pathsafe.Relative(dir) {
		return "", fmt.Errorf("working directory must stay inside the checkout: %q: %w", dir, errs.ErrInvalidConfig)
	}

	return dir, nil
}

// Only engine-owned literal paths use this guard. Default and custom pathspecs
// retain their intentional Git syntax; standalone Bump has no pattern transport.
func supportedPlanLiteralPath(path string) bool {
	return !strings.ContainsFunc(path, unicode.IsSpace) &&
		!strings.ContainsAny(path, "\x00*?[\\") &&
		!strings.HasPrefix(filepath.Clean(path), ":")
}

func installPlanChangelog(workingDir string, body []byte) error {
	root, err := pathsafe.OpenRoot(workingDir)
	if err != nil {
		return fmt.Errorf("open working directory %q: %w", workingDir, err)
	}
	defer func() { _ = root.Close() }()

	if err := writePlanChangelog(root, body); err != nil {
		return fmt.Errorf("install changelog in %q: %w", workingDir, err)
	}

	return nil
}

func prefixPlanPathspec(workingDir, pathspec string) string {
	if workingDir == "." {
		return pathspec
	}

	dir := filepath.ToSlash(workingDir)
	if glob, ok := strings.CutPrefix(pathspec, ":(glob)"); ok {
		return ":(glob)" + dir + "/" + glob
	}

	return dir + "/" + filepath.ToSlash(pathspec)
}

func setBumpPlanPattern(ctx context.Context, sink ci.OutputSink, pattern string) error {
	if sink == nil {
		return nil
	}

	if err := sink.Set(ctx, "file-pattern", pattern); err != nil {
		return fmt.Errorf("emit file-pattern: %w", err)
	}

	return nil
}

// preflightBumpPlan resolves each planned item's bump and checks what the
// engine can check before it changes anything.
func preflightBumpPlan(ops BumpOps, items []pipeline.PlannedArtifact, in BumpPlanInput) ([]bumpTarget, error) {
	inputs := make([]bumpTarget, 0, len(items))
	for _, artifact := range items {
		dir, err := normalizedPlanWorkingDir(artifact.WorkingDirectory)
		if err != nil {
			return nil, err
		}

		gradleVersionFile := ""
		if artifact.Gradle != nil {
			gradleVersionFile = artifact.Gradle.GradleVersionFile
		}

		if artifact.GradleAndroid != nil {
			gradleVersionFile = artifact.GradleAndroid.GradleVersionFile
		}

		bump, err := normalizeBumpTarget(BumpInput{ProjectType: artifact.ProjectType, Library: artifact.BuildType == config.BuildTypeLibrary, Version: in.Version, WorkingDir: dir,
			GradleVersionFile: gradleVersionFile, XcconfigFile: in.XcconfigFile, MavenCLIOpts: in.MavenCLIOpts})
		if err != nil {
			return nil, fmt.Errorf("preflight artifact %q: %w", artifact.Name, err)
		}

		if !supportedPlanLiteralPath(bump.file) {
			return nil, fmt.Errorf("preflight artifact %q: version file cannot be represented by file-pattern: %w", artifact.Name, errs.ErrUsage)
		}

		if err := preflightPlanBump(ops, bump, len(in.Patches) > 0); err != nil {
			return nil, fmt.Errorf("preflight artifact %q: %w", artifact.Name, err)
		}

		inputs = append(inputs, bump)
	}

	return inputs, nil
}
