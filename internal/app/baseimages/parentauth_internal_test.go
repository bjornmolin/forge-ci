// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package baseimages

import (
	"errors"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// One parent is a stage of one flavor.
func TestAuthenticatePromotedParent(t *testing.T) {
	t.Parallel()

	ownID := strings.Repeat("a", 64)
	digest := "sha256:" + strings.Repeat("e", 64)
	repository := "forge.example/acme/child"
	ref := repository + "@" + digest
	tag := repository + ":" + ownID + "-child"
	errKey := errors.New("signature does not verify with the pinned key")

	for _, mode := range []string{"root", "child", "not found", "wrong key", "ref drift", "mutable ref"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			parent := &BaseImageParent{Ref: "other.example/shared/parent@sha256:" + strings.Repeat("b", 64), InputID: strings.Repeat("c", 64)}
			promoted := map[string]string{"child": ref}
			in := BaseImageVerifyExistingInput{
				Authenticated: true, BaseInputs: []BaseInput{{Flavor: "child", BaseInputID: ownID, ParentBase: parent}},
				ExpectedRepository: repository, ExpectedSource: "https://forge.example/acme/app", ExpectedWorkflow: "bases.yml", CosignPublicKey: "key.pub",
			}
			registry := &fakeBaseImageRegistry{digests: map[string]string{tag: digest}}
			params := parentBindingParams()
			failAt, portErr := 0, error(nil)

			switch mode {
			case "root":
				in.BaseInputs[0].ParentBase = nil

				delete(params, "parent_base")
			case "not found":
				delete(registry.digests, tag)
			case "wrong key":
				failAt, portErr = 1, errKey
			case "ref drift":
				promoted["child"] = repository + "@sha256:" + strings.Repeat("f", 64)
			case "mutable ref":
				promoted["child"] = repository + ":latest"
			}

			verifier := newEvidenceRecorder(t, t.Context(), map[string][]byte{ref: parentBindingPayload(t, params)}, failAt, portErr)
			got, err := AuthenticatePromotedBases(t.Context(), registry, verifier, promoted, in)

			if mode == "root" || mode == "child" {
				if err != nil || len(got) != 1 || got["child"] != (BaseImageParent{Ref: ref, InputID: ownID}) {
					t.Fatalf("parent=%+v err=%v", got, err)
				}

				return
			}

			if err == nil || got != nil {
				t.Fatalf("authenticated a refused parent: %+v", got)
			}

			if !errors.Is(err, errs.ErrValidation) && !errors.Is(err, errs.ErrUsage) {
				t.Fatalf("want validation or usage refusal: %v", err)
			}

			if mode == "mutable ref" && (!errors.Is(err, errs.ErrUsage) || len(registry.resolved) != 0) {
				t.Fatalf("want a usage refusal before registry I/O: %v resolved=%v", err, registry.resolved)
			}

			if len(registry.copied) != 0 {
				t.Fatal("authentication mutated the registry")
			}
		})
	}
}

// A stage of siblings is authenticated whole: every promoted flavor at its
// exact ref, against its own expectation, or none at all.
func TestAuthenticatePromotedBases(t *testing.T) {
	t.Parallel()

	repository := "forge.example/acme/bases"
	parent := &BaseImageParent{Ref: "forge.example/acme/bases@sha256:" + strings.Repeat("b", 64), InputID: strings.Repeat("c", 64)}

	for _, mode := range []string{"siblings", "one missing", "one drifted", "unexpected flavor", "mutable ref", "more promoted than inputs"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			registry := &fakeBaseImageRegistry{digests: map[string]string{}}
			promoted, payloads := map[string]string{}, map[string][]byte{}
			inputs := make([]BaseInput, 0, 2)

			for idx, flavor := range []string{"go", "java"} {
				id, digest := strings.Repeat(string(rune('d'+idx)), 64), "sha256:"+strings.Repeat(string(rune('1'+idx)), 64)
				registry.digests[repository+":"+id+"-"+flavor] = digest
				promoted[flavor] = repository + "@" + digest
				inputs = append(inputs, BaseInput{Flavor: flavor, BaseInputID: id, ParentBase: parent})
				params := parentBindingParams()
				params["flavor"], params["base_input_id"], params["parent_base"] = flavor, id, parent
				payloads[promoted[flavor]] = parentBindingPayload(t, params)
			}

			switch mode {
			case "one missing":
				delete(registry.digests, repository+":"+strings.Repeat("e", 64)+"-java")
			case "one drifted":
				promoted["java"] = repository + "@sha256:" + strings.Repeat("f", 64)
			case "unexpected flavor":
				inputs[1].Flavor = "rust"
			case "mutable ref":
				promoted["java"] = repository + ":latest"
			case "more promoted than inputs":
				// A promoted flavor without an independent expectation.
				promoted["rust"] = repository + "@sha256:" + strings.Repeat("9", 64)
			}

			verifier := newEvidenceRecorder(t, t.Context(), payloads, 0, nil)
			got, err := AuthenticatePromotedBases(t.Context(), registry, verifier, promoted, BaseImageVerifyExistingInput{
				Authenticated: true, BaseInputs: inputs, ExpectedRepository: repository,
				ExpectedSource: "https://forge.example/acme/app", ExpectedWorkflow: "bases.yml", CosignPublicKey: "key.pub",
			})

			if mode == "siblings" {
				want := map[string]BaseImageParent{
					"go":   {Ref: promoted["go"], InputID: strings.Repeat("d", 64)},
					"java": {Ref: promoted["java"], InputID: strings.Repeat("e", 64)},
				}
				if err != nil || len(got) != 2 || got["go"] != want["go"] || got["java"] != want["java"] {
					t.Fatalf("parents=%+v err=%v", got, err)
				}

				return
			}

			if err == nil || got != nil {
				t.Fatalf("authenticated a refused stage: %+v", got)
			}

			if !errors.Is(err, errs.ErrValidation) && !errors.Is(err, errs.ErrUsage) {
				t.Fatalf("want validation or usage refusal: %v", err)
			}

			if mode != "one missing" && mode != "one drifted" && (!errors.Is(err, errs.ErrUsage) || len(registry.resolved) != 0) {
				t.Fatalf("want a refusal before registry I/O: %v resolved=%v", err, registry.resolved)
			}
		})
	}
}
