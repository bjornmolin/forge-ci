// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"encoding/base64"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// This is a provider-free, loopback registry. Stored test signatures are inert:
// it exercises presence/absence discovery, not cryptographic acceptance.
func TestHostedImageRegistryEvidenceStorages(t *testing.T) {
	for _, storage := range []string{"legacy", "message-bundle", "dsse-bundle"} {
		legacy := storage == "legacy"
		server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
		t.Cleanup(server.Close)

		repo, err := name.NewRepository(strings.TrimPrefix(server.URL, "http://")+"/fixture/image", name.Insecure)
		if err != nil {
			t.Fatal(err)
		}

		if err := remote.Write(repo.Tag("v1"), empty.Image); err != nil {
			t.Fatal(err)
		}

		digest, _ := empty.Image.Digest()
		ref := repo.Digest(digest.String()).Name()

		got, err := readHostedImageEvidence(t.Context(), ref, hostedRegistry{})
		if err != nil || got != (HostedImageEvidence{}) {
			t.Fatalf("unsigned: %+v %v", got, err)
		}

		attach := func(body, media, suffix string) {
			t.Helper()

			image, err := mutate.AppendLayers(empty.Image, static.NewLayer([]byte(body), types.MediaType(media)))
			if err != nil {
				t.Fatal(err)
			}

			var target name.Reference
			if legacy {
				target = repo.Tag(strings.ReplaceAll(digest.String(), ":", "-") + suffix)
			} else {
				size, _ := empty.Image.Size()
				media, _ := empty.Image.MediaType()
				image = mutate.Subject(image, v1.Descriptor{Digest: digest, Size: size, MediaType: media}).(v1.Image)
				d, _ := image.Digest()
				target = repo.Digest(d.String())
			}

			if err := remote.Write(target, image); err != nil {
				t.Fatal(err)
			}
		}

		const bundle = "application/vnd.dev.sigstore.bundle.v0.3+json"

		signature := `{"messageSignature":{"signature":"inert"}}`

		if storage == "dsse-bundle" {
			payload := base64.StdEncoding.EncodeToString([]byte(`{"_type":"https://in-toto.io/Statement/v1","predicateType":"https://sigstore.dev/cosign/sign/v1"}`))
			signature = `{"dsseEnvelope":{"payload":"` + payload + `"}}`
		}

		attach(signature, bundle, ".sig")

		got, err = readHostedImageEvidence(t.Context(), ref, hostedRegistry{})
		if err != nil || got != (HostedImageEvidence{Signature: true}) {
			t.Fatalf("signature storage legacy=%v: %+v %v", legacy, got, err)
		}

		payload := base64.StdEncoding.EncodeToString([]byte(`{"_type":"https://in-toto.io/Statement/v1","predicateType":"https://slsa.dev/provenance/v1"}`))

		body := `{"payload":"` + payload + `"}`
		if !legacy {
			body = `{"dsseEnvelope":` + body + `}`
		}

		attach(body, bundle, ".att")

		got, err = readHostedImageEvidence(t.Context(), ref, hostedRegistry{})
		if err != nil || got != (HostedImageEvidence{Signature: true, SLSA: true}) {
			t.Fatalf("SLSA without SBOM legacy=%v: %+v %v", legacy, got, err)
		}

		attach(`{`, bundle, ".att")

		if _, err := readHostedImageEvidence(t.Context(), ref, hostedRegistry{}); err == nil {
			t.Fatalf("malformed stored evidence became absence, legacy=%v", legacy)
		}
	}
}

func TestHostedDSSESignatureDiscovery(t *testing.T) {
	for _, tc := range []struct {
		statement string
		want      bool
	}{
		{`{"_type":"https://in-toto.io/Statement/v1","predicateType":"https://sigstore.dev/cosign/sign/v1"}`, true},
		{`{"_type":"https://in-toto.io/Statement/v1","predicateType":"https://slsa.dev/provenance/v1"}`, false},
		{`{"_type":"https://in-toto.io/Statement/v1","predicateType":"https://cyclonedx.org/bom"}`, false},
		{`{"_type":"foreign","predicateType":"https://sigstore.dev/cosign/sign/v1"}`, false},
		{`{"_type":"https://in-toto.io/Statement/v1","predicateType":"https://foreign/sign/v1"}`, false},
	} {
		body := []byte(`{"dsseEnvelope":{"payload":"` + base64.StdEncoding.EncodeToString([]byte(tc.statement)) + `"}}`)

		got, err := hostedBundleSignature(body)
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %v, %v", tc.statement, got, err)
		}
	}
}
