// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

// SignerImageBuildToolRequest is the buildah-level request for one
// architecture build of a two-phase multi-arch image.
type SignerImageBuildToolRequest struct {
	AuthFile      string
	CacheRepo     string // read-only layer cache; publication builds never export it
	Platform      string
	SourceURL     string
	Revision      string
	LocalImage    string
	Containerfile string
	Context       string
	Title         string   // org.opencontainers.image.title label; empty omits the label
	Target        string   // multi-stage target stage; empty builds the final stage
	BuildArgs     []string // KEY=VALUE build arguments
	Labels        []string // key=value labels beside the source, revision and title
	Secrets       []string // id=NAME,src=PATH secret mounts for the build's RUN steps alone
}
