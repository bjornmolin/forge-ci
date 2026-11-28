// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/cosign"
	"github.com/diggsweden/forge-ci/internal/adapters/openpgp"
	appenforcement "github.com/diggsweden/forge-ci/internal/app/enforcement"
	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/cli/cmdmeta"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/cli/planfile"
	"github.com/diggsweden/forge-ci/internal/cli/secret"
	"github.com/diggsweden/forge-ci/internal/cli/signflags"
	"github.com/diggsweden/forge-ci/internal/docslink"
	domainbuild "github.com/diggsweden/forge-ci/internal/domain/build"
	"github.com/diggsweden/forge-ci/internal/domain/enforcement"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/diggsweden/forge-ci/internal/safeexec"
)

// debugSwapWarning is the Warning annotation text emitted when the
// --debug-allow-swap flag bypasses the swap policy. The exact tokens
// "--debug-allow-swap" and "swap" are pinned by the integration test.
func debugSwapWarning() string {
	return "swap policy bypassed via --debug-allow-swap — decrypted key material may be paged to disk. DO NOT USE FOR PRODUCTION RELEASES; see " + docslink.URL("verification.md#swap-policy") + "."
}

// reportedSwapWarning is the Warning when the administrator policy reports
// usable swap instead of refusing it.
func reportedSwapWarning() string {
	return "swap is enabled on this runner and enforce-swap-protection is false — signing proceeds, and decrypted key material may be paged to the runner's disk. Set enforce-swap-protection to true to refuse; see " + docslink.URL("verification.md#swap-policy") + "."
}

// undeterminedSwapNotice is emitted when swap state cannot be read, so the
// skip is in the log rather than inferred from its absence. Deliberately a
// Notice, not a Warning: on a restricted container or a non-Linux runner the
// indeterminacy is structural and there is nothing for the operator to fix.
func undeterminedSwapNotice() string {
	return "swap state could not be determined (/proc/swaps unreadable) — the swap policy did not run; signing proceeded with only the process hardening (RLIMIT_CORE, PR_SET_DUMPABLE), which does not keep memory out of swap. See " + docslink.URL("verification.md#swap-policy") + "."
}

// A Notice like the undetermined case: the black-box suite sets the override on
// purpose, but the pass is not the kernel's answer and the log has to say so.
func overriddenSwapNotice() string {
	return "swap state was read from $FORGE_CI_PROC_SWAPS, not /proc/swaps — no active swap area was reported there, so the swap policy passed on an injected answer. See " + docslink.URL("verification.md#swap-policy") + "."
}

// A Notice, not silence: the host has swap, and the pass rests on the job's
// cgroup forbidding its use, which the operator should be able to see.
func cgroupSwapNotice(cgroup string) string {
	return "swap is active on the host, but " + cgroup + "/memory.swap.max is 0, so this process's memory cannot be swapped out; the swap policy passed on the cgroup limit. See " + docslink.URL("verification.md#swap-policy") + "."
}

// debugAllowSwapFlag is the operator's opt-out from the swap-refusal
// policy. Flag-only, so the override must reappear in argv each
// invocation rather than being set once in the environment.
func debugAllowSwapFlag() cli.Flag {
	return &cli.BoolFlag{
		Name:  "debug-allow-swap",
		Usage: "DEBUG ONLY — bypass the swap-refusal policy when /proc/swaps reports an active swap area; emits a loud Warning annotation. NOT FOR PRODUCTION RELEASES; the supported fix is to disable swap on the runner, or for the job container (memory-swap equal to memory). See " + docslink.URL("verification.md#swap-policy") + ".",
	}
}

