// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// ErrGitLabFindingsUnavailable is not successful ingestion. Where the
// Ultimate-only API is unavailable or forbidden (the lab's CE GitLab), the
// live scenario logs it and retains the uploaded report, with a receipt that
// says ingestion was not proven.
var ErrGitLabFindingsUnavailable = errors.New("GitLab vulnerability findings API unavailable: provider version, license or project permission")

// ErrGitLabFindingNotObserved means the current findings contain no exact match.
// Callers may retry ingestion; this is neither a transport failure nor coverage.
var ErrGitLabFindingNotObserved = errors.New("GitLab finding not observed")

var (
	errGitLabFindingIdentity   = errors.New("invalid GitLab ingestion observation identity")
	errGitLabFindingRequest    = errors.New("construct GitLab findings request")
	errGitLabFindingTransport  = errors.New("read GitLab findings transport failed")
	errGitLabFindingHTTP       = errors.New("GitLab findings HTTP")
	errGitLabFindingBody       = errors.New("read bounded GitLab findings response")
	errGitLabFindingJSON       = errors.New("invalid GitLab findings response")
	errGitLabFindingUUID       = errors.New("matched GitLab finding has no bounded UUID")
	errGitLabFindingField      = errors.New("matched GitLab finding exceeds receipt field bound")
	errGitLabFindingPagination = errors.New("invalid GitLab findings pagination")
	errGitLabFindingPages      = errors.New("GitLab findings exceeded page bound")
)

// GitLabContainerFinding is an independent expected projection, not the
// engine's report decoder. GitLab assigns its own finding UUID on ingestion.
type GitLabContainerFinding struct {
	CVE      string `json:"CVE"`
	Severity string `json:"Severity"`
	Scanner  string `json:"Scanner"`
	Image    string `json:"Image"`
	Package  string `json:"Package"`
	Version  string `json:"Version"`
	OS       string `json:"OS"`
}

// GitLabIngestionObservation retains only the matched server projection, never
// arbitrary finding descriptions or API bodies. Pipeline is the exact request
// filter; the findings endpoint does not return a pipeline field.
type GitLabIngestionObservation struct {
	UUID     string                 `json:"UUID"`
	Project  int64                  `json:"Project"`
	Pipeline int64                  `json:"Pipeline"`
	Finding  GitLabContainerFinding `json:"Finding"`
}

// RequireGitLabIngestionCells propagates missing mandatory cells to the parent
// scenario, even if another subtest passed. Failures still dominate a skip.
func RequireGitLabIngestionCells(tb TB, completed int) {
	tb.Helper()

	if completed != 2 {
		NotCoveredf(tb, "native report ingestion requires both cells; completed %d of 2", completed)
	}
}

// GitLabHasContainerFinding reads the documented pipeline-filtered Findings
// REST API, with pagination. An uploaded JSON artifact is never this oracle.
// https://docs.gitlab.com/api/vulnerability_findings/
// This API is deprecated but still documented; a removed endpoint is explicit
// not-coverage rather than silently falling back to artifact existence.
func GitLabHasContainerFinding(ctx context.Context, client *http.Client, base, token string, project, pipeline int64, want GitLabContainerFinding) (*GitLabIngestionObservation, error) {
	if project <= 0 || pipeline <= 0 || want.CVE == "" || want.Image == "" {
		return nil, errGitLabFindingIdentity
	}

	for page := 1; page <= 100; page++ {
		address := fmt.Sprintf("%s/api/v4/projects/%d/vulnerability_findings?pipeline_id=%d&report_type=container_scanning&scope=all&per_page=100&page=%d", strings.TrimSuffix(base, "/"), project, pipeline, page)

		body, next, err := readGitLabFindingsPage(ctx, client, address, token)
		if err != nil {
			return nil, err
		}

		observation, err := matchGitLabFindings(body, project, pipeline, want)
		if !errors.Is(err, ErrGitLabFindingNotObserved) {
			return observation, err
		}

		if next == "" {
			return nil, ErrGitLabFindingNotObserved
		}

		n, err := strconv.Atoi(next)
		if err != nil || n != page+1 {
			return nil, errGitLabFindingPagination
		}
	}

	return nil, errGitLabFindingPages
}

func readGitLabFindingsPage(ctx context.Context, client *http.Client, address, token string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, "", errGitLabFindingRequest
	}

	req.Header.Set("PRIVATE-TOKEN", token)

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", errGitLabFindingTransport
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))

	closeErr := resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		return nil, "", ErrGitLabFindingsUnavailable
	case http.StatusOK:
	default:
		return nil, "", fmt.Errorf("%w %d", errGitLabFindingHTTP, resp.StatusCode)
	}

	if readErr != nil || closeErr != nil || len(body) > 4<<20 {
		return nil, "", errGitLabFindingBody
	}

	return body, resp.Header.Get("X-Next-Page"), nil
}

type gitLabFinding struct {
	UUID       string `json:"uuid"`
	ReportType string `json:"report_type"`
	Severity   string `json:"severity"`
	Scanner    struct {
		ID string `json:"external_id"`
	} `json:"scanner"`
	Identifiers []struct {
		Type string `json:"external_type"`
		ID   string `json:"external_id"`
	} `json:"identifiers"`
	Project struct {
		ID int64 `json:"id"`
	} `json:"project"`
	Location struct {
		Image      string `json:"image"`
		OS         string `json:"operating_system"`
		Dependency struct {
			Package struct {
				Name string `json:"name"`
			} `json:"package"`
			Version string `json:"version"`
		} `json:"dependency"`
	} `json:"location"`
}

func matchGitLabFindings(body []byte, project, pipeline int64, want GitLabContainerFinding) (*GitLabIngestionObservation, error) {
	var findings []gitLabFinding
	if err := json.Unmarshal(body, &findings); err != nil || findings == nil {
		return nil, errGitLabFindingJSON
	}

	for _, finding := range findings {
		if !finding.matches(project, want) {
			continue
		}

		for _, id := range finding.Identifiers {
			if id.Type == "cve" && id.ID == want.CVE {
				observed := GitLabContainerFinding{CVE: id.ID, Severity: finding.Severity, Scanner: finding.Scanner.ID,
					Image: finding.Location.Image, OS: finding.Location.OS, Package: finding.Location.Dependency.Package.Name, Version: finding.Location.Dependency.Version}
				if err := validateGitLabFindingReceipt(finding.UUID, observed); err != nil {
					return nil, err
				}

				return &GitLabIngestionObservation{UUID: finding.UUID, Project: finding.Project.ID, Pipeline: pipeline, Finding: observed}, nil
			}
		}
	}

	return nil, ErrGitLabFindingNotObserved
}

func (finding gitLabFinding) matches(project int64, want GitLabContainerFinding) bool {
	return finding.Project.ID == project && finding.ReportType == "container_scanning" && strings.EqualFold(finding.Severity, want.Severity) && finding.Scanner.ID == want.Scanner && finding.Location.Image == want.Image && finding.Location.OS == want.OS && finding.Location.Dependency.Package.Name == want.Package && finding.Location.Dependency.Version == want.Version
}

func validateGitLabFindingReceipt(uuid string, observed GitLabContainerFinding) error {
	if uuid == "" || len(uuid) > 128 {
		return errGitLabFindingUUID
	}

	for _, value := range []string{observed.CVE, observed.Severity, observed.Scanner, observed.Image, observed.OS, observed.Package, observed.Version} {
		if len(value) > 4096 {
			return errGitLabFindingField
		}
	}

	return nil
}
