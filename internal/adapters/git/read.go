// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package git

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"

	adapteropenpgp "github.com/diggsweden/forge-ci/internal/pgp"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	domaingit "github.com/diggsweden/forge-ci/internal/domain/git"
	"github.com/diggsweden/forge-ci/internal/jobuser"
	"github.com/diggsweden/forge-ci/internal/runcontext"
	"github.com/diggsweden/forge-ci/internal/safeexec"
)

// RevParse resolves ref to a SHA. HEAD uses native Git to match the mutation
// context. Other lookups use go-git when available, falling back for revisions
// (e.g. `HEAD~5^2`) the in-process resolver doesn't support natively.
func (r *Repo) RevParse(ctx context.Context, ref string) (string, error) {
	// Release guards/capture must read the same native checkout as git commit,
	// including GIT_DIR/worktree semantics, not a tag that happens to be named HEAD.
	if ref == "HEAD" {
		return r.Run(ctx, append(r.safeDirArgs(), headCommitArgs()...)...)
	}
	// An annotated tag resolves to the TAG OBJECT, not the commit it points
	// at: that is what `git rev-parse refs/tags/v1.2.3` returns, and only an
	// explicit peel suffix (^{commit}, ^{}) asks for the commit.
	//
	// go-git's ResolveRevision always peels, so consulting it first made this
	// adapter disagree with the command it stands in for — silently, and only
	// for annotated tags. Callers comparing a local tag object against a
	// remote one then compared a commit against a tag object and could never
	// match.
	//
	// Every caller in this repository that wants the commit already spells
	// ^{commit} (validate/tags.go, prerequisites.go, changelogrender.go,
	// pinreachability.go), exactly as they would against git itself. Those
	// spellings carry a suffix, so they do not resolve as a tag name here and
	// fall through to ResolveRevision, which peels them correctly.
	if tagObj, found, tagErr := r.lookupTagObject(ref); tagErr == nil && found {
		return tagObj.Hash.String(), nil
	}

	if hash, err := r.resolveRevision(ref); err == nil {
		return hash.String(), nil
	}

	return r.Run(ctx, append(r.safeDirArgs(), "-c", hooksDisabledConfig, "rev-parse", ref)...)
}

func headCommitArgs() []string {
	return []string{"--no-replace-objects", "-c", hooksDisabledConfig, "rev-parse", "--verify", "HEAD^{commit}"} //nolint:goconst // Keep the object-resolution policy visible in native argv.
}

// CommitParents reads the captured object's raw parents, ignoring replacement
// refs and without traversal (so shallow boundaries do not hide its parent).
func (r *Repo) CommitParents(ctx context.Context, commitSHA string) ([]string, error) {
	args, err := commitParentsArgs(commitSHA)
	if err != nil {
		return nil, err
	}

	body, err := r.Run(ctx, args...)
	if err != nil {
		return nil, err
	}

	return commitParentsFromObject(body)
}

func commitParentsArgs(commitSHA string) ([]string, error) {
	if !domaingit.ValidCommitSHA(commitSHA) {
		return nil, fmt.Errorf("parent inspection requires a full commit OID: %w", errs.ErrUsage)
	}

	return []string{"--no-replace-objects", "-c", hooksDisabledConfig, "cat-file", "commit", commitSHA}, nil
}

func commitParentsFromObject(body string) ([]string, error) {
	headers, _, found := strings.Cut(body, "\n\n")
	if !found {
		return nil, fmt.Errorf("commit object has no header separator: %w", errs.ErrValidation)
	}

	var parents []string

	for line := range strings.SplitSeq(headers, "\n") {
		if parent, ok := strings.CutPrefix(line, "parent "); ok {
			if !domaingit.ValidCommitSHA(parent) {
				return nil, fmt.Errorf("commit object has a malformed parent: %w", errs.ErrValidation)
			}

			parents = append(parents, parent)
		}
	}

	return parents, nil
}

// TagSHA returns the commit SHA the given tag points to.
//
// Annotated tags hold their target commit; lightweight tags ARE the
// commit. ResolveRevision via go-git handles both via the
// "tag^{commit}" suffix, matching `git rev-parse tag^{commit}`
// semantics.
func (r *Repo) TagSHA(ctx context.Context, tag string) (string, error) {
	if hash, err := r.resolveRevision(tag + "^{commit}"); err == nil {
		return hash.String(), nil
	}

	return r.Run(ctx, "rev-list", "-n", "1", tag)
}

// ShortSHA returns `git rev-parse --short=<n> <ref>`.
func (r *Repo) ShortSHA(ctx context.Context, ref string, n int) (string, error) {
	return r.Run(ctx, "rev-parse", fmt.Sprintf("--short=%d", n), ref)
}

// ObjectFormat returns the repository's object format, sha1 or sha256
// (`git rev-parse --show-object-format`).
func (r *Repo) ObjectFormat(ctx context.Context) (string, error) {
	out, err := r.Run(ctx, "rev-parse", "--show-object-format")
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(out), nil
}

// StatusPorcelain returns `git status --porcelain -- <pathspec>`.
func (r *Repo) StatusPorcelain(ctx context.Context, pathspec string) (string, error) {
	out, err := r.Run(ctx, "status", "--porcelain", "--", pathspec)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(out), nil
}