// requireNoSwapWithWarning wraps the policy gate and narrates the outcome, so
// every way of proceeding past the swap policy is visible in the CI log except
// the one that needs no explanation.
//
// Both bypasses are surfaced, at the severity that fits how they arose. The
// --debug-allow-swap waiver is a Warning: the operator chose it and it is not
// for production. An unreadable /proc/swaps is a Notice: it is not a
// misconfiguration and there may be nothing to fix, but the policy did not run
// and the operator did not ask for that — previously it passed in complete
// silence, which is the wrong way round, since the person least likely to know
// the check was skipped is the one who never chose to skip it.
func requireNoSwapWithWarning(ctx context.Context, cmd *cli.Command, errOut io.Writer) error {
	state, cgroup, err := safeexec.RequireNoSwap(cmd.Bool("debug-allow-swap"))
	if err != nil {
		policy, policyErr := appenforcement.Resolve(ctx)
		if policyErr != nil {
			return policyErr
		}

		if gateErr := appenforcement.FindingsFor(errOut, policy, enforcement.SwapProtection, 1); gateErr != nil {
			return fmt.Errorf("%w\n\n%s", err, "enforce-swap-protection is true; false reports this and signs.")
		}

		deps.Annotator(cmd).Warningf("%s", reportedSwapWarning())

		return nil
	}

	switch state {
	case safeexec.SwapBypassed:
		deps.Annotator(cmd).Warningf("%s", debugSwapWarning())
	case safeexec.SwapUndetermined:
		deps.Annotator(cmd).Noticef("%s", undeterminedSwapNotice())
	case safeexec.SwapOverridden:
		deps.Annotator(cmd).Noticef("%s", overriddenSwapNotice())
	case safeexec.SwapCgroupDisabled:
		deps.Annotator(cmd).Noticef("%s", cgroupSwapNotice(cgroup))
	case safeexec.SwapAbsent:
	}

	return nil
}

// signSources builds a flag source chain that resolves from the
// $FORGE_CI_PLAN scope first when the calling verb is plan-scoped.
// An empty planScope keeps the plain env chain (`release sbom-bundle` is
// not plan-wired); with no env names either, the chain is empty.
func signSources(planScope, key string, envNames ...string) cli.ValueSourceChain {
	if planScope == "" {
		return cli.EnvVars(envNames...)
	}

	return planfile.Vars(planScope, key, envNames...)
}

// signMethodFlags returns the per-invocation signing-method flag set
// shared by `release sign` and `release sbom-bundle --sign`. Three
// methods exist (see docs/verification.md#signing-methods):
//
//   - gpg (default): long-lived OpenPGP key from --private-key-file or
//     $GPG_PRIVATE_KEY
//   - sigstore: keyless cosign + OIDC via the runner
//   - kms: cosign + explicit key reference (KMS URI / PKCS#11 / local key)
//
// A non-empty planScope additionally resolves every flag from that
// $FORGE_CI_PLAN scope (flag > plan > env > default).
func signMethodFlags(planScope string) []cli.Flag {
	flags := []cli.Flag{
		&cli.StringFlag{
			Name:    "method",
			Sources: signSources(planScope, "method", "SIGN_METHOD"),
			Value:   string(domainrelease.DefaultSignMethod),
			Usage:   "signing backend: gpg (default; key from --private-key-file or $GPG_PRIVATE_KEY), sigstore (keyless cosign + OIDC), or kms (cosign + --key)",
		},
		&cli.StringFlag{
			Name:    flagKey,
			Sources: signSources(planScope, flagKey, "SIGN_KEY"),
			Usage:   "cosign --key reference for --method=kms: KMS URI (awskms:///alias/X, hashivault://transit/keys/X, gcpkms://..., azurekms://...), PKCS#11 URI, or local key-file path. Forbidden for --method=gpg/sigstore.",
		},
		&cli.StringFlag{
			Name:    flagOIDCIssuer,
			Sources: signSources(planScope, flagOIDCIssuer, "SIGN_OIDC_ISSUER"),
			Usage:   "OIDC issuer URL for --method=sigstore (default: auto-detected — GitHub Actions / GitLab CI / $CI_SERVER_URL). Forbidden for --method=gpg/kms.",
		},
		&cli.StringFlag{
			Name:    "source-date-epoch",
			Sources: signSources(planScope, "source-date-epoch", "SOURCE_DATE_EPOCH"),
			Usage:   "Unix timestamp used for deterministic OpenPGP signatures; requires a v4 RSA or EdDSA key",
		},
	}

	// Declared in signflags, read back through signflags.ReadEndpoints. This
	// verb also offers gpg, so it cannot take signflags.Cosign whole.
	flags = append(flags, signflags.SigstoreEndpoints(signflags.EndpointOpts{
		PlanScope:    planScope,
		ForbiddenFor: "--method=gpg/kms",
	})...)

	return append(flags,
		&cli.StringFlag{
			Name:    flagPrivateKeyFile,
			Sources: signSources(planScope, flagPrivateKeyFile),
			Usage:   "path to the armored GPG private key for --method=gpg (\"-\" for stdin; defaults to $GPG_PRIVATE_KEY). Lets the key be passed via file/stdin instead of the environment. Forbidden for --method=sigstore/kms.",
		},
		&cli.StringFlag{
			Name:    flagPassphraseFile,
			Sources: signSources(planScope, flagPassphraseFile),
			Usage:   "path to the GPG passphrase for --method=gpg (\"-\" for stdin; defaults to $GPG_PASSPHRASE). Forbidden for --method=sigstore/kms.",
		},
		&cli.StringFlag{
			Name:    flagFingerprint,
			Sources: signSources(planScope, flagFingerprint),
			Usage:   "primary-key fingerprint the GPG key must have for --method=gpg, 40 uppercase hex digits; a key with another is refused before anything is signed. Forbidden for --method=sigstore/kms.",
		},
	)
}

