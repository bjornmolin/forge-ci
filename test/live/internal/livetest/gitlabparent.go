// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	gitlabapi "gitlab.com/gitlab-org/api/client-go"
)

const parentPullScope = "release/parent-pull"

const parentPullOnly = "pull-only"

var (
	errParentRevocationIdentity    = errors.New("private parent: missing exact revocation identity")
	errParentRevocationFailed      = errors.New("private parent: exact deploy-token revocation failed")
	errParentRevocationUnconfirmed = errors.New("private parent: deploy-token revocation was not confirmed")
	errParentProjectIdentity       = errors.New("private parent: invalid project identity")
	errParentTokenCreation         = errors.New("private parent: deploy-token creation failed (not retried)")
	errParentTokenAuthority        = errors.New("private parent: deploy-token response does not prove bounded pull-only authority")
	errParentVariableCreation      = errors.New("private parent: protected scoped variable creation failed")
	errParentVariableScope         = errors.New("private parent: provider did not confirm the protected variable scope")
)

// GitLabPrivateParent provisions only the scratch publication project's
// read_registry deploy token. It never lends the controller credential to a
// builder. Repository cleanup is already registered by the caller; exact-token
// revocation is registered before the create, including partial setup failures.
// The returned credentials feed access probes and the evidence redactor, never logs.
func GitLabPrivateParent(tb TB, target Target, consumer, publication string) map[string]string {
	tb.Helper()
	requireAccepted(tb, target)

	client, err := gitlabapi.NewClient(target.Token, gitlabapi.WithBaseURL(target.BaseURL()+"/api/v4/"),
		gitlabapi.WithHTTPClient(HTTPClient(tb, target, time.Minute)), gitlabapi.WithCustomRetryMax(0))
	if err != nil {
		tb.Fatalf("private parent: initialize scoped client")
	}

	if !strings.HasPrefix(consumer, "fci-") || !strings.HasPrefix(publication, "fci-") || strings.ContainsAny(consumer+publication, "/\\") {
		tb.Fatalf("private parent acceptance requires scratch projects")
	}

	ctx := Context(tb)

	pub, _, err := client.Projects.GetProject(RepoSlug(target, publication), nil, gitlabapi.WithContext(ctx))
	if err != nil || !privateParentProjectMatches(pub, RepoSlug(target, publication)) {
		tb.Fatalf("private parent publication project identity/visibility not established")
	}

	consumerProject, _, err := client.Projects.GetProject(RepoSlug(target, consumer), nil, gitlabapi.WithContext(ctx))
	if err != nil || consumerProject == nil || consumerProject.ID <= 0 || consumerProject.PathWithNamespace != RepoSlug(target, consumer) {
		tb.Fatalf("private parent consumer identity not established")
	}

	var id int64

	tb.Cleanup(func() {
		if id == 0 {
			return
		}

		cleanup, cancel := cleanupContext(time.Minute)
		defer cancel()

		if err := revokeGitLabParentToken(cleanup, client, pub.ID, id); err != nil {
			tb.Errorf("%v", err)
		}
	})

	token, err := createGitLabParentToken(ctx, client, pub.ID, func(created int64) { id = created })
	if err != nil {
		tb.Fatalf("%v", err)
	}

	if err := installGitLabParentVariables(ctx, client, consumerProject.ID, target.BaseURL(), token); err != nil {
		tb.Fatalf("%v", err)
	}

	return map[string]string{"parent-pull": token.Token, "parent-user": token.Username}
}

func privateParentProjectMatches(project *gitlabapi.Project, slug string) bool {
	return project != nil && project.ID > 0 && project.PathWithNamespace == slug && project.Visibility == gitlabapi.PrivateVisibility
}

func revokeGitLabParentToken(ctx context.Context, client *gitlabapi.Client, project, id int64) error {
	if project <= 0 || id <= 0 {
		return errParentRevocationIdentity
	}

	if _, err := client.DeployTokens.DeleteProjectDeployToken(project, id, gitlabapi.WithContext(ctx)); err != nil {
		return errParentRevocationFailed
	}

	remaining, response, err := client.DeployTokens.GetProjectDeployToken(project, id, gitlabapi.WithContext(ctx))
	if response != nil && response.StatusCode == http.StatusNotFound {
		return nil
	}

	if err != nil || remaining == nil || remaining.ID != id || !remaining.Revoked {
		return errParentRevocationUnconfirmed
	}

	return nil
}

