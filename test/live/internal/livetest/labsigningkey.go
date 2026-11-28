// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// The settings that choose a release trial's signing key and base route.
const (
	// SigningKeyDirEnv names a directory of an existing key pair to sign
	// with instead of the lab's own (see CheckReusedSigningInputs).
	SigningKeyDirEnv = "FORGE_CI_LIVE_SIGNING_KEY_DIR"
	// ColdBaseEnv, set to true, deletes the trial's published bases before
	// the release, so the release builds every base it selects.
	ColdBaseEnv = "FORGE_CI_LIVE_COLD_BASE"
)

// The lab's signing key lives in the lab's data directory, the parent of the
// directory that holds its CA, under this name. Uninstalling one road keeps
// it; only a full Forge Lab uninstall, which removes the data directory,
// removes it. The next trial then makes a new key and builds its bases cold,
// as an organization that rotates its key does.
const (
	labSigningDirName = "forge-ci-live-signing"
	labSigningKey     = "lab-cosign.key"
	labSigningPublic  = "lab-cosign.pub"
	labSigningPass    = "lab-cosign.passphrase"
)

// LabSigningKeyDir is the directory of the Cosign key a release trial signs
// with, and whether the run configured it with SigningKeyDirEnv. Without
// that setting it is the lab's own key beside the lab's PKI, the parent of
// caFile's directory. An empty dir means the lab names no CA file, so there
// is no lab state to keep a key in.
func LabSigningKeyDir(getenv func(string) string, caFile string) (string, bool, error) {
	if dir := getenv(SigningKeyDirEnv); dir != "" {
		return dir, true, nil
	}

	if caFile == "" {
		return "", false, nil
	}

	if !filepath.IsAbs(caFile) {
		return "", false, fmt.Errorf("the lab's ca_file must be an absolute path to keep the lab signing key beside it: %w", errSigningInputs)
	}

	return filepath.Join(filepath.Dir(filepath.Dir(caFile)), labSigningDirName), false, nil
}

// EnsureLabSigningKey makes the lab's key in dir once and checks it on every
// later use. generate writes lab-cosign.key and lab-cosign.pub, encrypted
// under the passphrase, into the directory it is given. A new key is made in
// a private sibling directory and renamed into place whole, so a crash never
// leaves a partial key, and a concurrent trial that made one first wins.
//
// An existing directory is never rekeyed: a missing or exposed file, or a
// public key that is not one PEM block, is refused, because a new key
// silently made would fail every base the old one signed. The signer checks
// the key itself. It reports whether this call made the key.
func EnsureLabSigningKey(dir string, generate func(dir, passphrase string)) (bool, error) {
	if !filepath.IsAbs(dir) {
		return false, fmt.Errorf("the lab signing directory must be an absolute path: %w", errSigningInputs)
	}

	created := false

	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		made, err := createLabSigningKey(dir, generate)
		if err != nil {
			return false, err
		}

		created = made
	} else if err != nil {
		return false, fmt.Errorf("the lab signing directory cannot be read: %w", errSigningInputs)
	}

	return created, checkLabSigningKey(dir)
}

// CheckLabSigningKey is EnsureLabSigningKey's check without its effect, for
// a preflight: nil for a key not yet made, the refusal for one that would be.
func CheckLabSigningKey(dir string) error {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}

	return checkLabSigningKey(dir)
}

// staleStaging is the age after which a staging directory is a crashed
// run's: making a key takes seconds, so a live trial's is never this old.
const staleStaging = 10 * time.Minute

func createLabSigningKey(dir string, generate func(dir, passphrase string)) (bool, error) {
	parent := filepath.Dir(dir)
	if info, err := os.Stat(parent); err != nil || !info.IsDir() {
		return false, fmt.Errorf("the lab data directory %s must exist to keep the lab signing key: %w", parent, errSigningInputs)
	}

	removeStaleStaging(parent, time.Now())

	staging, err := os.MkdirTemp(parent, labStagingPrefix)
	if err != nil {
		return false, fmt.Errorf("cannot stage the lab signing key: %w", errSigningInputs)
	}
	defer func() { _ = os.RemoveAll(staging) }()

	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return false, err
	}

	passphrase := hex.EncodeToString(random)
	if err := os.WriteFile(filepath.Join(staging, labSigningPass), []byte(passphrase), 0o600); err != nil {
		return false, err
	}

	generate(staging, passphrase)

	if err := os.Chmod(filepath.Join(staging, labSigningKey), 0o600); err != nil {
		return false, fmt.Errorf("the generated lab signing key is missing: %w", errSigningInputs)
	}

	if err := os.Rename(staging, dir); err != nil {
		if _, statErr := os.Lstat(dir); statErr == nil {
			// Another trial made the key first; use that one.
			return false, nil
		}

		return false, fmt.Errorf("cannot place the lab signing key: %w", errSigningInputs)
	}

	return true, nil
}