// buildSigner constructs a release.Signer for the chosen method.
// GPG: in-process openpgp.Signer from $GPG_PRIVATE_KEY (armor never
// lands on disk; passphrase never reaches argv). Sigstore/KMS: cosign
// subprocess wrapper with method-specific argv.
//
// NewCosignSigner captures method, keyref and issuer once, so a
// multi-artifact loop signs with the same configuration throughout.
func buildSigner(ctx context.Context, cmd *cli.Command, errOut io.Writer) (apprelease.Signer, error) {
	method, err := domainrelease.ParseSignMethod(cmd.String("method"))
	if err != nil {
		return nil, err
	}

	keyRef := cmd.String(flagKey)
	oidcIssuer := cmd.String(flagOIDCIssuer)
	keyFile := cmd.String(flagPrivateKeyFile)
	passFile := cmd.String(flagPassphraseFile)

	if err := validateSignFlags(method, keyRef, oidcIssuer, keyFile, passFile, cmd.String(flagFingerprint)); err != nil {
		return nil, err
	}

	switch method {
	case domainrelease.SignMethodGPG:
		return buildGPGSigner(ctx, cmd, errOut)
	case domainrelease.SignMethodSigstore:
		if apprelease.KeylessNeedsIssuer(oidcIssuer, deps.CapabilitiesForDetected(cmd).PublicFulcioTrusted) {
			deps.Annotator(cmd).Warningf(
				"keyless (sigstore) signing has no OIDC issuer on %s — cosign may fail; "+
					"use --method=gpg or --method=kms, or pass --oidc-issuer explicitly",
				deps.DescriberForDetected(cmd).Describe().DisplayName)
		}

		return buildSigstoreSigner(method, oidcIssuer, signflags.ReadEndpoints(cmd), errOut)
	case domainrelease.SignMethodKMS:
		return buildKMSSigner(method, keyRef, errOut)
	default:
		// Unreachable: ParseSignMethod rejects anything else.
		return nil, fmt.Errorf("sign: method %q unsupported: %w", method, errs.ErrInvalidConfig)
	}
}

// buildGPGSigner resolves the GPG private key and passphrase and builds
// the in-process openpgp signer. Each is read from its --*-file flag
// ("-" for stdin) when given, otherwise from $GPG_PRIVATE_KEY /
// $GPG_PASSPHRASE, keeping the key out of the environment (clig.dev
// §Environment variables: prefer credential files/stdin for secrets).
// Same input contract as `release gpg import`.
//
// GPG is the only method with decrypted key material in this process:
// sigstore uses an ephemeral key in cosign and KMS leaves the key with the
// provider. So the swap policy runs after the flags are checked and before
// the key is read; enforced, a runner with swap never has the key in memory.
func buildGPGSigner(ctx context.Context, cmd *cli.Command, errOut io.Writer) (apprelease.Signer, error) {
	if err := gpgSingleStdin(cmd); err != nil {
		return nil, err
	}

	if err := requireNoSwapWithWarning(ctx, cmd, errOut); err != nil {
		return nil, err
	}

	privateKey, err := secret.Resolve(cmd.String(flagPrivateKeyFile), "GPG_PRIVATE_KEY")
	if err != nil {
		return nil, err
	}

	if privateKey == "" {
		return nil, errs.CredentialRequired(errs.Credential{What: credentialGPGPrivateKey, Flag: flagPrivateKeyFile, Env: "GPG_PRIVATE_KEY"})
	}

	passphrase, err := secret.Resolve(cmd.String(flagPassphraseFile), "GPG_PASSPHRASE")
	if err != nil {
		return nil, err
	}

	createdAt, err := signingCreationTime(cmd.String("source-date-epoch"))
	if err != nil {
		return nil, err
	}

	signer, err := openpgp.NewSignerFromArmorAt([]byte(privateKey), passphrase, createdAt)
	if err != nil {
		return nil, err
	}

	// The pin binds the key a secret holds to the fingerprint the caller
	// reviewed, as `release gpg sign-packages --fingerprint` does.
	if want := cmd.String(flagFingerprint); want != "" && signer.Fingerprint() != want {
		return nil, fmt.Errorf("sign: the GPG key's fingerprint is %s, not the pinned --%s %s: %w", signer.Fingerprint(), flagFingerprint, want, errs.ErrValidation)
	}

	return signer, nil
}