// RequireGitLabParentScopeDenial uses the same pull token against a different
// private scratch project. It first proves the image exists with the controller
// credential before checking the pull token's restricted authority.
func RequireGitLabParentScopeDenial(tb TB, target Target, reference string, secrets map[string]string) {
	tb.Helper()

	ref, err := name.NewDigest(reference)
	if err != nil {
		tb.Fatalf("invalid parent scope probe digest")
	}

	options, err := registryRemoteOptions(target)
	if err != nil {
		tb.Fatalf("private parent transport unavailable")
	}

	observed, err := remote.Head(ref, append(slices.Clone(options), remote.WithContext(Context(tb)))...)
	if err != nil || observed.Digest.String() != ref.DigestStr() {
		tb.Fatalf("scope-denial probe image existence was not established")
	}

	options = append(options, remote.WithContext(Context(tb)), remote.WithAuth(&authn.Basic{Username: secrets["parent-user"], Password: secrets["parent-pull"]}))
	_, err = remote.Head(ref, options...)

	var denied *transport.Error
	if !errors.As(err, &denied) || (denied.StatusCode != http.StatusUnauthorized && denied.StatusCode != http.StatusForbidden) {
		tb.Fatalf("private parent credential was not denied outside its publication project")
	}
}

// RequireGitLabPrivateParentAccess proves registry visibility separately from
// source visibility, and that this deploy token (not the controller) can read
// the exact digest. Denial must be authentication/authorization, not absence.
func RequireGitLabPrivateParentAccess(tb TB, target Target, reference string, secrets map[string]string) {
	tb.Helper()

	ref, err := name.NewDigest(reference)
	if err != nil {
		tb.Fatalf("invalid private parent digest")
	}

	options, err := registryRemoteOptions(target)
	if err != nil {
		tb.Fatalf("private parent transport unavailable")
	}

	for _, mode := range []string{"anonymous", "invalid", parentPullOnly} {
		auth := authn.Anonymous

		if mode != "anonymous" {
			password := "invalid-fixture-credential"
			if mode == parentPullOnly {
				password = secrets["parent-pull"]
			}

			auth = &authn.Basic{Username: secrets["parent-user"], Password: password}
		}

		probe := append(slices.Clone(options), remote.WithContext(Context(tb)), remote.WithAuth(auth))

		descriptor, err := remote.Head(ref, probe...)
		if mode == parentPullOnly {
			if err != nil || descriptor.Digest.String() != ref.DigestStr() {
				tb.Fatalf("private parent pull-only credential did not resolve the exact digest")
			}
		} else {
			var denied *transport.Error
			if !errors.As(err, &denied) || (denied.StatusCode != http.StatusUnauthorized && denied.StatusCode != http.StatusForbidden) {
				tb.Fatalf("private parent %s read did not prove credential denial", mode)
			}
		}
	}
}

func createGitLabParentToken(ctx context.Context, client *gitlabapi.Client, project int64, created func(int64)) (*gitlabapi.DeployToken, error) {
	if project <= 0 {
		return nil, errParentProjectIdentity
	}

	expires := time.Now().UTC().Add(24 * time.Hour)
	token, _, err := client.DeployTokens.CreateProjectDeployToken(project, &gitlabapi.CreateProjectDeployTokenOptions{
		Name: new("fci-private-parent"), ExpiresAt: &expires, Scopes: &[]string{"read_registry"},
	}, gitlabapi.WithContext(ctx))
	// Never render SDK errors: a provider can echo a submitted credential.
	if err != nil {
		return nil, errParentTokenCreation
	}

	if token != nil && token.ID > 0 {
		created(token.ID)
	}

	if token == nil || token.ID <= 0 || token.Username == "" || token.Token == "" || token.Revoked || token.Expired ||
		!slices.Equal(token.Scopes, []string{"read_registry"}) || token.ExpiresAt == nil || !token.ExpiresAt.After(time.Now()) || token.ExpiresAt.After(expires.Add(time.Minute)) {
		return nil, errParentTokenAuthority
	}

	return token, nil
}

func installGitLabParentVariables(ctx context.Context, client *gitlabapi.Client, project int64, origin string, token *gitlabapi.DeployToken) error {
	for _, variable := range []struct {
		name, value string
		masked      bool
	}{
		{"PARENT_REGISTRY_USER", token.Username, false},
		{"PARENT_REGISTRY_READ_TOKEN", token.Token, true},
		{"PARENT_REGISTRY_AUTH_ORIGIN", origin, false},
	} {
		stored, _, err := client.ProjectVariables.CreateVariable(project, &gitlabapi.CreateProjectVariableOptions{
			Key: new(variable.name), Value: new(variable.value), Protected: new(true), Masked: new(variable.masked),
			Raw: new(true), EnvironmentScope: new(parentPullScope),
		}, gitlabapi.WithContext(ctx))
		if err != nil {
			return errParentVariableCreation
		}

		if stored == nil || stored.Key != variable.name || stored.Value != variable.value || !stored.Protected || !stored.Raw || stored.Masked != variable.masked || stored.EnvironmentScope != parentPullScope {
			return errParentVariableScope
		}
	}

	return nil
}