// RemoteTagCommit resolves a tag to the commit it points to on the
// remote (`git ls-remote`), peeling annotated tags. Querying the remote
// — not the local checkout — is the point: it re-verifies the published
// tag at the trust boundary. Returns ErrValidation when the tag is
// absent on the remote.
func (r *Repo) RemoteTagCommit(ctx context.Context, repoURL, tag string, cred runcontext.Credential) (string, error) {
	env, err := r.remoteAuthEnv(ctx, repoURL, cred)
	if err != nil {
		return "", err
	}

	out, err := r.runEnvOutput(ctx, env, append(r.safeDirArgs(), remoteTagQueryArgs(repoURL, tag, true)...)...)
	if err != nil {
		return "", err
	}

	return remoteTagCommitFromOutput(out, repoURL, tag)
}

// RemoteTagCommitIfExists resolves a remote tag to the commit it points to,
// returning exists=false when the remote has no matching tag.
func (r *Repo) RemoteTagCommitIfExists(ctx context.Context, remote, tag string, cred runcontext.Credential) (string, bool, error) {
	if remote == "" {
		remote = defaultRemote
	}

	env, err := r.remoteAuthEnv(ctx, remote, cred)
	if err != nil {
		return "", false, err
	}

	out, err := r.runEnvOutput(ctx, env, append(r.safeDirArgs(), remoteTagQueryArgs(remote, tag, true)...)...)
	if err != nil {
		return "", false, err
	}

	commit, err := remoteTagCommitFromOutput(out, remote, tag)
	if err != nil {
		if errors.Is(err, errs.ErrValidation) {
			return "", false, nil
		}

		return "", false, err
	}

	return commit, true, nil
}

func remoteTagQueryArgs(repository, tag string, peel bool) []string {
	args := []string{"ls-remote", "--tags", "--", repository}
	if peel {
		args = append(args, refsTagsPrefix+tag+"^{}")
	}

	return append(args, refsTagsPrefix+tag)
}

// RemoteBranchCommit resolves refs/heads/<branch> on a named remote. Absence
// is reported separately so release preparation can distinguish a deleted
// branch from a transport or authentication failure.
func (r *Repo) RemoteBranchCommit(ctx context.Context, remote, branch string, cred runcontext.Credential) (string, bool, error) {
	if remote == "" {
		remote = defaultRemote
	}

	env, err := r.remoteAuthEnv(ctx, remote, cred)
	if err != nil {
		return "", false, err
	}

	ref := "refs/heads/" + branch

	args := append(r.safeDirArgs(), "-c", hooksDisabledConfig, "ls-remote", "--heads", remote, ref)

	out, err := r.runEnvOutput(ctx, env, args...)
	if err != nil {
		return "", false, err
	}

	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == ref {
			return fields[0], true, nil
		}
	}

	return "", false, nil
}

func remoteTagCommitFromOutput(out, repoURL, tag string) (string, error) {
	plainRef, peeledRef := refsTagsPrefix+tag, refsTagsPrefix+tag+"^{}"

	ids, err := remoteRefIDs(out, plainRef, peeledRef)
	if err != nil {
		return "", err
	}

	if peeled := ids[peeledRef]; peeled != "" {
		return peeled, nil
	}

	if plain := ids[plainRef]; plain != "" {
		return plain, nil
	}

	return "", fmt.Errorf("remote tag %q not found on %s: %w", tag, repoURL, errs.ErrValidation)
}

// remoteRefIDs collects the object IDs `git ls-remote` reported for the wanted
// refs, ignoring every other ref.
//
// Both refusals exist because this output decides which commit a release signs
// and neither case has a right answer to pick. An ID that is not a full object
// hash used to be returned as the answer -- including one shaped like a git
// option -- and a ref reported twice with different IDs silently resolved to
// whichever line the scan kept, which was the last line for commits and the
// first for tag objects, so the two readers of one response could disagree.
//
// The class is deliberately ErrMalformedInput, not ErrValidation: the
// *IfExists callers read ErrValidation as "the tag is not there", and a remote
// answering nonsense must not be mistaken for a tag that can be created.
func remoteRefIDs(out string, wanted ...string) (map[string]string, error) {
	ids := make(map[string]string, len(wanted))

	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !slices.Contains(wanted, fields[1]) {
			continue
		}

		ref, id := fields[1], fields[0]

		// Object IDs share the commit-hash shape: 40 hex for SHA-1
		// repositories, 64 for SHA-256.
		if !domaingit.ValidCommitSHA(id) {
			return nil, fmt.Errorf("remote reported a malformed object id for %s: %q: %w", ref, id, errs.ErrMalformedInput)
		}

		if prior, seen := ids[ref]; seen && prior != id {
			return nil, fmt.Errorf("remote reported %s twice with different object ids (%s, %s): %w", ref, prior, id, errs.ErrMalformedInput)
		}

		ids[ref] = id
	}

	return ids, nil
}

// CommitUnixTime returns `git log -1 --format=%ct <ref>`.
func (r *Repo) CommitUnixTime(ctx context.Context, ref string) (string, error) {
	return r.Run(ctx, "log", "-1", "--format=%ct", ref)
}

// RemoteVersionTags returns the `v*` tags present on the remote
// (`git ls-remote --tags --refs`). The git-side `v*` glob is coarse IO
// narrowing only; deciding which of these are valid release tags (and
// which is highest) is the domain's job — see domain/version.
func (r *Repo) RemoteVersionTags(ctx context.Context, repoURL string, cred runcontext.Credential) ([]string, error) {
	return r.remoteTags(ctx, repoURL, cred, refsTagsPrefix+"v*")
}