func signingCreationTime(raw string) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, nil
	}

	return domainbuild.ParseSourceDateEpoch(strings.TrimSpace(raw))
}

// buildSigstoreSigner constructs a cosign-keyless signer. Only an issuer the
// operator named is passed on: naming any service makes the adapter write a
// signing config, which replaces cosign's own, TUF-distributed one wholesale.
// With none named, cosign signs against its public defaults and finds the
// runner's token itself.
func buildSigstoreSigner(method domainrelease.SignMethod, oidcIssuer string, endpoints signflags.Endpoints, errOut io.Writer) (apprelease.Signer, error) {
	signer, err := apprelease.NewCosignSigner(cosign.New(), apprelease.CosignSignerInput{
		Method:          method,
		OIDCIssuer:      oidcIssuer,
		FulcioURL:       endpoints.FulcioURL,
		RekorURL:        endpoints.RekorURL,
		TrustedRootPath: endpoints.TrustedRootPath,
	}, errOut)
	if err != nil {
		return nil, err
	}

	return signer, nil
}

// buildKMSSigner constructs a cosign-KMS signer against keyRef.
func buildKMSSigner(method domainrelease.SignMethod, keyRef string, errOut io.Writer) (apprelease.Signer, error) {
	signer, err := apprelease.NewCosignSigner(cosign.ForKeyRef(keyRef), apprelease.CosignSignerInput{
		Method: method,
		KeyRef: keyRef,
	}, errOut)
	if err != nil {
		return nil, err
	}

	return signer, nil
}

// signFlagRule is one cell of the sign-method flag matrix: a flag the
// method requires or forbids, plus the hint that tells the operator why.
// An empty why prints nothing.
type signFlagRule struct {
	flag string
	why  string
}

// whyGPGOnly is the hint on every rule that exists because the GPG key
// inputs have no meaning for the cosign-backed methods.
const whyGPGOnly = "GPG only"

// signFlagRules is the per-method flag contract as data rather than as
// branches: each method names the flags it requires and the flags it
// refuses. A method absent from the map constrains nothing.
func signFlagRules() map[domainrelease.SignMethod]struct {
	require []signFlagRule
	forbid  []signFlagRule
} {
	return map[domainrelease.SignMethod]struct {
		require []signFlagRule
		forbid  []signFlagRule
	}{
		domainrelease.SignMethodGPG: {
			forbid: []signFlagRule{
				{flag: flagKey},
				{flag: flagOIDCIssuer},
			},
		},
		domainrelease.SignMethodSigstore: {
			forbid: []signFlagRule{
				{flag: flagKey, why: "keyless OIDC has no key"},
				{flag: flagPrivateKeyFile, why: whyGPGOnly},
				{flag: flagPassphraseFile, why: whyGPGOnly},
				{flag: flagFingerprint, why: whyGPGOnly},
			},
		},
		domainrelease.SignMethodKMS: {
			require: []signFlagRule{
				{flag: flagKey, why: "e.g. hashivault://transit/keys/release"},
			},
			forbid: []signFlagRule{
				{flag: flagOIDCIssuer},
				{flag: flagPrivateKeyFile, why: whyGPGOnly},
				{flag: flagPassphraseFile, why: whyGPGOnly},
				{flag: flagFingerprint, why: whyGPGOnly},
			},
		},
	}
}

// parenthesise renders a rule's hint as " (why)", or "" when there is none.
func parenthesise(why string) string {
	if why == "" {
		return ""
	}

	return " (" + why + ")"
}

