// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package buildah

func registryAuthEnv(authFile string) []string {
	if authFile == "" {
		return nil
	}

	return []string{"REGISTRY_AUTH_FILE=" + authFile}
}