func (r *Repo) remoteTags(ctx context.Context, repoURL string, cred runcontext.Credential, pattern string) ([]string, error) {
	env, err := r.remoteAuthEnv(ctx, repoURL, cred)
	if err != nil {
		return nil, err
	}

	out, err := r.runEnvOutput(ctx, env, "ls-remote", "--tags", "--refs", "--", repoURL, pattern)
	if err != nil {
		return nil, err
	}

	var tags []string

	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		tags = append(tags, strings.TrimPrefix(fields[1], refsTagsPrefix))
	}

	return tags, nil
}

// FetchTagFromRemote fetches exactly one tag object into the local refs/tags
// namespace. It mirrors forgejo-ci's release-request guard: no implicit tag
// following, no hooks, and no ref mutation beyond the requested tag.
func (r *Repo) FetchTagFromRemote(ctx context.Context, remote, tag string, cred runcontext.Credential) error {
	if remote == "" {
		remote = defaultRemote
	}

	env, err := r.remoteAuthEnv(ctx, remote, cred)
	if err != nil {
		return err
	}

	ref := refsTagsPrefix + tag

	return r.runEnv(ctx, env, "-c", hooksDisabledConfig, "fetch", "--no-tags", remote, ref+":"+ref)
}

// RemoteTagObject returns the unpeeled object id published at refs/tags/<tag>
// on remote. For annotated tags this is the tag-object id, not the target
// commit id; release-request validation compares this value with the local tag
// object to catch stale or locally moved authorisation tags.
func (r *Repo) RemoteTagObject(ctx context.Context, remote, tag string, cred runcontext.Credential) (string, error) {
	if remote == "" {
		remote = defaultRemote
	}

	env, err := r.remoteAuthEnv(ctx, remote, cred)
	if err != nil {
		return "", err
	}

	out, err := r.runEnvOutput(ctx, env, "-c", hooksDisabledConfig, "ls-remote", "--tags", remote, refsTagsPrefix+tag)
	if err != nil {
		return "", err
	}

	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == refsTagsPrefix+tag {
			return fields[0], nil
		}
	}

	return "", fmt.Errorf("remote tag %q not found on %s: %w", tag, remote, errs.ErrValidation)
}

// RemoteTagObjectAtURL returns the unpeeled object id published at
// refs/tags/<tag> on repoURL, authenticating with cred when supplied.
func (r *Repo) RemoteTagObjectAtURL(ctx context.Context, repoURL, tag string, cred runcontext.Credential) (string, error) {
	env, err := r.remoteAuthEnv(ctx, repoURL, cred)
	if err != nil {
		return "", err
	}

	out, err := r.runEnvOutput(ctx, env, remoteTagQueryArgs(repoURL, tag, false)...)
	if err != nil {
		return "", err
	}

	return remoteTagObjectFromOutput(out, repoURL, tag)
}

// RemoteTagObjectIfExists is the named-remote counterpart used by create-once
// tag recovery. Absence is a boolean; auth and transport errors still surface.
func (r *Repo) RemoteTagObjectIfExists(ctx context.Context, remote, tag string, cred runcontext.Credential) (string, bool, error) {
	if remote == "" {
		remote = defaultRemote
	}

	env, err := r.remoteAuthEnv(ctx, remote, cred)
	if err != nil {
		return "", false, err
	}

	out, err := r.runEnvOutput(ctx, env, remoteTagQueryArgs(remote, tag, false)...)
	if err != nil {
		return "", false, err
	}

	object, err := remoteTagObjectFromOutput(out, remote, tag)
	if err != nil {
		if errors.Is(err, errs.ErrValidation) {
			return "", false, nil
		}

		return "", false, err
	}

	return object, true, nil
}

func remoteTagObjectFromOutput(out, repoURL, tag string) (string, error) {
	ref := refsTagsPrefix + tag

	ids, err := remoteRefIDs(out, ref)
	if err != nil {
		return "", err
	}

	if id := ids[ref]; id != "" {
		return id, nil
	}

	return "", fmt.Errorf("remote tag %q not found on %s: %w", tag, repoURL, errs.ErrValidation)
}

// RemoteTagExists reports whether refs/tags/<tag> is present on remote.
// It intentionally avoids --exit-code so absence is a boolean, not a wrapped
// git failure, while transport/auth failures still surface as errors.
func (r *Repo) RemoteTagExists(ctx context.Context, remote, tag string, cred runcontext.Credential) (bool, error) {
	if remote == "" {
		remote = defaultRemote
	}

	env, err := r.remoteAuthEnv(ctx, remote, cred)
	if err != nil {
		return false, err
	}

	out, err := r.runEnvOutput(ctx, env, "-c", hooksDisabledConfig, "ls-remote", "--tags", remote, refsTagsPrefix+tag)
	if err != nil {
		return false, err
	}

	// ls-remote patterns match ref suffixes too; only the exact ref proves
	// existence. Use the same object-ID validation as the other tag readers.
	ref := refsTagsPrefix + tag

	ids, err := remoteRefIDs(out, ref)
	if err != nil {
		return false, err
	}

	return ids[ref] != "", nil
}

// VerifyConfiguredTagSignature asks git to verify an annotated tag with the
// configured GPG keyring or SSH allowed-signers file. Release preparation sets
// that configuration before creating or reusing a final tag.
func (r *Repo) VerifyConfiguredTagSignature(ctx context.Context, tag string) error {
	_, err := r.Run(ctx, "-c", hooksDisabledConfig, "verify-tag", tag)

	return err
}

