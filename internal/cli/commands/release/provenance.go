// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/cosign"
	"github.com/diggsweden/forge-ci/internal/adapters/git"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/cli/planfile"
	"github.com/diggsweden/forge-ci/internal/cli/signflags"
	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provenance"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
)

// planScopeProvenance is the plan-file scope of `release provenance` in
// $FORGE_CI_PLAN (flag > plan > env > default).
const planScopeProvenance = "release provenance"

// flagExternalParametersJSON is the generic externalParameters-extras
// flag: a JSON object merged into buildDefinition.externalParameters
// with every engine-computed key reserved.
const flagExternalParametersJSON = "external-parameters-json"

// provenanceCmd generates an in-toto/SLSA-v1.0 provenance statement from a
// checksums file, optionally signing the output with cosign sign-blob.
//
// Generic provenance uses the same runner-attested source and identity as
// `container attest`, without a forge attestation API. The forgejo-actions
// profile preserves forgejo-ci's shipped provider-derived source/builder shape.
func provenanceCmd() *cli.Command {
	return &cli.Command{
		Name:  "provenance",
		Usage: "generate an in-toto/SLSA-v1.0 provenance statement from a checksums file",
		Description: `Reads GoReleaser-format checksums and emits an in-toto Statement
(SLSA Provenance v1.0). With no method or key configured, the output is unsigned.
Use --method sigstore for keyless signing, or --method kms with --key for
key-backed signing. A key without a method also selects kms. Signing uses
cosign sign-blob and requires --output to name a file, not stdout; the signature
bundle defaults to <output>.bundle (override with --bundle).

Generic context (repository, ref, commit, builder and run) comes from the
active runner's attested environment, independently of --provider. Unknown
local identity is not inferred; generation requires a CI source and builder.
The forgejo-actions profile preserves provider-derived legacy source/builder
identity. Build timestamps come from flags or $SOURCE_DATE_EPOCH.

--ref-name and --source-sha state the source ref and commit when the job runs
on another ref than the one it attests, such as a release request that signs
the release tag. They replace the environment's values for both profiles; the
repository, the invocation and the generic builder remain the runner's own.
The forgejo-actions builder id names the workflow at the source ref, so it
follows --ref-name.
Every flag may also be fed from the $FORGE_CI_PLAN plan file under the
"release provenance" scope (flag > plan > env > default).

With --checksums-from-manifest the checksums come from the release file
manifest instead of --checksums-file: the manifest's single checksums file is
validated against the release files, as "release sign" does, before the
statement is written. A checksums file that is also named, by the flag or its
variable, is refused.

With --assembly the subjects come from the checksums file of the unsigned
release assembly, admitted as "release validate-assembly" admits it, and the
statement is written where the assembly names it, unsigned: "release sign"
signs it there with the release files. A release without files gets none.

With --image-ledger the subjects are the real immutable digests in a nonempty
release-image ledger, admitted against --image-repository and --ref-name.
This supports image-only releases without inventing a file subject. It cannot
be combined with a checksums source or --assembly. Verify the producer's
handoff digest before invoking this command; ledger admission is not producer
authentication.

--include-image-evidence additionally admits the exact publisher index bytes,
native image digests, pinned index/native inventories and ledger as subjects.
It requires --image-ledger-tag and the independent source commit; all retained
bytes are validated before output. It cannot be used with a file checkpoint,
whose already-signed subject set must instead be preserved exactly.

With --image-checkpoint and its independently retained --image-checkpoint-digest,
reuse the assembly-declared image statement in that file checkpoint byte-for-byte.
Its subjects and source must match the admitted --image-ledger and release context.
This mode neither generates nor signs a statement and needs no local timestamp
or go.sum; it preserves the file signer's original bytes and dependencies.

EXAMPLES:
   # Subjects from a named checksums file, signed keyless
   forge-ci release provenance --checksums-file checksums.sha256 --method sigstore --output provenance.json

   # Subjects from the release file manifest's validated checksums file
   forge-ci release provenance --checksums-from-manifest --manifest dist/release-files.json \
     --output dist/slsa-provenance.intoto.json --method kms --key env://COSIGN_KEY

   # The statement of a release assembly, for "release sign" to sign
   forge-ci release provenance --assembly .forge-ci/release-assembly.json --ref-name v1.2.3 --source-sha <commit>`,
		Flags: append(
			[]cli.Flag{
				&cli.StringFlag{Name: "image-ledger", Usage: "release-image ledger under --dist-dir; alternative to checksums or assembly"},
				&cli.StringFlag{Name: "image-repository", Usage: "exact image repository allowed in --image-ledger"},
				&cli.StringFlag{Name: "image-ledger-tag", Usage: "immutable publication scope when different from the original source ref (image-only provenance)"},
				&cli.BoolFlag{Name: "include-image-evidence", Usage: "include and verify exact index/native inventories and ledger subjects; requires image-ledger-tag and conflicts with image-checkpoint"},
				&cli.StringFlag{Name: "image-checkpoint", Usage: "verified file checkpoint root: reuse its assembly-declared image provenance attachment byte-for-byte instead of generating"},
				&cli.StringFlag{Name: "image-checkpoint-digest", Usage: "independently retained file checkpoint digest; required with image-checkpoint"},
				&cli.StringFlag{Name: flagChecksumsFile, Value: cliio.StdSentinel, Sources: planfile.Vars(planScopeProvenance, flagChecksumsFile, "CHECKSUMS_FILE"), Usage: "GoReleaser checksums file (\"-\" reads stdin)"},
				&cli.BoolFlag{Name: flagChecksumsFromManifest, Sources: planfile.Vars(planScopeProvenance, flagChecksumsFromManifest), Usage: "use and validate the single checksums file from --manifest; conflicts with a named --checksums-file"},
				&cli.StringFlag{Name: flagManifest, Value: apprelease.DefaultReleaseFilesManifest, Sources: planfile.Vars(planScopeProvenance, flagManifest, "RELEASE_FILES_MANIFEST"), Usage: "release file manifest used by --checksums-from-manifest; a manifest named here must exist"},
				&cli.StringFlag{Name: flagDistDir, Value: defaultDistDir, Sources: planfile.Vars(planScopeProvenance, flagDistDir), Usage: "dist directory used with --manifest"},
				&cli.StringFlag{Name: flagAssembly, Sources: cli.EnvVars("RELEASE_ASSEMBLY"), Usage: "unsigned release assembly manifest: its checksums file gives the subjects and it names the output; a release without files gets no statement. Conflicts with --checksums-file, --checksums-from-manifest, --output, --method and --key"},
				&cli.StringFlag{Name: "go-sum", Value: "go.sum", Sources: planfile.Vars(planScopeProvenance, "go-sum", "GO_SUM_FILE"), Usage: "go.sum for resolved module deps (empty string to skip)"},
				&cli.StringFlag{Name: "profile", Value: provenanceProfileGenericName, Sources: planfile.Vars(planScopeProvenance, "profile"), Usage: "provenance profile: generic or forgejo-actions"},
				&cli.StringFlag{Name: "workflow", Sources: planfile.Vars(planScopeProvenance, "workflow", "FORGEJO_WORKFLOW"), Usage: "workflow filename/path, relative with no '..' step or control character: the forgejo-actions profile's workflow object; the generic profile records it verbatim as externalParameters.workflow"},
				&cli.StringFlag{Name: flagRefName, Sources: planfile.Vars(planScopeProvenance, flagRefName), Usage: "source ref name recorded in the statement, such as the release tag (default: the ref name of the run)"},
				&cli.StringFlag{Name: flagSourceSHA, Sources: planfile.Vars(planScopeProvenance, flagSourceSHA), Usage: "source commit recorded as the provenance gitCommit (default: the commit of the run)"},
				&cli.StringFlag{Name: "started-on", Sources: planfile.Vars(planScopeProvenance, "started-on"), Usage: "RFC3339 build timestamp (default: $SOURCE_DATE_EPOCH)"},
				&cli.StringFlag{Name: "started-on-commit", Sources: planfile.Vars(planScopeProvenance, "started-on-commit"), Usage: "commit/ref whose commit timestamp becomes the RFC3339 build timestamp"},
				&cli.StringFlag{Name: flagExternalParametersJSON, Sources: planfile.Vars(planScopeProvenance, flagExternalParametersJSON, "SLSA_EXTERNAL_PARAMETERS_JSON"), Usage: "JSON object of extra buildDefinition.externalParameters merged into the predicate; already-present (engine-computed) keys are reserved, a collision fails. Generic successor to the per-field lineage flags (--base-ref/--base-digest/--base-input-id)"},
				&cli.StringFlag{Name: flagOutput, Value: cliio.StdSentinel, Sources: planfile.Vars(planScopeProvenance, flagOutput), Usage: "output file (\"-\" for stdout)"},
				&cli.StringFlag{Name: "bundle", Sources: planfile.Vars(planScopeProvenance, "bundle"), Usage: "signature bundle output path (default: <output>.bundle)"},
			},
			signflags.Cosign(signflags.CosignOpts{
				MethodNote: "With no method or key configured, generates only.",
				KeyNote:    "With no method configured, a key selects kms.",
				PlanScope:  planScopeProvenance,
			})...,
		),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(dependencies *deps.Deps) error {
				return runProvenance(ctx, cmd, dependencies)
			})
		},
	}
}