// validateSignFlags checks the per-method invariants on --key,
// --oidc-issuer, and the GPG --private-key-file/--passphrase-file/
// --fingerprint inputs against signFlagRules(). Illegal combinations are
// rejected before signing starts, rather than surfacing later as a
// cosign-argv error.
func validateSignFlags(method domainrelease.SignMethod, keyRef, oidcIssuer, keyFile, passFile, fingerprint string) error {
	given := map[string]string{
		flagKey:            keyRef,
		flagOIDCIssuer:     oidcIssuer,
		flagPrivateKeyFile: keyFile,
		flagPassphraseFile: passFile,
		flagFingerprint:    fingerprint,
	}

	rules := signFlagRules()[method]

	for _, rule := range rules.require {
		if given[rule.flag] == "" {
			return fmt.Errorf("sign: --%s is required for --method=%s%s: %w",
				rule.flag, method, parenthesise(rule.why), errs.ErrInvalidConfig)
		}
	}

	for _, rule := range rules.forbid {
		if value := given[rule.flag]; value != "" {
			return fmt.Errorf("sign: --%s is forbidden for --method=%s%s (got %q): %w",
				rule.flag, method, parenthesise(rule.why), value, errs.ErrInvalidConfig)
		}
	}

	return nil
}

// planScopeSign is the plan-file scope of `release sign` in
// $FORGE_CI_PLAN (flag > plan > env > default).
const planScopeSign = "release sign"

func signCmd() *cli.Command {
	flags := append([]cli.Flag{
		&cli.StringFlag{Name: flagChecksumsFile, Sources: planfile.Vars(planScopeSign, flagChecksumsFile, "CHECKSUMS_FILE"), Usage: "SHA256 manifest to sign (default: checksums.sha256)"},
		&cli.BoolFlag{Name: "no-checksums-file", Sources: planfile.Vars(planScopeSign, "no-checksums-file"), Usage: "do not sign the default or configured checksums file"},
		&cli.BoolFlag{Name: flagChecksumsFromManifest, Sources: planfile.Vars(planScopeSign, flagChecksumsFromManifest), Usage: "use and validate the single checksums file from --manifest before signing it; conflicts with a named --checksums-file and with --no-checksums-file"},
		&cli.StringFlag{Name: flagAssembly, Sources: planfile.Vars(planScopeSign, flagAssembly, "RELEASE_ASSEMBLY"), Usage: "release assembly manifest to sign exactly"},
		// Removed: they signed every file of a directory or a glob and wrote
		// each signature to the working directory under the file's base
		// name, so of two files with one name the second went unsigned.
		// Hidden and refused, from a plan or the environment too, so a
		// caller that still asks for them stops instead of releasing
		// unsigned files.
		&cli.StringFlag{Name: flagReleaseArtifactsDir, Hidden: true, Sources: planfile.Vars(planScopeSign, flagReleaseArtifactsDir, "RELEASE_ARTIFACTS_DIR")},
		&cli.StringFlag{Name: flagAttachArtifacts, Hidden: true, Sources: planfile.Vars(planScopeSign, flagAttachArtifacts, "ATTACH_ARTIFACTS")},
		&cli.StringSliceFlag{Name: "file", Sources: planfile.Vars(planScopeSign, "file"), Usage: "exact file to sign in place (repeatable; sidecar stays next to the file)"},
		&cli.StringFlag{Name: flagManifest, Value: apprelease.DefaultReleaseFilesManifest, Sources: planfile.Vars(planScopeSign, flagManifest, "RELEASE_FILES_MANIFEST"), Usage: "release file manifest used by --manifest-section, --checksums-from-manifest and --files-from-manifest; a manifest named here must exist"},
		&cli.StringFlag{Name: flagDistDir, Value: defaultDistDir, Sources: planfile.Vars(planScopeSign, flagDistDir), Usage: "dist directory used with --manifest"},
		&cli.StringSliceFlag{Name: "manifest-section", Sources: planfile.Vars(planScopeSign, "manifest-section"), Usage: "release file manifest section to sign exactly (repeatable): assets, checksums, sboms, evidence, provenance"},
		&cli.BoolFlag{Name: "files-from-manifest", Sources: planfile.Vars(planScopeSign, "files-from-manifest"), Usage: "sign every release file the checksums file of --manifest lists, the SBOM bundle among them, each next to the file; a distro package that already has its .sig is left with that signature"},
		debugAllowSwapFlag(),
	}, signMethodFlags(planScopeSign)...)

	return &cli.Command{
		Name:  "sign",
		Usage: "detach-sign checksums.sha256 and the release files named by --file, the manifest or the assembly, each signature beside its file. Method selectable via --method: gpg (default; .asc sidecar), sigstore (keyless cosign; .bundle sidecar), or kms (cosign + --key; .bundle sidecar).",
		Description: `Every flag except --debug-allow-swap (deliberately argv-only) may also be
fed from the $FORGE_CI_PLAN plan file under the "release sign" scope
(flag > plan > env > default).

It signs exactly the files it is given and finds none by itself:
--release-artifacts-dir and --attach-artifacts are removed.

EXAMPLES:
   # GPG-sign the checksums and every release file the manifest lists (key from $GPG_PRIVATE_KEY)
   forge-ci release sign --method=gpg --checksums-from-manifest --files-from-manifest

   # Keyless (cosign) sign on a forge with an OIDC issuer
   forge-ci release sign --method=sigstore --checksums-file checksums.sha256

   # KMS-backed cosign signing
   forge-ci release sign --method=kms --key hashivault://transit/keys/release`,
		Flags: flags,
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := refuseRemovedSignFlags(cmd); err != nil {
				return err
			}

			// The GPG branch applies the swap policy before it reads
			// the key (buildGPGSigner).
			signer, err := buildSigner(ctx, cmd, os.Stderr)
			if err != nil {
				return err
			}

			return apprelease.SignArtifacts(ctx, signer, os.Stderr, apprelease.SignInput{
				ChecksumsFile:         cmd.String(flagChecksumsFile),
				SkipChecksumsFile:     cmd.Bool("no-checksums-file"),
				Files:                 cmd.StringSlice("file"),
				AssemblyFile:          cmd.String(flagAssembly),
				ReleaseFiles:          releaseFilesInput(cmd),
				ManifestSections:      cmd.StringSlice("manifest-section"),
				ChecksumsFromManifest: cmd.Bool(flagChecksumsFromManifest),
				FilesFromManifest:     cmd.Bool("files-from-manifest"),
			})
		},
	}
}

