// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/diggsweden/forge-ci/internal/cliio"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/git"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
	"github.com/diggsweden/forge-ci/internal/retry"
)

const layoutRecordName = "forge-ci-image.json"

// LayoutInspector reads and verifies local image content without registry I/O.
type LayoutInspector interface {
	InspectLayout(ctx context.Context, directory string) (domaincontainer.LayoutImage, error)
}

// LayoutRegistry publishes the same bytes checked by LayoutInspector.
type LayoutRegistry interface {
	LayoutInspector
	ImagePublishRegistry
	// PushLayoutMounting pushes as PushLayout does, mounting the layers of
	// digests from baseRef's repository instead of uploading them where the
	// registry allows it, and reports how the layers went; without digests
	// it is PushLayout.
	PushLayoutMounting(ctx context.Context, directory, destination, baseRef string, digests []string) (string, domaincontainer.LayerPush, error)
}

// LayoutRecordInput binds a local artifact to independently supplied build policy.
type LayoutRecordInput struct {
	Directory string
	ImageRef  string
	Platform  string
	SourceSHA string
	// BaseRef and BaseMounts are the planned base and the digests of its
	// layers publish checked the layout's against: the push mounts them.
	BaseRef    string
	BaseMounts []string
}

// ImageLayoutRecord travels with the layout through the forge's run-scoped
// artifact store. It is an integrity/binding record, not a signature or scan proof.
type ImageLayoutRecord struct {
	ImageRef  string `json:"imageRef"`
	Platform  string `json:"platform"`
	SourceSHA string `json:"sourceSHA"`
	Digest    string `json:"digest"`
}

// RecordImageLayout runs only after the producing job's build/scan succeeds.
func RecordImageLayout(ctx context.Context, inspector LayoutInspector, in LayoutRecordInput) (*ImageLayoutRecord, error) {
	if err := validateLayoutInput(in); err != nil {
		return nil, err
	}

	image, err := inspector.InspectLayout(ctx, in.Directory)
	if err != nil {
		return nil, err
	}

	if err := matchLayoutImage(image, in, image.Digest); err != nil {
		return nil, err
	}

	record := &ImageLayoutRecord{ImageRef: in.ImageRef, Platform: in.Platform, SourceSHA: in.SourceSHA, Digest: image.Digest}
	if err := writeSignerJSON(filepath.Join(in.Directory, layoutRecordName), record); err != nil {
		return nil, err
	}

	return record, nil
}

// Callers establish the complete content binding before entering the upload
// loop. Staged publication supplies the digests retained before its callbacks,
// never replacement digests read from mutable build records after scanning.
func publishVerifiedImageLayouts(ctx context.Context, registry LayoutRegistry, out io.Writer, inputs []LayoutRecordInput, digests map[string]string, attempts int, delay time.Duration) error {
	for _, in := range inputs {
		digest := digests[in.Platform]

		ref := in.ImageRef
		if domaincontainer.ValidRepositoryName(ref) {
			ref += "@" + digest
		}

		pushed, err := retry.Do(ctx, out, retry.Attempts(attempts, DefaultSignerImageAttempts), retry.Delay(delay, DefaultSignerImageRetryDelay), func() (string, error) {
			pushed, report, err := registry.PushLayoutMounting(ctx, in.Directory, ref, in.BaseRef, in.BaseMounts)
			if err == nil && len(in.BaseMounts) != 0 {
				printLayerPush(out, ref, in.BaseRef, report)
			}

			return pushed, err
		})
		if err != nil {
			return err
		}

		if pushed != digest {
			return fmt.Errorf("published layout digest changed: %w", errs.ErrValidation)
		}

		if err := verifyPublishedLayout(ctx, registry, out, ref, digest, attempts, delay); err != nil {
			return err
		}
	}

	return nil
}

// printLayerPush says whether the push mounted the base's layers or, and
// why, uploaded them.
func printLayerPush(out io.Writer, ref, baseRef string, report domaincontainer.LayerPush) {
	repository, _, _ := strings.Cut(baseRef, "@")

	_, _ = fmt.Fprintf(out, "pushed %s: %d base layer(s) mounted from %s or already there, %d layer(s) uploaded", ref, report.Linked, repository, report.Uploaded)
	if report.Fallback != "" {
		_, _ = fmt.Fprintf(out, "; base layers uploaded: %s", report.Fallback)
	}

	_, _ = fmt.Fprintln(out)
}

func verifyImageLayouts(ctx context.Context, inspector LayoutInspector, inputs []LayoutRecordInput) (map[string]string, error) {
	if len(inputs) == 0 {
		return nil, fmt.Errorf("no staged images: %w", errs.ErrMissingInput)
	}

	digests := make(map[string]string, len(inputs))
	for _, in := range inputs {
		if err := validateLayoutInput(in); err != nil {
			return nil, err
		}

		if digests[in.Platform] != "" {
			return nil, fmt.Errorf("duplicate staged platform %s: %w", in.Platform, errs.ErrValidation)
		}

		record, err := readImageLayoutRecord(in.Directory)
		if err != nil {
			return nil, err
		}

		if record.ImageRef != in.ImageRef || record.Platform != in.Platform || record.SourceSHA != in.SourceSHA {
			return nil, fmt.Errorf("staged image repository, platform or source differs from publication inputs: %w", errs.ErrValidation)
		}

		image, err := inspector.InspectLayout(ctx, in.Directory)
		if err != nil {
			return nil, err
		}

		if err := matchLayoutImage(image, in, record.Digest); err != nil {
			return nil, err
		}

		digests[in.Platform] = record.Digest
	}

	return digests, nil
}

func readImageLayoutRecord(directory string) (*ImageLayoutRecord, error) {
	root, err := pathsafe.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	body, err := cliio.ReadFileInRoot(root, layoutRecordName)
	if err != nil {
		return nil, err
	}

	var record ImageLayoutRecord
	if err := json.Unmarshal(body, &record); err != nil {
		return nil, fmt.Errorf("parse layout record: %w: %w", err, errs.ErrMalformedInput)
	}

	return &record, nil
}

func validateLayoutInput(in LayoutRecordInput) error {
	if (!domaincontainer.ValidRepositoryName(in.ImageRef) && !domaincontainer.ValidTaggedRef(in.ImageRef)) || !git.ValidCommitSHA(in.SourceSHA) {
		return fmt.Errorf("staged image requires an explicit repository/tag and full source commit: %w", errs.ErrUsage)
	}

	if !domaincontainer.IsNativePlatform(in.Platform) {
		return fmt.Errorf("staged platform must be linux/amd64 or linux/arm64: %w", errs.ErrUsage)
	}

	return nil
}

func matchLayoutImage(image domaincontainer.LayoutImage, in LayoutRecordInput, digest string) error {
	if !domaincontainer.ValidDigest(digest) || image.Digest != digest || image.Platform != in.Platform || image.Revision != in.SourceSHA {
		return fmt.Errorf("layout content differs from recorded digest, platform or OCI revision: %w", errs.ErrValidation)
	}

	return nil
}