func runProvenance(ctx context.Context, cmd *cli.Command, dependencies *deps.Deps) error {
	profile, err := parseProvenanceProfile(cmd.String("profile"))
	if err != nil {
		return err
	}

	// Parse the declared extras up front so a malformed
	// document fails before any context resolution or output.
	extraParams, err := provenance.ParseExternalParametersJSON(cmd.String(flagExternalParametersJSON))
	if err != nil {
		return fmt.Errorf("provenance: --%s: %w", flagExternalParametersJSON, err)
	}

	in, err := provenanceContext(ctx, cmd, dependencies, profile)
	if err != nil {
		return err
	}

	if checkpoint := cmd.String("image-checkpoint"); checkpoint != "" {
		return writeCheckpointProvenance(cmd, in, checkpoint, len(extraParams) != 0)
	}

	if cmd.String("image-checkpoint-digest") != "" {
		return fmt.Errorf("image-checkpoint-digest requires image-checkpoint: %w", errs.ErrUsage)
	}

	startedOn, err := resolveStartedOn(ctx, git.New(), cmd.String("started-on"), cmd.String("started-on-commit"))
	if err != nil {
		return err
	}

	checksums, output, err := provenanceChecksumsAndOutput(cmd)
	if err != nil {
		return err
	}

	if len(checksums) == 0 && cmd.String(flagAssembly) != "" {
		_, _ = fmt.Fprintln(os.Stderr, "The release has no file: no provenance statement")

		return nil
	}

	if cmd.String("image-ledger") != "" {
		in.Subjects, err = selectedImageProvenanceSubjects(ctx, cmd, in)
		if err != nil {
			return err
		}
	} else {
		in.Checksums = bytes.NewReader(checksums)
	}

	in.GoSum = openGoSum(cmd.String("go-sum"))
	in.StartedOn = startedOn
	in.ExternalParameters = extraParams

	out, err := apprelease.GenerateProvenance(in)
	if err != nil {
		return err
	}

	if err := cliio.WriteFile(output, out, 0o644); err != nil {
		return err
	}

	return signProvenance(ctx, signProvenanceInput{
		output:     output,
		method:     cmd.String("method"),
		keyRef:     cmd.String("key"),
		oidcIssuer: cmd.String("oidc-issuer"),
		bundle:     cmd.String("bundle"),
		endpoints:  signflags.ReadEndpoints(cmd),
	})
}