// refuseRemovedSignFlags stops `release sign` when a caller still asks for
// the removed directory or glob selection, on the command line, in a plan or
// through the environment, and names what to use instead.
func refuseRemovedSignFlags(cmd *cli.Command) error {
	for _, flag := range []string{flagReleaseArtifactsDir, flagAttachArtifacts} {
		if value := cmd.String(flag); value != "" {
			return fmt.Errorf("sign: --%s is removed (got %q): it signed files by base name, so a second file of the same name went unsigned; "+
				"name each file with --file, or sign the release's files with --files-from-manifest or --assembly: %w", flag, value, errs.ErrUsage)
		}
	}

	return nil
}

func downloadArtifactsCmd() *cli.Command {
	return &cli.Command{
		Name:  "download-artifacts",
		Usage: "download release artifacts from the explicit artifact-transfer plan",
		Description: cmdmeta.InCINote + `ARTIFACT_TRANSFER_PLAN_JSON comes from the release orchestrator's plan step.

EXAMPLE (as a workflow step):
   forge-ci release download-artifacts --run-id 123456 --repository org/app`,
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "isolated", Usage: "acquire into a fresh directory outside the checkout; emit acquisition-dir for assembly (runner cleans it at job end)"},
			&cli.StringFlag{Name: flagArtifactTransferPlanJSON, Sources: cli.EnvVars("ARTIFACT_TRANSFER_PLAN_JSON"), Usage: "typed transfer plan JSON listing which CI artifacts to download"},
			&cli.StringFlag{Name: "run-id", Sources: cienv.RunID(), Usage: "CI run ID artifacts are downloaded from"},
			&cli.StringFlag{Name: flagRepository, Sources: cienv.Repository(), Usage: "\"owner/repo\" the run belongs to"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(d *deps.Deps) error {
				dl, err := d.RequireRunArtifactDownloader()
				if err != nil {
					return err
				}

				in := apprelease.DownloadArtifactsInput{
					ArtifactTransferPlanJSON: cmd.String(flagArtifactTransferPlanJSON),
					RunID:                    cmd.String("run-id"),
					Repository:               cmd.String(flagRepository),
				}
				if cmd.Bool("isolated") {
					_, err := apprelease.AcquireArtifacts(ctx, dl, d.OutputSink, os.Stderr, in)

					return err
				}

				return apprelease.DownloadArtifacts(ctx, dl, os.Stderr, in)
			})
		},
	}
}