// refsTagsPrefix is the git ref namespace for tags.
const refsTagsPrefix = "refs/tags/"

// ListTags returns `git tag -l <pattern>` as a slice (one tag per
// line). Empty slice when nothing matches.
func (r *Repo) ListTags(ctx context.Context, pattern string) ([]string, error) {
	args := []string{"tag", "-l"} //nolint:goconst // test fixture / generic identifier — extracting would explode setup boilerplate.
	if pattern != "" {
		args = append(args, pattern)
	}

	out, err := r.Run(ctx, args...)
	if err != nil {
		return nil, err
	}

	if out == "" {
		return nil, nil
	}

	return strings.Split(out, "\n"), nil
}

// TrackedFiles lists the files git tracks at and below the Repo's
// directory, relative to it.
func (r *Repo) TrackedFiles(ctx context.Context) ([]string, error) {
	// -z keeps names unquoted, as they are on disk.
	out, err := r.Run(ctx, "ls-files", "-z")
	if err != nil {
		return nil, err
	}

	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), nil
}

// TagExists reports whether a local tag with this exact name exists.
// `git tag -l <exact>` lists the tag only when it exists, so a non-empty
// result is an exact-match existence check. Used by the create-once
// release-tag path to refuse clobbering/moving an existing tag.
func (r *Repo) TagExists(ctx context.Context, tag string) (bool, error) {
	out, err := r.Run(ctx, "-c", hooksDisabledConfig, "tag", "-l", tag)
	if err != nil {
		return false, err
	}

	return strings.TrimSpace(out) != "", nil
}

// TagsPointingAt returns tag names whose target commit is commit.
// Annotated and lightweight tags are both included, matching the CLI's
// `git tag --points-at` behaviour.
func (r *Repo) TagsPointingAt(ctx context.Context, commit string) ([]string, error) {
	var out []string

	err := r.withGoGit(func(repo *gogit.Repository) error {
		target, err := repo.ResolveRevision(plumbing.Revision(commit))
		if err != nil {
			return err
		}

		iter, err := repo.Tags()
		if err != nil {
			return err
		}

		return iter.ForEach(func(ref *plumbing.Reference) error {
			// Resolve the tag ref to a commit. Annotated tags need
			// dereferencing through the tag object; lightweight tags are
			// already a commit ref.
			hash := ref.Hash()
			if tagObj, err := repo.TagObject(hash); err == nil {
				hash = tagObj.Target
			}

			if hash == *target {
				out = append(out, ref.Name().Short())
			}

			return nil
		})
	})
	if err != nil {
		// A partial list would read as complete; the CLI reports properly.
		return r.runTagsPointingAt(ctx, commit)
	}

	if len(out) == 0 {
		return nil, nil
	}

	return out, nil
}

// runTagsPointingAt is the subprocess fallback for TagsPointingAt.
func (r *Repo) runTagsPointingAt(ctx context.Context, commit string) ([]string, error) {
	out, err := r.Run(ctx, "tag", "--points-at", commit)
	if err != nil {
		return nil, err
	}

	if out == "" {
		return nil, nil
	}

	return strings.Split(out, "\n"), nil
}

// IsAncestor reports whether ancestor is in the history of descendant.
// In-process via go-git; falls back to `git merge-base --is-ancestor`
// when go-git cannot open the repository — it rejects sha256 repos
// ("does not support extension: objectformat"), so ancestry checks on a
// sha256 consumer would otherwise fail.
func (r *Repo) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	var (
		isAncestor bool
		opened     bool
	)

	err := r.withGoGit(func(repo *gogit.Repository) error {
		opened = true

		anc, err := repo.ResolveRevision(plumbing.Revision(ancestor))
		if err != nil {
			return fmt.Errorf("resolve ancestor %q: %w", ancestor, err)
		}

		desc, err := repo.ResolveRevision(plumbing.Revision(descendant))
		if err != nil {
			return fmt.Errorf("resolve descendant %q: %w", descendant, err)
		}

		ancCommit, err := repo.CommitObject(*anc)
		if err != nil {
			return fmt.Errorf("read commit %s: %w", anc, err)
		}

		descCommit, err := repo.CommitObject(*desc)
		if err != nil {
			return fmt.Errorf("read commit %s: %w", desc, err)
		}

		// The walk reads parents from storage, so it stays under the lock.
		isAncestor, err = ancCommit.IsAncestor(descCommit)

		return err
	})
	if !opened {
		return r.runIsAncestor(ctx, ancestor, descendant)
	}

	return isAncestor, err
}

// runIsAncestor is the subprocess fallback for IsAncestor. We don't use
// Run() because merge-base --is-ancestor answers through its exit
// status: 0 = ancestor, 1 = not an ancestor, anything else is a real
// failure.
func (r *Repo) runIsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	bin := r.GitBin
	if bin == "" {
		bin = "git" //nolint:goconst // test fixture / generic identifier — extracting would explode setup boilerplate.
	}

	cmd := safeexec.Command(ctx, bin, "merge-base", "--is-ancestor", ancestor, descendant)
	if r.Dir != "" {
		cmd.Dir = r.Dir
	}

	err := cmd.Run()
	if err == nil {
		return true, nil
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		if exitErr.ExitCode() == 1 {
			return false, nil
		}

		return false, fmt.Errorf("git merge-base --is-ancestor: exit %d\n%s: %w", exitErr.ExitCode(), exitErr.Stderr, errs.ErrValidation)
	}

	return false, safeexec.WrapError(err, bin, "merge-base")
}