func selectedImageProvenanceSubjects(ctx context.Context, cmd *cli.Command, in apprelease.ProvenanceInput) ([]provenance.Subject, error) {
	if cmd.Bool("include-image-evidence") {
		return appcontainer.ReleaseImageProvenanceSubjects(ctx, cmd.String("image-ledger"), cmd.String("image-repository"), cmd.String("image-ledger-tag"), in.SHA)
	}

	return provenanceImageSubjects(cmd, in.Ref)
}

func writeCheckpointProvenance(cmd *cli.Command, in apprelease.ProvenanceInput, checkpoint string, hasExtras bool) error {
	if _, _, err := provenanceChecksumsAndOutput(cmd); err != nil {
		return err
	}

	if cmd.Bool("include-image-evidence") || cmd.String("image-ledger") == "" || in.Profile != apprelease.ProvenanceProfileGeneric || cmd.String("method") != "" || cmd.String("key") != "" || cmd.IsSet("started-on") || cmd.IsSet("started-on-commit") || hasExtras {
		return fmt.Errorf("image-checkpoint requires image-ledger and forbids regeneration or signing options: %w", errs.ErrUsage)
	}

	subjects, err := provenanceImageSubjects(cmd, in.Ref)
	if err != nil {
		return err
	}

	body, err := apprelease.ReadCheckpointImageProvenance(checkpoint, cmd.String("image-checkpoint-digest"), subjects, in.RepositoryURL, in.Ref, in.SHA)
	if err != nil {
		return err
	}

	return cliio.WriteFile(cmd.String(flagOutput), body, 0o644)
}

