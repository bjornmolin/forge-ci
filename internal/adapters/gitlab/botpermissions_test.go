// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package gitlab_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/diggsweden/forge-ci/internal/adapters/gitlab"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/internal/testutil/fakegitserver"
)

// TestValidateBotPermissions_RefusalsAreMissingAndOutagesFail answers each
// probe with its own status. A refusal or a hidden project turns only that
// permission off; an unavailable or rate-limited GitLab fails the check with
// its class, because `validate prerequisites` would otherwise report an
// outage as an invalid token (exit 77) and send the operator to widen a scope.
func TestValidateBotPermissions_RefusalsAreMissingAndOutagesFail(t *testing.T) {
	t.Parallel()

	const project = "/api/v4/projects/group%2Fproject"

	for _, tc := range []struct {
		name                 string
		user, repo, branches int
		want                 provider.BotPermissions
		wantErr              error
	}{
		{name: "user denied", user: http.StatusUnauthorized, repo: http.StatusOK, branches: http.StatusOK, want: provider.BotPermissions{RepoAccessible: true, BranchesAccessible: true}},
		{name: "project hidden", user: http.StatusOK, repo: http.StatusNotFound, branches: http.StatusOK, want: provider.BotPermissions{UserAccessible: true, BranchesAccessible: true}},
		{name: "branches forbidden", user: http.StatusOK, repo: http.StatusOK, branches: http.StatusForbidden, want: provider.BotPermissions{UserAccessible: true, RepoAccessible: true}},
		{name: "project unavailable", user: http.StatusOK, repo: http.StatusBadGateway, branches: http.StatusOK, wantErr: errs.ErrDependencyUnavailable},
		{name: "user rate limited", user: http.StatusTooManyRequests, repo: http.StatusOK, branches: http.StatusOK, wantErr: errs.ErrRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := fakegitserver.NewGitLab(t)
			for path, status := range map[string]int{"/api/v4/user": tc.user, project: tc.repo, project + "/repository/branches": tc.branches} {
				srv.OnGet(path, func(fakegitserver.Request) fakegitserver.Response {
					return fakegitserver.Response{Status: status, Body: `{}`}
				})
			}

			p := &gitlab.Provider{Env: envFunc(map[string]string{"GITLAB_TOKEN": "glpat_test"}), APIBaseOverride: srv.URL(), HTTPClient: srv.Client()}

			got, err := p.ValidateBotPermissions(context.Background(), "group/project")
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || errors.Is(err, errs.ErrPermissionDenied) || got != nil {
					t.Fatalf("got %+v, %v; want only %v", got, err, tc.wantErr)
				}

				return
			}

			if err != nil || got == nil || *got != tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

// TestValidateBotPermissions_ReadsPushAccess reads the bot's role from the
// project response. Below Developer it reports nothing rather than a refusal:
// a role held through an ancestor group is not in the response.
func TestValidateBotPermissions_ReadsPushAccess(t *testing.T) {
	t.Parallel()

	const project = "/api/v4/projects/group%2Fproject"

	for _, tc := range []struct {
		name, body string
		want       provider.PushAccess
	}{
		{"project maintainer", `{"permissions":{"project_access":{"access_level":40},"group_access":null}}`, provider.PushAllowed},
		{"group developer", `{"permissions":{"project_access":null,"group_access":{"access_level":30}}}`, provider.PushAllowed},
		{"project reporter", `{"permissions":{"project_access":{"access_level":20},"group_access":null}}`, provider.PushUnknown},
		{"no membership shown", `{"permissions":{"project_access":null,"group_access":null}}`, provider.PushUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := fakegitserver.NewGitLab(t)
			for path, body := range map[string]string{"/api/v4/user": `{}`, project: tc.body, project + "/repository/branches": `[]`} {
				srv.OnGet(path, func(fakegitserver.Request) fakegitserver.Response {
					return fakegitserver.Response{Status: http.StatusOK, Body: body}
				})
			}

			p := &gitlab.Provider{Env: envFunc(map[string]string{"GITLAB_TOKEN": "glpat_test"}), APIBaseOverride: srv.URL(), HTTPClient: srv.Client()}

			got, err := p.ValidateBotPermissions(context.Background(), "group/project")
			if err != nil || got == nil || got.Push != tc.want || !got.RepoAccessible {
				t.Fatalf("got %+v, %v; want Push %v", got, err, tc.want)
			}
		})
	}
}