// labStagingPrefix names the directory a key is made in before it is placed.
const labStagingPrefix = "." + labSigningDirName + "-"

// removeStaleStaging removes what a run that crashed while making the key
// left behind, and leaves a concurrent trial's fresh staging alone.
func removeStaleStaging(parent string, now time.Time) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}

	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), labStagingPrefix) {
			continue
		}

		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > staleStaging {
			_ = os.RemoveAll(filepath.Join(parent, entry.Name()))
		}
	}
}

// checkLabSigningKey holds the lab's key to the protected files of
// CheckReusedSigningInputs and a public key that is one PEM PUBLIC KEY
// block. It never reads the private key.
func checkLabSigningKey(dir string) error {
	if err := CheckReusedSigningInputs(dir); err != nil {
		return fmt.Errorf("%w; restore it, or remove %s to make a new key (the next trial then builds its bases cold)", err, dir)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("the lab signing directory cannot be opened: %w", errSigningInputs)
	}
	defer func() { _ = root.Close() }()

	public, err := root.ReadFile(labSigningPublic)
	if err != nil {
		return fmt.Errorf("lab signing input %s cannot be read: %w", labSigningPublic, errSigningInputs)
	}

	block, rest := pem.Decode(public)
	if block == nil || block.Type != "PUBLIC KEY" || strings.TrimSpace(string(rest)) != "" {
		return fmt.Errorf("%s in %s is not one PEM public key; restore it, or remove the directory to make a new key: %w", labSigningPublic, dir, errSigningInputs)
	}

	return nil
}

// ColdBase reports whether ColdBaseEnv asks for a cold base route. Only
// empty, true and false are accepted.
func ColdBase(getenv func(string) string) (bool, error) {
	switch value := getenv(ColdBaseEnv); value {
	case "", variableFalse:
		return false, nil
	case variableTrue:
		return true, nil
	default:
		return false, fmt.Errorf("%s must be true or false, got %q: %w", ColdBaseEnv, value, errs.ErrValidation)
	}
}

// ScenarioOption declares, at registration, what a live scenario may do
// beyond the default.
type ScenarioOption int

// BuildsBases marks a scenario that may build base images, and so honours
// ColdBaseEnv. Every other scenario refuses it at registration, so a new
// scenario cannot silently ignore it.
const BuildsBases ScenarioOption = iota + 1

// WarmReuseAcceptance marks a scenario that implements the opt-in required
// warm-reuse contract, rather than merely allowing discovery to reuse bases.
const WarmReuseAcceptance ScenarioOption = 2

// refuseColdBaseUnlessBuilt fails a scenario registered without BuildsBases
// when the run asks for a cold base route, or names an invalid one.
func refuseColdBaseUnlessBuilt(test any, options []ScenarioOption) {
	if os.Getenv(BaseReuseLifetimeEnv) != "" && (!slices.Contains(options, BuildsBases) || !slices.Contains(options, WarmReuseAcceptance)) {
		if tb, ok := test.(interface {
			Fatalf(format string, args ...any)
		}); ok {
			tb.Fatalf("livetest: %s is not supported by this scenario", BaseReuseLifetimeEnv)
		}
	}

	if os.Getenv(RequireWarmReuseEnv) != "" && !slices.Contains(options, WarmReuseAcceptance) {
		if tb, ok := test.(interface {
			Fatalf(format string, args ...any)
		}); ok {
			tb.Fatalf("livetest: %s is not supported by this scenario", RequireWarmReuseEnv)
		}
	}

	if slices.Contains(options, BuildsBases) {
		return
	}

	tb, ok := test.(interface {
		Helper()
		Fatalf(format string, args ...any)
	})
	if !ok {
		return
	}

	tb.Helper()

	if cold, err := ColdBase(os.Getenv); err != nil || cold {
		tb.Fatalf("livetest: %s is for scenarios that build base images, and this one builds none", ColdBaseEnv)
	}
}

// The job names Forge CI's base workflows give the jobs that show which
// route a release's bases took.
const (
	basePublishJob = "Publish: unsigned base candidate"
	baseVerifyJob  = "Verify base container images"
)

// BaseRouteSummary says whether a run built its bases or reused published
// ones, from the jobs of Forge CI's base workflows. It is empty for a run
// that has no base jobs.
func BaseRouteSummary(jobs []RunJob) string {
	built, verified := 0, 0

	for _, job := range jobs {
		if job.Status != runSuccess {
			continue
		}

		switch job.Name {
		case basePublishJob:
			built++
		case baseVerifyJob:
			verified++
		}
	}

	switch {
	case built > 0:
		return fmt.Sprintf("base route: cold, %d base publish job(s) ran", built)
	case verified > 0:
		return "base route: reused, every selected base was published and verified"
	default:
		return ""
	}
}
