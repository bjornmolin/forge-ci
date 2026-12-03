// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package consumer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	domain "github.com/diggsweden/forge-ci/internal/domain/consumer"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// PinInput is one `forge-ci pin` run.
type PinInput struct {
	Checkout      Checkout
	URL           string // the fork's address the workflows name; empty takes the checkout's origin
	Ref           string // tag or commit SHA; empty takes the newest release tag
	ReleasePolicy string
	Dir           string // the consumer's root
	// Files are the consumer's tracked files, relative to Dir.
	Files []string
	// Binary is the running forge-ci, compared with the build the commit
	// records; GOARCH names that record.
	Binary, GOARCH string
}

// PinResult says what moved and whether this binary is the pinned build.
type PinResult struct {
	Source  domain.Source
	From    string   // the commit the repository pinned before
	Changed []string // files rewritten, relative to Dir
	// PinnedBuild is true when the running binary is the build the new
	// commit records, so checks it runs speak for that commit.
	PinnedBuild bool
}

// forgeCIUses captures the commit of a `uses:` that names a repository, after
// a host or at the start; %s is the quoted owner/repository, matched without
// case as forges do. A commit is SHA-1 (40 hex) or SHA-256 (64 hex).
const forgeCIUses = `uses:\s*["']?(?:[^\s"'@]*/)?(?i:%s)/[^\s"'@]*@([0-9a-f]{64}|[0-9a-f]{40})\b`

// pinComment matches a pin at the end of a YAML line, including an optional
// closing quote and release comment. Other pins are replaced without adding comments.
var pinComment = regexp.MustCompile(`(?m)@(?:[0-9a-f]{64}|[0-9a-f]{40})["']?(?:[ \t]+#[ \t]*v?[0-9]+\.[0-9]+\.[0-9]+\S*)?[ \t]*\r?$`)

var commitPin = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Pin moves every pin of the repository's one forge-ci commit to the
// commit the checkout resolves, with the release comment that commit's tag
// gives. CHANGELOG.md is history and keeps the commits it names.
func Pin(ctx context.Context, in PinInput) (PinResult, error) {
	tag, commit, err := pin(ctx, in.Checkout, in.Ref, in.ReleasePolicy)
	if err != nil {
		return PinResult{}, err
	}

	address := in.URL
	if address == "" {
		if address, err = in.Checkout.Origin(ctx); err != nil {
			return PinResult{}, fmt.Errorf("the checkout has no origin remote to find the fork in the workflows; pass --url https://<host>/<owner>/<repository>: %w", errs.ErrUsage)
		}
	}

	src, err := domain.ParseForgeURL(address)
	if err != nil {
		return PinResult{}, err
	}

	src.Tag, src.Commit = tag, commit
	result := PinResult{Source: src}

	if result.From, err = currentPin(in.Dir, src); err != nil {
		return PinResult{}, err
	}

	if result.Changed, err = rewritePins(in.Dir, in.Files, result.From, commit, tag); err != nil {
		return PinResult{}, err
	}

	result.PinnedBuild = isRecordedBuild(ctx, in.Checkout, commit, in.Binary, in.GOARCH)

	return result, nil
}

// currentPin is the one commit the CI files pin repository at.
func currentPin(dir string, src domain.Source) (string, error) {
	uses := regexp.MustCompile(fmt.Sprintf(forgeCIUses, regexp.QuoteMeta(src.Repository)))

	var pins []string

	for _, rel := range []string{filepath.Join(".github", "workflows"), filepath.Join(".forgejo", "workflows")} {
		entries, err := os.ReadDir(filepath.Join(dir, rel))
		if err != nil {
			continue
		}

		for _, e := range entries {
			body, err := os.ReadFile(filepath.Join(dir, rel, e.Name())) //nolint:gosec // workflow under the consumer's root.
			if err != nil || e.IsDir() {
				continue
			}

			for _, m := range uses.FindAllSubmatch(body, -1) {
				pins = append(pins, string(m[1]))
			}
		}
	}

	pins = append(pins, gitLabPins(dir, src)...)
	slices.Sort(pins)
	pins = slices.Compact(pins)

	switch len(pins) {
	case 1:
		return pins[0], nil
	case 0:
		return "", fmt.Errorf("no workflow pins %s at a commit; forge-ci init writes the first pin: %w", src.Repository, errs.ErrValidation)
	default:
		return "", fmt.Errorf("the workflows pin %s at %s; pin one commit by hand first: %w", src.Repository, strings.Join(pins, ", "), errs.ErrValidation)
	}
}