// CatFileType returns the object type for ref. For tag refs:
// "tag" = annotated, "commit" = lightweight. In-process via go-git
// when available.
//
// Only a definite answer from the tag lookup — found, or a ref that is
// no annotated tag — moves on to the in-process ref resolution, which
// peels annotated tags and so would report one as a commit. Any other
// lookup failure asks git itself.
func (r *Repo) CatFileType(ctx context.Context, ref string) (string, error) {
	_, found, err := r.lookupTagObject(ref)
	if err == nil && found {
		return "tag", nil
	}

	if err == nil {
		if objType, ok := r.lookupRefObjectType(ref); ok {
			return objType, nil
		}
	}

	return r.Run(ctx, "cat-file", "-t", ref)
}

// lookupRefObjectType resolves ref in-process via go-git and reports
// whether it's a commit/blob/tree. Returns ok=false on any resolution
// failure so the caller can fall back to shelling out.
func (r *Repo) lookupRefObjectType(ref string) (string, bool) {
	var objType string

	err := r.withGoGit(func(repo *gogit.Repository) error {
		hash, err := repo.ResolveRevision(plumbing.Revision(ref))
		if err != nil {
			return err
		}

		switch {
		case objectExists(repo.CommitObject(*hash)):
			objType = "commit"
		case objectExists(repo.BlobObject(*hash)):
			objType = "blob"
		case objectExists(repo.TreeObject(*hash)):
			objType = "tree"
		}

		return nil
	})

	return objType, err == nil && objType != ""
}

func objectExists[T any](_ T, err error) bool {
	return err == nil
}

// resolveRevision resolves rev in-process under the go-git lock.
func (r *Repo) resolveRevision(rev string) (plumbing.Hash, error) {
	var hash plumbing.Hash

	err := r.withGoGit(func(repo *gogit.Repository) error {
		resolved, err := repo.ResolveRevision(plumbing.Revision(rev))
		if err != nil {
			return err
		}

		hash = *resolved

		return nil
	})

	return hash, err
}

// CatFileTag returns the raw object body of an annotated tag.
// In-process via go-git; reconstructs the canonical tag-object body
// (object/type/tag/tagger header lines + blank line + message + PGP
// signature) so downstream signature-detection parsers see the same
// shape as `git cat-file tag <tag>` produced.
func (r *Repo) CatFileTag(ctx context.Context, tag string) (string, error) {
	tagObj, found, err := r.lookupTagObject(tag)
	if err == nil && found {
		return renderTagObject(tagObj), nil
	}

	return r.Output(ctx, "--no-replace-objects", "cat-file", "tag", tag)
}

// VerifyTagSignature verifies the PGP signature on an annotated tag
// against an armored public-key ring, in-process via go-crypto/openpgp.
// Replaces `git tag -v` (which spawned `gpg --verify` against a disk
// keyring that had to be populated first via `gpg --import`).
//
// The tag object is read by git, not go-git: go-git refuses to open a
// repository that uses any extension, and git's own sparse checkout
// enables extensions.worktreeConfig, so on the sparse metadata checkout
// a release verifies its final tag in, a correctly signed tag was
// refused. Every other go-git reader here falls back to git; a
// signature check has nothing to fall back to, so it reads with git
// only, and verifies the bytes git signs, as `git verify-tag` does: the
// object up to its signature, without the compatibility signature
// header git strips (see signedTagPayload). The object must name the
// tag it is read under, so a signed release cannot be replayed as
// another one.
//
// Returns:
//   - signer: the signing entity's primary User ID ("Name <email>"),
//     empty when no identity was attached to the key.
//   - ok: true when the signature verifies; false when verification
//     fails (wrong key, corrupted signature, etc.).
//   - err: non-nil only for hard structural failures — tag not found,
//     not annotated, naming another tag, malformed keyring. A tag without a PGP signature,
//     or a failed verification with intact inputs, returns ok=false,
//     err=nil.
//
// armoredKeyring must contain at least the public half of the
// signer's key; every armor block in it is tried. An empty keyring
// returns ok=false, err=nil so callers can render the existing
// "verification requires signer's public key" hint.
func (r *Repo) VerifyTagSignature(ctx context.Context, tag string, armoredKeyring []byte) (string, string, bool, error) {
	if len(armoredKeyring) == 0 {
		return "", "", false, nil
	}

	keys, err := adapteropenpgp.PrimaryFingerprints(armoredKeyring)
	if err != nil || len(keys) == 0 {
		return "", "", false, fmt.Errorf("parse tag verification keyring: %w", errs.ErrMalformedInput)
	}

	body, err := r.annotatedTagObject(ctx, tag)
	if err != nil {
		return "", "", false, err
	}

	payload, signature := signedTagPayload(body)
	if !bytes.HasPrefix(signature, []byte("-----BEGIN PGP SIGNATURE-----")) {
		return "", "", false, nil
	}

	entity, err := adapteropenpgp.VerifyDetachedSigner(bytes.NewReader(payload), bytes.NewReader(signature), armoredKeyring)
	if errors.Is(err, errs.ErrPermissionDenied) {
		// Contract: a failed verify is not a function-level error —
		// it's "no Good signer," ok=false.
		return "", "", false, nil
	}

	if err != nil {
		return "", "", false, err
	}

	fingerprint := strings.ToUpper(hex.EncodeToString(entity.PrimaryKey.Fingerprint))

	for _, ident := range entity.Identities {
		if signer := identityDisplayString(ident); signer != "" {
			return signer, fingerprint, true, nil
		}
	}

	return "", fingerprint, true, nil
}

