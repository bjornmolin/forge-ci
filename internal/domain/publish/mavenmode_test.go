// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package publish_test

import (
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/publish"
	"github.com/stretchr/testify/require"
)

func TestPublish_MavenReactorPublicationPolicy(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, body, expected string
		snapshot, valid      bool
	}{
		{"release", `<project><version>1.2.3</version></project>`, "1.2.3", false, true},
		{"beta release", `<project><version>1.2.3-beta.2</version></project>`, "1.2.3-beta.2", false, true},
		{"snapshot cannot use immutable gate", `<project><version>1.2.3-SNAPSHOT</version></project>`, "1.2.3-SNAPSHOT", false, false},
		{"wrong authorized version", `<project><version>1.2.4</version></project>`, "1.2.3", false, false},
		{"snapshot", `<project><version>1.2.3-SNAPSHOT</version></project>`, "", true, true},
		{"stable cannot use snapshot gate", `<project><version>1.2.3</version></project>`, "", true, false},
		{"prerelease cannot use snapshot gate", `<project><version>1.2.3-rc.1</version></project>`, "", true, false},
		{"all modules snapshots", `<projects><project><version>1.2.3-SNAPSHOT</version></project><project><version>2.0.0-SNAPSHOT</version></project></projects>`, "", true, true},
		{"late stable module", `<projects><project><version>1.2.3-SNAPSHOT</version></project><project><version>1.2.3</version></project></projects>`, "", true, false},
		{"missing version", `<project/>`, "", true, false},
		{"no projects", `<projects/>`, "", true, false},
		{"not a model", `<settings/>`, "", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := publish.ValidateMavenReactorVersions([]byte(test.body), test.snapshot, test.expected)
			if test.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestSnapshot_CanExplicitlyRequireCentralMetadata(t *testing.T) {
	t.Parallel()

	body := []byte(`<project><groupId>org.example</groupId><artifactId>fixture</artifactId><version>1.2.3-SNAPSHOT</version><packaging>pom</packaging></project>`)
	_, err := publish.ParseMavenSnapshot(body, "", false)
	require.NoError(t, err)
	_, err = publish.ParseMavenSnapshot(body, "", true)
	require.ErrorContains(t, err, "metadata")
}

// Every project of the reactor is named by its own coordinates, the parent's
// in a single project's POM never.
func TestPublish_MavenReactorCoordinates(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, body string
		want       []string
	}{
		{"one project", `<project><parent><groupId>org.parent</groupId><artifactId>parent</artifactId></parent><groupId>org.example</groupId><artifactId>app</artifactId><version>1.2.3</version></project>`, []string{"org.example:app"}},
		{"reactor", `<projects><project><groupId>org.example</groupId><artifactId>parent</artifactId></project><project><groupId>org.example.lib</groupId><artifactId>lib</artifactId></project></projects>`, []string{"org.example:parent", "org.example.lib:lib"}},
		{"no groupId", `<project><artifactId>app</artifactId></project>`, nil},
		{"no projects", `<projects/>`, nil},
		{"not a model", `<settings/>`, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := publish.MavenReactorCoordinates([]byte(test.body))
			if test.want == nil {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			require.Equal(t, test.want, got)
		})
	}
}
