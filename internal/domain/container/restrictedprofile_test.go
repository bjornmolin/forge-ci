// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/container"
)

func TestContainerfileProfile(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, body string
		want       []string
	}{
		{name: "numeric USER, group 0 writable", body: "FROM a\nRUN mkdir /data && chgrp -R 0 /data && chmod -R g=u /data\nUSER 1000\n"},
		{name: "numeric USER with group", body: "FROM a\nUSER 65532:0\n"},
		{name: "no USER", body: "FROM a\nRUN true\n", want: []string{"1 C5 no USER"}},
		{name: "USER root", body: "FROM a\nUSER root:root\n", want: []string{"2 C1 USER root"}},
		{name: "USER 0", body: "FROM a\nUSER 0\n", want: []string{"2 C1 USER 0"}},
		{name: "named USER", body: "FROM a\nuser nonroot\n", want: []string{"2 C2 USER nonroot"}},
		{name: "the last USER of the stage counts", body: "FROM a\nUSER root\nRUN id\nUSER 1000\n"},
		{name: "a build argument is not judged", body: "FROM a\nARG UID=1000\nUSER $UID\n"},
		{
			name: "USER only in an earlier stage",
			body: "FROM a AS build\nUSER 1000\nRUN make\n\nFROM b\nCOPY --from=build /out /out\n",
			want: []string{"5 C5 no USER"},
		},
		{
			name: "an earlier stage's root and chmod are not the image's",
			body: "FROM a AS build\nUSER root\nRUN chmod 777 /x\nFROM b\nUSER 10001\n",
		},
		{name: "a comment is not an instruction", body: "FROM a\n# USER root\n# RUN chmod 777 /x\nUSER 1000\n"},
		{
			name: "world write, continued over lines",
			body: "FROM a\nRUN mkdir /x \\\n  && chmod -R 0777 /x \\\n  && chmod o+w /y; chmod a+rwx,u-x /z\nCOPY --chmod=666 f /f\nUSER 1000\n",
			want: []string{"2 C3 chmod 0777", "2 C3 chmod o+w", "2 C3 chmod a+rwx,u-x", "5 C3 --chmod=666"},
		},
		{name: "sticky and private modes", body: "FROM a\nRUN chmod 1777 /tmp/x && chmod a+wt /y && chmod 0755 /z && chmod go-w /w && chmod +w /v\nUSER 1000\n"},
		{
			name: "chown to another group",
			body: "FROM a\nRUN chown -R 1000:1000 /app\nCOPY --chown=app:app x /x\nUSER 1000\n",
			want: []string{"2 C4 chown to group 1000", "3 C4 --chown to group app"},
		},
		{name: "chown to group 0", body: "FROM a\nRUN chown -R 1000:0 /app\nCOPY --chown=1000:root x /x\nUSER 1000\n"},
		{name: "chown then chgrp 0 and chmod g=u", body: "FROM a\nRUN chown 1000:1000 /app && chgrp -R 0 /app && chmod -R g=u /app\nUSER 1000\n"},
		{name: "chown without a group", body: "FROM a\nRUN chown 1000 /app\nUSER 1000\n"},
		{name: "no FROM, no stage", body: "RUN chmod 777 /x\n"},
		{name: "a final stage built on an earlier one has its USER", body: "FROM a AS base\nUSER 1000\nFROM base AS app\nRUN true\nfrom APP\nCOPY x /x\n"},
		{name: "a stage named by index", body: "FROM a\nUSER app\nFROM 0\n", want: []string{"2 C2 USER app"}},
		{name: "a chain without USER", body: "FROM a AS base\nFROM base\n", want: []string{"2 C5 no USER"}},
		{
			name: "chmod behind sudo, and five-digit modes",
			body: "FROM a\nRUN sudo -E chmod 777 /x && chmod 00777 /y && chmod 01777 /tmp/z && chmod 00755 /w\nUSER 1000\n",
			want: []string{"2 C3 chmod 777", "2 C3 chmod 00777"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			findings := container.ContainerfileProfile(test.body)

			got := make([]string, 0, len(findings))
			for _, finding := range findings {
				got = append(got, fmt.Sprintf("%d %s %s", finding.Line, finding.Rule, finding.Token))
			}

			if strings.Join(got, "\n") != strings.Join(test.want, "\n") {
				t.Fatalf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(test.want, "\n"))
			}
		})
	}
}
