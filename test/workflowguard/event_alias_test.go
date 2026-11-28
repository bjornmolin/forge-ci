// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestEventGuardAliasesPreservePrivilegeClassification(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"${{ inputs['canonical-delivery-json'] }}", false},
		{"${{ secrets.REGISTRY_PASSWORD }}", true},
		{"${{ github.token }}", true},
	} {
		var node yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte("original: &value "+strconv.Quote(tc.value)+"\ncopy: *value\n"), &node))
		mapping := node.Content[0]
		require.Equal(t, tc.want, privilegedValue(*mapping.Content[1], true))
		require.Equal(t, tc.want, privilegedValue(*mapping.Content[3], true))
	}
}
