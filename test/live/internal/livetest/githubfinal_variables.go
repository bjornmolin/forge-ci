// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	sdk "github.com/google/go-github/v91/github"
)

var (
	errFinalInheritedVariable   = errors.New("final runtime inherits disabled variable")
	errFinalVariablesIncomplete = errors.New("incomplete variable inventory")
	errFinalVariablesInvalid    = errors.New("invalid variable inventory")
)

func finalDisabledVariable(name string) bool {
	switch strings.ToUpper(name) {
	case "FORGE_CI_RUNTIME_VULNERABILITIES", "FORGE_CI_RUNTIME_BUILD_CACHE_REPO", "RUNTIME_IMAGE_RETENTION":
		return true
	}

	return false
}

// The frozen runtime workflow declares no environment, so repository and
// organization variables are its only configuration-variable scopes. Observe
// actual applicability through the repository Variables read permission, never
// an organization-wide inventory requiring broader authority. This requires the
// fresh empty repository to exist; inability to observe fails before staging.
func (s *finalStage) inheritedVariables(ctx context.Context) error {
	if err := s.identity(ctx); err != nil {
		return err
	}

	list, response, err := s.trial.api.Actions.ListRepoOrgVariables(ctx, finalOrg, s.repo.name, &sdk.ListOptions{PerPage: 100})
	if err := finalVariableList(list, response, err); err != nil {
		return fmt.Errorf("cannot admit final inherited variables: %w", err)
	}

	for _, variable := range list.Variables {
		// This endpoint is already filtered by applicability. Never disregard
		// an entry based on its visibility or value, including an empty value.
		if finalDisabledVariable(variable.Name) {
			return fmt.Errorf("%w: name=%s", errFinalInheritedVariable, finalDiagnosticName(strings.ToUpper(variable.Name)))
		}
	}

	return nil
}

func finalVariableList(list *sdk.ActionsVariables, response *sdk.Response, err error) error {
	if err != nil || response == nil || response.StatusCode != http.StatusOK || response.NextPage != 0 || list == nil || list.Variables == nil || list.TotalCount != len(list.Variables) {
		return fmt.Errorf("%w: %s", errFinalVariablesIncomplete, finalAPIStatus(response, err))
	}

	seen := map[string]bool{}
	for _, variable := range list.Variables {
		if variable == nil || variable.Name == "" || seen[strings.ToUpper(variable.Name)] {
			return errFinalVariablesInvalid
		}

		seen[strings.ToUpper(variable.Name)] = true
	}

	return nil
}

// ErrorResponse.Errors is server-controlled too. Emit only a small vocabulary
// of recognized schema tokens, never arbitrary strings or Message/Value fields.
func finalValidationErrors(err error) string {
	var response *sdk.ErrorResponse
	if !errors.As(err, &response) || len(response.Errors) == 0 {
		return ""
	}

	allowed := func(value string, known ...string) string {
		for _, token := range known {
			if value == token {
				return token
			}
		}

		return "other"
	}

	var result strings.Builder
	for _, detail := range response.Errors[:min(3, len(response.Errors))] {
		fmt.Fprintf(&result, " validation[resource=%s field=%s code=%s]",
			allowed(detail.Resource, "ActionsVariable", "RepositoryVariable", "Variable"),
			allowed(detail.Field, "name", "value"),
			allowed(detail.Code, "missing", "missing_field", "invalid", "already_exists", "unprocessable", "custom"))
	}

	return result.String()
}
