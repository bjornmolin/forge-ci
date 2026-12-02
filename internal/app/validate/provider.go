// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package validate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/diggsweden/forge-ci/internal/clicolor"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/internal/secrettext"
)

// TokenInput drives `validate auth token`. Forge-specific labels and
// token-format advice come from the provider itself (Describer /
// TokenAdviser), not from a platform field here.
type TokenInput struct {
	Token      string
	Repository string
}

// Token validates a release-bot token. Forge-specific behaviour is
// delegated to the provider: labels and setup guidance come from its
// Describer; token-format advice (e.g. GitHub classic-PAT refusal)
// comes from its optional TokenAdviser. Validity is confirmed by the
// provider's ValidateToken probe.
func Token(ctx context.Context, prov provider.TokenValidator, out io.Writer, in TokenInput) error {
	info := describe(prov)

	if strings.TrimSpace(in.Token) == "" {
		return fmt.Errorf(
			"no %s token provided\n%s: %w",
			info.DisplayName,
			tokenSetupGuidance(info),
			errs.ErrPermissionDenied)
	}

	if strings.TrimSpace(in.Repository) == "" {
		return fmt.Errorf("no repository provided\nusage: validate auth token <token> <repository>: %w", errs.ErrUsage)
	}

	if adviser, ok := prov.(provider.TokenAdviser); ok {
		advice, reject := adviser.AdviseToken(in.Token)

		advice = secrettext.Redact(advice, in.Token)
		if reject {
			return fmt.Errorf("%s: %w", advice, errs.ErrPermissionDenied)
		}

		if advice != "" {
			_, _ = fmt.Fprintf(out, "%s\n", advice)
		}
	}

	repository := secrettext.Redact(in.Repository, in.Token)

	if err := prov.ValidateToken(ctx, in.Token, in.Repository); err != nil {
		err = secrettext.RedactError(err, in.Token)
		if errors.Is(err, errs.ErrPermissionDenied) {
			return fmt.Errorf("validate token: the %s token was rejected or cannot read %s: %w\n%s", info.DisplayName, repository, err, tokenSetupGuidance(info))
		}

		return fmt.Errorf("validate token: %w", err)
	}

	_, _ = fmt.Fprintf(out, "%s %s token validated for %s\n", clicolor.Check(out), info.DisplayName, repository)

	return nil
}

// describe returns the provider's self-description, falling back to a
// generic label when the dependency does not implement Describer (every
// real adapter does).
func describe(prov provider.TokenValidator) provider.Info {
	if d, ok := prov.(provider.Describer); ok {
		return d.Describe()
	}

	return provider.Info{
		DisplayName: "the configured",
		ScopesHint:  "Provide a token with the appropriate permissions.",
	}
}

// tokenSetupGuidance renders the human guidance line from a provider's
// self-description: the scopes hint, plus a "create one at" pointer when
// the provider exposes a setup URL.
func tokenSetupGuidance(info provider.Info) string {
	if info.SetupURL == "" {
		return info.ScopesHint
	}

	return info.ScopesHint + "\nCreate one at: " + info.SetupURL
}

// BotPermissionsInput drives the bot-permissions check of `validate prerequisites`.
type BotPermissionsInput struct {
	Repository string
}

// BotPermissions runs the three-probe check and renders the canonical
// w sequence. RepoAccessible=false is fatal; UserAccessible=false
// is also fatal; so is a forge that says the bot may not push.
// BranchesAccessible=false produces a warn-only block.
func BotPermissions(ctx context.Context, prov provider.TokenValidator, out io.Writer, in BotPermissionsInput) error {
	if strings.TrimSpace(in.Repository) == "" {
		return fmt.Errorf("bot permissions: a repository is required: %w", errs.ErrUsage)
	}

	_, _ = fmt.Fprintf(out, "Validating bot token permissions...\n")

	bp, err := prov.ValidateBotPermissions(ctx, in.Repository)
	if err != nil {
		return fmt.Errorf("probe bot permissions: %w", err)
	}

	if !bp.UserAccessible {
		return fmt.Errorf("RELEASE_TOKEN is invalid or expired: %w", errs.ErrPermissionDenied)
	}

	if !bp.RepoAccessible {
		return fmt.Errorf("bot token cannot access this repository\nplease ensure the bot has appropriate repository access: %w", errs.ErrPermissionDenied)
	}

	// The release pushes its commit and tag much later; a bot that can only
	// read would fail there, after the build and test gates have run.
	if bp.Push == provider.PushDenied {
		return fmt.Errorf("bot token can read this repository but not push to it\n"+
			"give the release bot write access to %s (and, if a rule protects the release branch or tags, let it bypass that rule): %w",
			in.Repository, errs.ErrPermissionDenied)
	}

	if bp.Push == provider.PushAllowed {
		_, _ = fmt.Fprintf(out, "%s Bot token can push to the repository\n", clicolor.Check(out))
	}

	if !bp.BranchesAccessible {
		_, _ = fmt.Fprintf(out, "⚠️  Bot token may have limited permissions\n")
		_, _ = fmt.Fprintf(out, "Ensure the bot has sufficient permissions to:\n")
		_, _ = fmt.Fprintf(out, "  - Push commits to branches\n")
		_, _ = fmt.Fprintf(out, "  - Create and move tags\n")
		_, _ = fmt.Fprintf(out, "  - Bypass branch protection (if enabled)\n")
	}

	_, _ = fmt.Fprintf(out, "%s Bot token is valid and has repository access\n", clicolor.Check(out))

	return nil
}

// Release authorisation lives at the tag-signature layer: see
// validate.tags.go::TagSignature + checkGPGSignerAllowlist +
// checkSSHSignerAllowlist. The committed allowlist files are
// .forge-ci/allowed_signers (SSH) and
// .forge-ci/allowed_gpg_keys.asc (GPG); contract documented in
// docs/verification.md.
