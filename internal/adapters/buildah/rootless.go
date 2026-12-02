// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package buildah

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/jobuser"
	"github.com/diggsweden/forge-ci/internal/safeexec"
)

// The files rootless Buildah reads the job's subordinate ID ranges from.
const (
	subUIDFile = "/etc/subuid"
	subGIDFile = "/etc/subgid"
)

// RootlessHost reports what the job's process offers rootless Buildah. Root
// needs nothing of it, so for root nothing is looked up. A probe that cannot
// run at all is an error: it gives no answer either way.
func (a *Adapter) RootlessHost(ctx context.Context) (container.RootlessHost, error) {
	host := container.RootlessHost{EUID: os.Geteuid()}
	if host.EUID == 0 {
		return host, nil
	}

	account := jobuser.Current(ctx)
	if !account.Listed {
		return host, nil
	}

	host.Account = account.Name

	var err error
	if host.SubordinateIDs, err = hasSubordinateRanges(ctx, account); err != nil {
		return host, err
	}

	if host.UserNamespaces, err = userNamespacesPermitted(ctx); err != nil {
		return host, err
	}

	return host, nil
}

// hasSubordinateRanges reports whether account has both a UID and a GID
// range, as Buildah finds them: through libsubid's getsubids where the job
// has it, which also reads ranges a directory service serves (subid: in
// nsswitch.conf), else in the two files.
func hasSubordinateRanges(ctx context.Context, account jobuser.Account) (bool, error) {
	getsubids, err := exec.LookPath("getsubids")
	if err != nil {
		return hasSubordinateRange(subUIDFile, account) && hasSubordinateRange(subGIDFile, account), nil
	}

	uids, err := getsubidsRange(ctx, getsubids, account.Name)
	if err != nil || !uids {
		return false, err
	}

	return getsubidsRange(ctx, getsubids, "-g", account.Name)
}

// getsubidsRange reports whether getsubids lists a non-empty range for the
// user its arguments name; its lines read "0: user start count". getsubids
// exits with a failure for a user without ranges, which is its answer; one
// that does not run is an error.
func getsubidsRange(ctx context.Context, getsubids string, args ...string) (bool, error) {
	cmd := safeexec.Command(ctx, getsubids, args...)
	// It reads the account databases, not the job's environment, which may
	// hold the release's credentials; C keeps its lines parseable.
	cmd.Env = []string{"LC_ALL=C"}

	out, err := cmd.Output()
	if err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); ok {
			return false, nil
		}

		return false, safeexec.WrapError(err, getsubids, "")
	}

	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) != 4 {
			continue
		}

		if count, err := strconv.ParseUint(fields[3], 10, 32); err == nil && count > 0 {
			return true, nil
		}
	}

	return false, nil
}

// hasSubordinateRange reports whether file grants account a non-empty range,
// by name or by UID, as shadow-utils' name:start:count lines do.
func hasSubordinateRange(file string, account jobuser.Account) bool {
	body, err := os.Open(file) //nolint:gosec // G304: one of the two fixed subordinate ID files, or a test's.
	if err != nil {
		return false
	}

	defer func() { _ = body.Close() }()

	uid := strconv.Itoa(account.UID)

	lines := bufio.NewScanner(body)
	for lines.Scan() {
		fields := strings.Split(strings.TrimSpace(lines.Text()), ":")
		if len(fields) != 3 || (fields[0] != account.Name && fields[0] != uid) {
			continue
		}

		if count, err := strconv.ParseUint(fields[2], 10, 32); err == nil && count > 0 {
			return true
		}
	}

	return false
}