// provenanceContext resolves the source and the build identity of the
// statement. Generic provenance uses the same forge-neutral source, builder and
// invocation identity as containers. The forgejo-actions profile takes the
// source from the selected provider; GenerateProvenance names its builder.
// --ref-name and --source-sha replace the ref and commit of either; the
// invocation is always the runner's own.
func provenanceContext(ctx context.Context, cmd *cli.Command, dependencies *deps.Deps, profile apprelease.ProvenanceProfile) (apprelease.ProvenanceInput, error) {
	legacy := profile == apprelease.ProvenanceProfileForgejoActions
	repoURL, ref, sha := cienv.ProvenanceSource()

	if legacy {
		// Preserve the explicitly selected compatibility profile;
		// target metadata must not feed the generic trust identity.
		evt, err := dependencies.Provider.ResolveContext(ctx)
		if err != nil {
			return apprelease.ProvenanceInput{}, err
		}

		repoURL, ref, sha = evt.RepoURL, evt.RefName, evt.SHA
	} else if repoURL == "" {
		return apprelease.ProvenanceInput{}, fmt.Errorf("provenance: runner repository URL is unknown: %w", errs.ErrMissingInput)
	}

	// A flag that is set never falls back to the environment, even when it
	// is empty: GenerateProvenance refuses an empty or malformed ref name or
	// commit.
	if cmd.IsSet(flagRefName) {
		ref = cmd.String(flagRefName)
	}

	if cmd.IsSet(flagSourceSHA) {
		sha = cmd.String(flagSourceSHA)
	}

	return apprelease.ProvenanceInput{
		RepositoryURL: repoURL,
		Ref:           ref,
		SHA:           sha,
		BuilderID:     cienv.ProvenanceBuilderID(),
		InvocationID:  cienv.ProvenanceInvocationID(),
		Profile:       profile,
		Workflow:      cmd.String("workflow"),
	}, nil
}

// provenanceChecksumsAndOutput returns the checksums the subjects come from
// and where the statement is written. With --assembly both are the assembly's:
// the checksums file `release validate-assembly` admits, and the statement's
// path in the release files, where `release sign` signs it with them.
func provenanceChecksumsAndOutput(cmd *cli.Command) ([]byte, string, error) {
	if cmd.Bool("include-image-evidence") && (cmd.String("image-ledger") == "" || cmd.String("image-ledger-tag") == "") {
		return nil, "", fmt.Errorf("include-image-evidence requires image-ledger and image-ledger-tag: %w", errs.ErrUsage)
	}

	if cmd.String("image-ledger") != "" {
		if cmd.String(flagAssembly) != "" || cmd.Bool(flagChecksumsFromManifest) || cmd.IsSet(flagChecksumsFile) || cmd.String("image-repository") == "" {
			return nil, "", fmt.Errorf("provenance: image-ledger requires image-repository and conflicts with assembly or checksums: %w", errs.ErrUsage)
		}

		return nil, cmd.String(flagOutput), nil
	}

	if cmd.String("image-repository") != "" {
		return nil, "", fmt.Errorf("provenance: image-repository requires image-ledger: %w", errs.ErrUsage)
	}

	assembly := cmd.String(flagAssembly)
	if assembly == "" {
		checksums, err := readProvenanceChecksums(cmd)

		return checksums, cmd.String(flagOutput), err
	}

	// The assembly names the subjects and the output, and `release sign`
	// signs the statement: a second source, place or signer is refused.
	conflict := ""
	if cmd.Bool(flagChecksumsFromManifest) {
		conflict = flagChecksumsFromManifest
	}

	for _, flag := range []string{flagChecksumsFile, flagOutput, "method", "key"} {
		if explicitValue(cmd, flag) != "" {
			conflict = flag
		}
	}

	if conflict != "" {
		return nil, "", fmt.Errorf("provenance: --%s conflicts with --%s: %w", flagAssembly, conflict, errs.ErrInvalidConfig)
	}

	return apprelease.AssemblyProvenance(assembly)
}