func checksumsCmd() *cli.Command {
	return &cli.Command{
		Name:  "checksums",
		Usage: "compute SHA256 over release artifacts, attached patterns, and SBOM layers",
		Description: `EXAMPLE:
   forge-ci release checksums --release-artifacts-dir dist --output checksums.sha256`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: flagOutput, Sources: cli.EnvVars("OUTPUT_FILE"),
				Usage: "manifest path (default: checksums.sha256)"},
			&cli.StringFlag{Name: flagAssembly, Sources: cli.EnvVars("RELEASE_ASSEMBLY"), Usage: "release assembly manifest to checksum exactly"},
			&cli.StringFlag{Name: flagReleaseArtifactsDir, Sources: cli.EnvVars("RELEASE_ARTIFACTS_DIR"), Usage: "directory whose files are each hashed into the manifest"},
			&cli.StringFlag{Name: flagAttachArtifacts, Sources: cli.EnvVars("ATTACH_ARTIFACTS"),
				Usage: "comma-separated globs for additional files to checksum (paths kept verbatim)"},
			&cli.StringFlag{Name: flagSBOMDir, Sources: cli.EnvVars("SBOM_DIR"), Usage: "directory of SBOM layer files to include in the manifest"},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			n, err := apprelease.Checksums(os.Stderr, apprelease.ChecksumsInput{
				OutputFile:          cmd.String(flagOutput),
				ReleaseArtifactsDir: cmd.String(flagReleaseArtifactsDir),
				AttachArtifacts:     cmd.String(flagAttachArtifacts),
				SBOMDir:             cmd.String(flagSBOMDir),
				AssemblyFile:        cmd.String(flagAssembly),
			})
			if err != nil {
				return err
			}

			if n == 0 {
				_, _ = fmt.Fprintln(os.Stderr, "No artifacts found to checksum.")
			}

			return nil
		},
	}
}

func sbomBundleCmd() *cli.Command {
	flags := append([]cli.Flag{
		&cli.StringFlag{
			Name:     flagProjectName,
			Required: true,
			Sources:  cli.EnvVars("PROJECT_NAME"),
			Usage:    "project slug used as the bundle filename prefix",
		},
		&cli.StringFlag{
			Name:     flagVersion,
			Required: true,
			Sources:  cli.EnvVars("VERSION"),
			Usage:    "release version baked into the bundle filename",
		},
		&cli.BoolFlag{
			Name:    "sign",
			Sources: cli.EnvVars("SIGN_ARTIFACTS"),
			Usage:   "additionally sign the resulting bundle using the method selected by --method",
		},
		&cli.StringFlag{
			Name:    flagSBOMDir,
			Sources: cli.EnvVars("SBOM_DIR"),
			Usage:   "directory holding the SBOM layers to bundle",
		},
		&cli.StringFlag{Name: flagAssembly, Sources: cli.EnvVars("RELEASE_ASSEMBLY"), Usage: "release assembly manifest whose SBOM inputs should be bundled"},
		debugAllowSwapFlag(),
	}, signMethodFlags("")...)

	return &cli.Command{
		Name:  "sbom-bundle",
		Usage: "bundle all SBOM layers into <project>-<version>-sboms.tar.gz; optionally sign via --sign + --method",
		Description: `EXAMPLE:
   forge-ci release sbom-bundle --project-name app --version 1.2.3 --sbom-dir sboms`,
		Flags: flags,
		Action: func(ctx context.Context, cmd *cli.Command) error {
			var signer apprelease.Signer

			if cmd.Bool("sign") {
				// The GPG branch applies the swap policy before it
				// reads the key (buildGPGSigner).
				built, err := buildSigner(ctx, cmd, os.Stderr)
				if err != nil {
					return err
				}

				signer = built
			}

			_, err := apprelease.CreateSBOMBundle(ctx, signer, apprelease.SBOMBundleInput{
				ProjectName:   cmd.String(flagProjectName),
				Version:       cmd.String(flagVersion),
				SBOMDir:       cmd.String(flagSBOMDir),
				SignArtifacts: cmd.Bool("sign"),
				AssemblyFile:  cmd.String(flagAssembly),
			}, os.Stderr)

			return err
		},
	}
}