// annotatedTagObject returns the exact bytes of the annotated tag object
// refs/tags/<tag> names, and refuses one whose own `tag` header names
// another tag. Both reads use one object ID and ignore replacement refs,
// so what is verified is the object the ref names, and the name is read
// from the bytes that are verified.
func (r *Repo) annotatedTagObject(ctx context.Context, tag string) ([]byte, error) {
	ref := refsTagsPrefix + tagRefName(tag)

	oid, err := r.Run(ctx, "--no-replace-objects", "rev-parse", "--verify", "--quiet", ref+"^{tag}")
	if err != nil {
		return nil, fmt.Errorf("tag %q is not an annotated tag: %w: %w", tag, err, errs.ErrValidation)
	}

	body, err := r.Output(ctx, "--no-replace-objects", "cat-file", "tag", oid)
	if err != nil {
		return nil, fmt.Errorf("read tag %q: %w", tag, err)
	}

	if name, ok := domaingit.TagObjectName(body); !ok || name != tagRefName(tag) {
		return nil, fmt.Errorf("tag %q points at a tag object named %q: %w", tag, name, errs.ErrValidation)
	}

	return []byte(body), nil
}

// signatureStarts are the lines git recognises as the start of an object
// signature (gpg-interface.c), whichever format made it.
var signatureStarts = [][]byte{
	[]byte("-----BEGIN PGP SIGNATURE-----"),
	[]byte("-----BEGIN PGP MESSAGE-----"),
	[]byte("-----BEGIN SIGNED MESSAGE-----"),
	[]byte("-----BEGIN SSH SIGNATURE-----"),
}

// signedTagPayload returns the payload a tag object's signature covers,
// and the signature: splitSignedTag, then the compatibility signature
// header removed, which is what `git verify-tag` checks.
func signedTagPayload(body []byte) ([]byte, []byte) {
	payload, signature := splitSignedTag(body)

	return stripCompatibilitySignature(payload), signature
}

// stripCompatibilitySignature removes a `gpgsig` or `gpgsig-sha256` header,
// with its continuation lines, from a tag payload, as git's
// remove_signature does before verifying. A tag in a repository using
// both hash algorithms carries its signature over the other algorithm's
// object in such a header, and its own signature excludes it.
//
// Measured against git 2.53 rather than assumed: only headers count, not
// the message; the name must be followed by a space; and git removes only
// the LAST such header, so a payload with two keeps the first. Removing
// more would verify a payload git does not.
func stripCompatibilitySignature(payload []byte) []byte {
	start, end := -1, -1
	inHeader := false

	for at := 0; at < len(payload); {
		line := payload[at:]

		next := len(payload)
		if newline := bytes.IndexByte(line, '\n'); newline >= 0 {
			next = at + newline + 1
		}

		switch {
		case inHeader && line[0] == ' ':
			end = next
		case bytes.HasPrefix(line, []byte("gpgsig ")) || bytes.HasPrefix(line, []byte("gpgsig-sha256 ")):
			start, end, inHeader = at, next, true
		case line[0] == '\n':
			next = len(payload)
		default:
			inHeader = false
		}

		at = next
	}

	if start < 0 {
		return payload
	}

	return append(append(make([]byte, 0, len(payload)-(end-start)), payload[:start]...), payload[end:]...)
}

// splitSignedTag splits a tag object the way git's parse_signed_buffer
// does: the signature starts at the last line that starts a signature,
// and everything before it is the signed payload. A signature-looking
// block earlier in the message is part of the payload, as it is to git.
func splitSignedTag(body []byte) ([]byte, []byte) {
	cut := len(body)

	for at := 0; at < len(body); {
		line := body[at:]

		for _, start := range signatureStarts {
			if bytes.HasPrefix(line, start) {
				cut = at

				break
			}
		}

		next := bytes.IndexByte(line, '\n')
		if next < 0 {
			break
		}

		at += next + 1
	}

	return body[:cut], body[cut:]
}

