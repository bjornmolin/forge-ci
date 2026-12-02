// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release

// CollectReleaseAssets runs the asset collection that `release files
// manifest` performs, so tests can check its result directly.
func CollectReleaseAssets(in FilesInput) ([]FileEntry, error) {
	return collectReleaseAssetEntries(releaseFilesContext(in))
}