// gitLabPins reads literal includes of this fork from the consumer's pipeline.
func gitLabPins(dir string, src domain.Source) []string {
	body, err := os.ReadFile(filepath.Join(dir, ".gitlab-ci.yml")) //nolint:gosec // pipeline under the consumer's root.
	if err != nil {
		return nil
	}

	var pipeline struct {
		Include yaml.Node `yaml:"include"`
	}
	if err := yaml.Unmarshal(body, &pipeline); err != nil {
		return nil
	}

	entries := []*yaml.Node{&pipeline.Include}
	if pipeline.Include.Kind == yaml.SequenceNode {
		entries = pipeline.Include.Content
	}

	var pins []string

	for _, entry := range entries {
		if pin := gitLabIncludePin(entry, src); commitPin.MatchString(pin) {
			pins = append(pins, pin)
		}
	}

	return pins
}

func gitLabIncludePin(entry *yaml.Node, src domain.Source) string {
	var include struct {
		Component string `yaml:"component"`
		Project   string `yaml:"project"`
		Ref       string `yaml:"ref"`
	}
	if entry.Kind != yaml.MappingNode || entry.Decode(&include) != nil {
		return ""
	}

	if strings.EqualFold(include.Project, src.Repository) {
		return include.Ref
	}

	location, pin, _ := strings.Cut(include.Component, "@")
	if i := strings.LastIndexByte(location, '/'); i >= 0 && strings.EqualFold(location[:i], src.Host+"/"+src.Repository) {
		return pin
	}

	return ""
}

// rewritePins replaces from with to in every tracked text file but
// CHANGELOG.md, and sets the release comment of each `@to` pin.
func rewritePins(dir string, files []string, from, to, tag string) ([]string, error) {
	comment := ""
	if tag != "" {
		comment = " # " + tag
	}

	// Reading through the root keeps every path inside the repository.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}

	defer func() { _ = root.Close() }()

	var changed []string

	for _, rel := range files {
		if filepath.Base(rel) == "CHANGELOG.md" {
			continue
		}

		path := filepath.FromSlash(rel)

		info, err := root.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue // deleted in the work tree, or a link
		}

		body, err := root.ReadFile(path)
		if err != nil {
			return nil, partialRewrite(rel, changed, err)
		}

		if bytes.IndexByte(body, 0) >= 0 || !bytes.Contains(body, []byte(from)) {
			continue
		}

		text := pinComment.ReplaceAllStringFunc(string(body), func(m string) string {
			end := strings.IndexAny(m, "\"' \t\r")
			if end < 0 {
				end = len(m)
			}

			if m[:end] != "@"+from {
				return m
			}

			quote := ""
			if end < len(m) && (m[end] == '"' || m[end] == '\'') {
				quote = m[end : end+1]
			}

			return "@" + to + quote + comment + m[len(strings.TrimSuffix(m, "\r")):]
		})

		text = strings.ReplaceAll(text, from, to)
		if text == string(body) {
			continue
		}

		if err := root.WriteFile(path, []byte(text), info.Mode().Perm()); err != nil {
			return nil, partialRewrite(rel, changed, err)
		}

		changed = append(changed, rel)
	}

	return changed, nil
}

// partialRewrite is a failure at file rel after the files in changed were
// already rewritten; they stay so, and the error names them.
func partialRewrite(rel string, changed []string, err error) error {
	if len(changed) == 0 {
		return fmt.Errorf("rewrite %s: %w", rel, err)
	}

	return fmt.Errorf("rewrite %s, after rewriting %s: %w", rel, strings.Join(changed, ", "), err)
}

// isRecordedBuild reports whether binary is the build commit records for
// arch in .engine/bin. Anything it cannot read is no proof, so false.
func isRecordedBuild(ctx context.Context, checkout Checkout, commit, binary, arch string) bool {
	if binary == "" {
		return false
	}

	tmp, err := os.MkdirTemp("", "forge-ci-pin-")
	if err != nil {
		return false
	}

	defer func() { _ = os.RemoveAll(tmp) }()

	record := ".engine/bin/forge-ci-linux-" + arch + ".sha256"
	if missing, err := checkout.Export(ctx, commit, tmp, []string{record}); err != nil || len(missing) > 0 {
		return false
	}

	recorded, err := os.ReadFile(filepath.Join(tmp, filepath.FromSlash(record))) //nolint:gosec // exported from the checkout into tmp.
	if err != nil {
		return false
	}

	built, err := os.ReadFile(binary) //nolint:gosec // the running executable.
	if err != nil {
		return false
	}

	sum := sha256.Sum256(built)
	fields := strings.Fields(string(recorded))

	return len(fields) > 0 && fields[0] == hex.EncodeToString(sum[:])
}
