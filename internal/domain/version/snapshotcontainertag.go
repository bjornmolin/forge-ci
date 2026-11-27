// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package version

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
)

const (
	maxContainerTagLength = 128
	branchHashBytes       = 8
	// A hyphen followed by two hexadecimal characters per hash byte.
	branchHashSuffixLength = len("-") + 2*branchHashBytes
	minBranchTokenLength   = 1
)

var (
	errSnapshotTagInputs  = errors.New("snapshot container tag requires a usable branch and abbreviated commit")
	errSnapshotTagTooLong = errors.New("snapshot container tag base is too long")
)

// ComposeSnapshotContainerTag uses a postfix so registry retention can recognize
// snapshots. Every branch token carries its logical branch hash, including
// literal names resembling generated tokens. Reserve room for native arch tags.
func ComposeSnapshotContainerTag(base, branch, shortSHA string) (string, error) {
	if base == "" {
		base = SnapshotVersionDefaultBase
	}

	token := SanitizePathToken(branch)
	if token == "" || len(shortSHA) < SnapshotShortSHALen || strings.Trim(shortSHA, "0123456789abcdef") != "" {
		return "", errSnapshotTagInputs
	}

	budget := maxContainerTagLength - len(base) - len(shortSHA) - len("---snapshot-arm64")
	if budget < branchHashSuffixLength+minBranchTokenLength {
		return "", errSnapshotTagTooLong
	}

	sum := sha256.Sum256([]byte(branch))

	if len(token) > budget-branchHashSuffixLength {
		token = token[:budget-branchHashSuffixLength]
	}

	token = strings.TrimRight(token, "-.") + fmt.Sprintf("-%x", sum[:branchHashBytes])

	return fmt.Sprintf("%s-%s-%s-snapshot", base, token, shortSHA), nil
}
