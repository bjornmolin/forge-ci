// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package security

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// TrivyDB is one database a Trivy scan read, as `trivy version --format json`
// reports it: the schema version and when Aqua built that copy.
type TrivyDB struct {
	Version   int       `json:"Version"`
	UpdatedAt time.Time `json:"UpdatedAt"`
}

// String names the database copy, such as "v2, updated 2026-11-26T01:07:25Z".
func (db TrivyDB) String() string {
	return "v" + strconv.Itoa(db.Version) + ", updated " + db.UpdatedAt.UTC().Format(time.RFC3339)
}

// TrivyDatabases are the databases in Trivy's cache after a scan. Java is
// nil when the cache holds no Java database; one kept from an earlier scan is
// listed although this scan may not have consulted it.
type TrivyDatabases struct {
	Vulnerability *TrivyDB `json:"VulnerabilityDB"`
	Java          *TrivyDB `json:"JavaDB"`
}

// ParseTrivyDatabases reads the databases from `trivy version --format json`.
// The vulnerability database is required: a scan verdict that cannot name the
// database it used is not evidence.
func ParseTrivyDatabases(body []byte) (TrivyDatabases, error) {
	var dbs TrivyDatabases
	if err := json.Unmarshal(body, &dbs); err != nil {
		return TrivyDatabases{}, fmt.Errorf("parse trivy version: %w: %w", err, errs.ErrMalformedInput)
	}

	if dbs.Vulnerability == nil || dbs.Vulnerability.Version == 0 || dbs.Vulnerability.UpdatedAt.IsZero() {
		return TrivyDatabases{}, fmt.Errorf("trivy version names no vulnerability database: %w", errs.ErrMalformedInput)
	}

	return dbs, nil
}

// Lines describes each database present, one line each, for the scan log and
// report messages.
func (dbs TrivyDatabases) Lines() []string {
	var lines []string

	if dbs.Vulnerability != nil {
		lines = append(lines, "Trivy vulnerability DB "+dbs.Vulnerability.String())
	}

	if dbs.Java != nil {
		lines = append(lines, "Trivy Java DB "+dbs.Java.String())
	}

	return lines
}