// VerifyTagSSHAgainstAllowedSigners runs `git tag -v` with gpg.format=ssh and
// gpg.ssh.allowedSignersFile pinned to allowedSignersPath. Git
// invokes ssh-keygen -Y verify internally; exit 0 means the tag is
// signed AND the signer's public key appears in the allowed_signers
// file with the right principal/namespace.
//
// Returns:
//   - ok=true: signed by an allow-listed key.
//   - ok=false: signed but signer not in allowed_signers (denial).
//   - err non-nil: the tag isn't signed, isn't annotated, the file is
//     missing, or git itself errored — distinguished by combined-output
//     parsing. ErrPermissionDenied wraps the "not in allowed_signers"
//     case so the prerequisites orchestrator can map it to exit 77.
func (r *Repo) VerifyTagSSHAgainstAllowedSigners(ctx context.Context, tag, allowedSignersPath string) (bool, string, error) {
	args := []string{
		"-c", hooksDisabledConfig,
		"-c", "gpg.format=ssh",
		"-c", "gpg.ssh.allowedSignersFile=" + allowedSignersPath,
	}

	// ssh-keygen verifies as the job's account; one without a passwd entry
	// gets a private one, with a scratch home, as verifying reads none.
	if account := r.sshAccount(ctx); !account.Listed {
		dir, err := os.MkdirTemp(runcontext.TempRoot(os.Getenv), "forge-ci-ssh.")
		if err != nil {
			return false, "", fmt.Errorf("verify SSH signature of tag %q: create temp dir: %w", tag, err)
		}
		defer func() { _ = os.RemoveAll(dir) }()

		tools, err := account.SSHTools(filepath.Join(dir, "account"), dir)
		if err != nil {
			return false, "", fmt.Errorf("verify SSH signature of tag %q: %w", tag, err)
		}

		args = append(args, "-c", "gpg.ssh.program="+tools.Keygen)
	}

	out, err := r.Run(ctx, append(args, "tag", "-v", tag)...)
	if err == nil {
		return true, out, nil
	}

	// On non-zero exit, the wrapped error carries git's stderr appended
	// after the safeexec wrap. "No principal matched." is the canonical
	// ssh-keygen -Y verify message when the signature is valid but the
	// signer isn't in allowed_signers — distinct from "no signature".
	msg := err.Error()
	// git verifies SSH signatures through ssh-keygen. Without it git prints
	// "cannot run ssh-keygen: No such file or directory", which is no
	// missing allowed_signers file and must not read as one.
	if strings.Contains(msg, "cannot run ssh-keygen") {
		return false, msg, fmt.Errorf("verify SSH signature of tag %q: ssh-keygen is not installed (install openssh-client): %w", tag, errs.ErrPrerequisite)
	}

	if strings.Contains(msg, "Unable to open allowed keys file") || strings.Contains(msg, "No such file or directory") {
		return false, msg, fmt.Errorf("read SSH allowed_signers file for tag %q: %w: %w", tag, err, errs.ErrMissingInput)
	}

	if strings.Contains(msg, "No principal matched") {
		return false, msg, fmt.Errorf("tag %q signature is valid but signer is not in allowed_signers: %w", tag, errs.ErrPermissionDenied)
	}

	return false, msg, err
}

// identityDisplayString renders an openpgp.Identity as "name <email>",
// falling back to whichever of name/email is non-empty. Returns "" when
// the identity has no UserId or both fields are blank.
func identityDisplayString(ident *openpgp.Identity) string {
	if ident == nil || ident.UserId == nil {
		return ""
	}

	name := strings.TrimSpace(ident.UserId.Name)
	email := strings.TrimSpace(ident.UserId.Email)

	switch {
	case name != "" && email != "":
		return name + " <" + email + ">"
	case name != "":
		return name
	case email != "":
		return email
	}

	return ""
}

// TaggerInfo returns the tagger metadata for refs/tags/<tag> as
// (name+email, ISO8601 date). Both fields are best-effort: missing
// values (lightweight tags) come back as empty strings.
//
// In-process via go-git. Replaces two `git for-each-ref` subprocesses
// with a single tag-object read.
func (r *Repo) TaggerInfo(ctx context.Context, tag string) (domaingit.TaggerInfo, error) {
	tagObj, found, err := r.lookupTagObject(tag)
	if err == nil {
		if !found {
			return domaingit.TaggerInfo{}, nil
		}

		who := fmt.Sprintf("%s <%s>", tagObj.Tagger.Name, tagObj.Tagger.Email)
		date := tagObj.Tagger.When.Format("2006-01-02 15:04:05 -0700")

		return domaingit.TaggerInfo{Tagger: who, Date: date}, nil
	}

	tagger, err := r.Run(ctx, "for-each-ref", refsTagsPrefix+tag,
		"--format=%(taggername) <%(taggeremail:trim)>")
	if err != nil {
		return domaingit.TaggerInfo{}, err
	}

	date, err := r.Run(ctx, "for-each-ref", refsTagsPrefix+tag,
		"--format=%(taggerdate:iso8601)")
	if err != nil {
		return domaingit.TaggerInfo{}, err
	}

	if strings.TrimSpace(tagger) == "<>" {
		tagger = ""
	}

	return domaingit.TaggerInfo{Tagger: tagger, Date: date}, nil
}

// CommitInfo returns metadata about commit sha. Used by the summary
// prerequisites writer.
func (r *Repo) CommitInfo(ctx context.Context, sha string) (domaingit.CommitInfo, error) {
	author, err := r.Run(ctx, "log", "-1", "--format=%an <%ae>", sha)
	if err != nil {
		return domaingit.CommitInfo{}, err
	}

	date, err := r.Run(ctx, "log", "-1", "--format=%cs", sha)
	if err != nil {
		return domaingit.CommitInfo{}, err
	}

	message, err := r.Run(ctx, "log", "-1", "--format=%s", sha)
	if err != nil {
		return domaingit.CommitInfo{}, err
	}

	body, err := r.Run(ctx, "cat-file", "commit", sha)
	if err != nil {
		return domaingit.CommitInfo{}, err
	}

	return domaingit.CommitInfo{Author: author, Date: date, Message: message, Body: body}, nil
}

var errCommitRangeEnds = errors.New("commit range ends are not plain revisions")