func provenanceImageSubjects(cmd *cli.Command, releaseTag string) ([]provenance.Subject, error) {
	if scope := cmd.String("image-ledger-tag"); scope != "" {
		releaseTag = scope
	}

	entries, _, err := appcontainer.LoadReleaseImagesLedger(appcontainer.ReleaseImagesLedgerInput{
		DistDir: cmd.String(flagDistDir), Ledger: cmd.String("image-ledger"),
		ReleaseTag: releaseTag, ExpectedImageRepository: cmd.String("image-repository"), NonEmpty: true,
	})
	if err != nil {
		return nil, err
	}

	subjects := make([]provenance.Subject, 0, len(entries))
	seen := map[string]bool{}

	for _, entry := range entries {
		if entry.ImageKind == "base" {
			return nil, fmt.Errorf("release provenance refuses base-image subjects: %w", errs.ErrValidation)
		}

		ref := entry.PinDigest(entry.Digest).Ref
		if seen[ref] {
			continue
		}

		seen[ref] = true
		subjects = append(subjects, provenance.Subject{
			Name: ref, SHA256: strings.TrimPrefix(entry.Digest, "sha256:"),
		})
	}

	return subjects, nil
}

// readProvenanceChecksums returns the checksums the statement's subjects are
// parsed from: the --checksums-file content, or with --checksums-from-manifest
// the release manifest's single checksums file as it was validated against the
// release files.
func readProvenanceChecksums(cmd *cli.Command) ([]byte, error) {
	if !cmd.Bool(flagChecksumsFromManifest) {
		return cliio.ReadFile(cmd.String(flagChecksumsFile))
	}

	return apprelease.ReadValidatedReleaseChecksums(releaseFilesInput(cmd), explicitValue(cmd, flagChecksumsFile))
}

// signProvenanceInput carries the signing decision for the generated
// provenance statement.
type signProvenanceInput struct {
	output     string
	method     string // "" | sigstore | kms
	keyRef     string
	oidcIssuer string
	bundle     string
	// endpoints are the self-hosted Sigstore overrides signflags.Cosign
	// declares (--fulcio-url / --rekor-url / --trusted-root). They were
	// declared here and read nowhere, so a self-hosted operator's provenance
	// was silently signed against the public CA and log.
	endpoints signflags.Endpoints
}

// signProvenance signs the written provenance statement with cosign
// sign-blob, emitting a portable Sigstore bundle (verifiable on any forge
// with `cosign verify-blob`). It is the forge-neutral replacement for
// GitHub's attest-build-provenance:
//
//   - --method=sigstore → keyless OIDC (the workflow's identity).
//   - --method=kms      → cosign --key (KMS URI / file / env://VAR).
//   - neither method nor key → generate-only (no signature).
//
// For an env://VAR key the cosign subprocess is isolated to that key var
// (+ COSIGN_PASSWORD) so no forge token, GPG key, or registry credential
// is visible to it — the forgejo-ci secret-family-isolation guarantee.
// Keyless and KMS/file keys are not isolated (those backends need their
// own OIDC / cloud env).
func signProvenance(ctx context.Context, in signProvenanceInput) error {
	if in.method == "" && in.keyRef == "" {
		return nil // generate-only
	}

	if in.output == cliio.StdSentinel {
		return fmt.Errorf("provenance: --output must be a file when signing (cosign signs a path): %w", errs.ErrUsage)
	}

	bundle := in.bundle
	if bundle == "" {
		bundle = in.output + ".bundle"
	}

	blob, err := provenanceSignBlobInput(in, bundle)
	if err != nil {
		return err
	}

	return cosign.ForKeyRef(in.keyRef).SignBlob(ctx, blob, os.Stderr)
}

// provenanceSignBlobInput maps the method/key decision onto a cosign
// SignBlobInput. A bare --key with no --method is treated as kms
// (cosign --key) for backward compatibility. gpg is rejected — OpenPGP
// signs differently and is not a cosign blob backend. The Sigstore
// endpoints ride along for keyless signing and, as the `release sign`
// signer already enforces, --fulcio-url, --rekor-url and --trusted-root are
// refused for kms.
func provenanceSignBlobInput(in signProvenanceInput, bundle string) (cosign.SignBlobInput, error) {
	blob := cosign.SignBlobInput{Artifact: in.output, BundlePath: bundle}

	// A bare --key with no --method means KMS/key signing.
	raw := in.method
	if raw == "" && in.keyRef != "" {
		raw = string(domainrelease.SignMethodKMS)
	}

	method, err := domainrelease.ParseSignMethod(raw)
	if err != nil {
		return blob, fmt.Errorf("provenance: --method %q is not supported (use sigstore or kms): %w", in.method, errs.ErrUsage)
	}

	switch method {
	case domainrelease.SignMethodSigstore:
		blob.Keyless = true
		blob.OIDCIssuer = in.oidcIssuer
		blob.FulcioURL = in.endpoints.FulcioURL
		blob.RekorURL = in.endpoints.RekorURL
		blob.TrustedRootPath = in.endpoints.TrustedRootPath
	case domainrelease.SignMethodKMS:
		if in.keyRef == "" {
			return blob, fmt.Errorf("provenance: --method=kms requires --key: %w", errs.ErrUsage)
		}

		// A key signature involves no certificate authority and cannot name
		// its own log, so the trust root has nothing to vouch for either.
		// Refusing it, as `release sign` and `container sign` do, beats
		// accepting a flag that would change nothing.
		if in.endpoints != (signflags.Endpoints{}) {
			return blob, fmt.Errorf("provenance: --fulcio-url, --rekor-url and --trusted-root are forbidden for --method=kms: %w", errs.ErrUsage)
		}

		blob.KeyRef = in.keyRef
		// Passed through, not dropped: the request's own validation refuses an
		// issuer beside a key, as `release sign` does.
		blob.OIDCIssuer = in.oidcIssuer
	default: // gpg or any non-cosign-blob backend
		return blob, fmt.Errorf("provenance: --method %q cannot sign a blob with cosign (use sigstore or kms): %w", in.method, errs.ErrUsage)
	}

	return blob, nil
}

type commitUnixTimer interface {
	CommitUnixTime(ctx context.Context, ref string) (string, error)
}

// resolveStartedOn returns the reproducible build timestamp as RFC3339 UTC.
// Precedence: an explicit --started-on, then a commit timestamp requested with
// --started-on-commit, then $SOURCE_DATE_EPOCH (unix seconds, the repo-wide
// reproducibility convention). One of these is required.
func resolveStartedOn(ctx context.Context, git commitUnixTimer, flagVal, commitRef string) (string, error) {
	if flagVal == "" && commitRef != "" {
		epoch, err := git.CommitUnixTime(ctx, commitRef)
		if err != nil {
			return "", fmt.Errorf("provenance: resolve --started-on-commit %q: %w", commitRef, err)
		}

		secs, err := strconv.ParseInt(strings.TrimSpace(epoch), 10, 64)
		if err != nil {
			return "", fmt.Errorf("provenance: commit timestamp for %q is not unix seconds: %w", commitRef, errs.ErrUsage)
		}

		return time.Unix(secs, 0).UTC().Format(time.RFC3339), nil
	}

	startedOn, err := cienv.StartedOn(flagVal)
	if err != nil {
		return "", fmt.Errorf("provenance: %w", err)
	}

	return startedOn, nil
}

// openGoSum returns a reader over the go.sum at path, or nil when the
// path is empty or the file is absent (module deps are best-effort —
// their absence is not fatal).
func openGoSum(path string) io.Reader {
	if path == "" {
		return nil
	}

	data, err := os.ReadFile(path) //nolint:gosec // go.sum path is an operator-supplied build input, not attacker-controlled.
	if err != nil {
		return nil
	}

	return bytes.NewReader(data)
}

// provenanceProfileGenericName is the CLI name of the generic (default)
// provenance profile.
const provenanceProfileGenericName = "generic"

func parseProvenanceProfile(raw string) (apprelease.ProvenanceProfile, error) {
	switch raw {
	case "", provenanceProfileGenericName:
		return apprelease.ProvenanceProfileGeneric, nil
	case string(apprelease.ProvenanceProfileForgejoActions):
		return apprelease.ProvenanceProfileForgejoActions, nil
	default:
		return "", fmt.Errorf("provenance: unknown --profile %q (use generic or forgejo-actions): %w", raw, errs.ErrUsage)
	}
}