var commitRangeEnd = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._/-]*$`)

// CommitRange returns the commits head has and base does not, newest
// first. Both ends are plain revisions; anything git could read as an
// option is refused.
func (r *Repo) CommitRange(ctx context.Context, base, head string) ([]domaingit.Commit, error) {
	if !commitRangeEnd.MatchString(base) || !commitRangeEnd.MatchString(head) || strings.Contains(base+head, "..") {
		return nil, fmt.Errorf("%w: %q..%q", errCommitRangeEnds, base, head)
	}

	args := append(r.safeDirArgs(), "log", "--format=raw", "-z", "--no-color", "--no-show-signature", "--end-of-options", base+".."+head)

	out, err := r.Output(ctx, args...)
	if err != nil {
		return nil, err
	}

	return domaingit.ParseRawLog(out), nil
}

// TagMessage returns the message body of an annotated tag. In-process
// via go-git when available — no subprocess and no fragile parsing of
// `git tag -l -n999`'s leading-column padding.
func (r *Repo) TagMessage(ctx context.Context, tag string) (string, error) {
	tagObj, found, err := r.lookupTagObject(tag)
	if err == nil && found {
		// go-git's Message includes the PGP signature trailer when
		// present; strip it so callers see only the human-authored body.
		msg, _, _ := strings.Cut(tagObj.Message, "-----BEGIN PGP SIGNATURE-----")

		return strings.TrimRight(msg, "\n"), nil
	}

	out, err := r.Run(ctx, "tag", "-l", "-n999", tag)
	if err != nil {
		return "", err
	}
	// Format: "<tag> <message line 1>\n    <message line 2>\n..."
	// Strip the first whitespace-separated column on each line.
	lines := strings.Split(out, "\n")

	stripped := make([]string, 0, len(lines))
	for _, line := range lines {
		_, rest, found := strings.Cut(line, " ")
		if !found {
			stripped = append(stripped, "")

			continue
		}

		stripped = append(stripped, strings.TrimLeft(rest, " "))
	}

	return strings.Join(stripped, "\n"), nil
}

// tagRefName accepts either spelling of a tag — the short name ("v1.2.3") or
// the full ref path ("refs/tags/v1.2.3") — and returns the short name.
//
// go-git's Repository.Tag builds refs/tags/<name> itself, so handing it a full
// ref path looks up refs/tags/refs/tags/<name> and finds nothing. git accepts
// both spellings, so this adapter does too, and it normalises here rather than
// asking every call site to remember: the failure mode is silent. The lookup
// misses, resolution falls through to a peeling resolver, and an annotated tag
// is reported as its commit — which is how `release validate-tag` came to
// refuse every annotated release tag as "not an annotated tag object".
//
// A revision expression ("v1.2.3^{commit}") keeps its suffix, so it is not
// found as a tag name and falls through to the resolver that understands it.
func tagRefName(ref string) string {
	return strings.TrimPrefix(ref, "refs/tags/")
}

// lookupTagObject resolves tag to a refs/tags/<tag> ref and returns
// the annotated tag object. found=false when the ref exists but
// points at a lightweight tag (a commit, not a tag object).
func (r *Repo) lookupTagObject(tag string) (*object.Tag, bool, error) {
	var tagObj *object.Tag

	err := r.withGoGit(func(repo *gogit.Repository) error {
		ref, err := repo.Tag(tagRefName(tag))
		if err != nil {
			if errors.Is(err, gogit.ErrTagNotFound) {
				return nil
			}

			return err
		}

		// The decoded tag is held in memory; nothing read from it later
		// goes back to storage.
		tagObj, err = repo.TagObject(ref.Hash())
		if errors.Is(err, plumbing.ErrObjectNotFound) {
			// Lightweight tag — ref points at a commit, not a tag object.
			tagObj = nil

			return nil
		}

		return err
	})
	if err != nil {
		return nil, false, err
	}

	return tagObj, tagObj != nil, nil
}

// renderTagObject re-renders an annotated tag's canonical body so
// callers that parse the raw `git cat-file tag` output see the same
// shape. Header order matches git's spec.
func renderTagObject(t *object.Tag) string { //nolint:varnamelen // idiomatic short name (testing/http/io conventions).
	var builder strings.Builder

	_, _ = fmt.Fprintf(&builder, "object %s\n", t.Target)
	_, _ = fmt.Fprintf(&builder, "type %s\n", t.TargetType)
	_, _ = fmt.Fprintf(&builder, "tag %s\n", t.Name)
	_, _ = fmt.Fprintf(&builder, "tagger %s <%s> %d %s\n", t.Tagger.Name, t.Tagger.Email,
		t.Tagger.When.Unix(), t.Tagger.When.Format("-0700"))
	builder.WriteString("\n")
	builder.WriteString(t.Message)

	if !strings.HasSuffix(t.Message, "\n") {
		builder.WriteString("\n")
	}

	if t.PGPSignature != "" {
		builder.WriteString(t.PGPSignature)

		if !strings.HasSuffix(t.PGPSignature, "\n") {
			builder.WriteString("\n")
		}
	}

	return builder.String()
}

// HasPathspecChanges reads tracked and untracked changes without refreshing the
// index or invoking repository filesystem-monitor hooks. Used by dry-run plans.
func (r *Repo) HasPathspecChanges(ctx context.Context, pathspecs []string) (bool, error) {
	args := []string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "status", "--porcelain=v1", "--"}
	out, err := r.Run(ctx, append(args, pathspecs...)...)

	return out != "", err
}

// sshAccount is the account ssh-keygen runs as.
func (r *Repo) sshAccount(ctx context.Context) jobuser.Account {
	if r.SSHAccount != nil {
		return *r.SSHAccount
	}

	return jobuser.Current(ctx)
}
