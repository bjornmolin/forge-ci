// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	cosignadapter "github.com/diggsweden/forge-ci/internal/adapters/cosign"
	"github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/stretchr/testify/require"
)

func TestHostedSignatureRealCheckpoint(t *testing.T) {
	bin, archive := os.Getenv("FORGE_CI_TEST_COSIGN"), os.Getenv("FORGE_CI_TEST_HOSTED_CHECKPOINT")
	if bin == "" || archive == "" {
		t.Skip("set real cosign and retained checkpoint paths for loopback replay")
	}

	z, err := zip.OpenReader(archive)
	require.NoError(t, err)
	t.Cleanup(func() { _ = z.Close() })

	f, err := z.Open("dist/index-my-service.json")
	require.NoError(t, err)
	raw, err := io.ReadAll(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ref := hostedRetainedIndexRegistry(t, raw)
	dir := t.TempDir()
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "COSIGN_PASSWORD=", "DOCKER_CONFIG=" + dir}
	command := exec.CommandContext(t.Context(), bin, "generate-key-pair", "--output-key-prefix", filepath.Join(dir, "key"))
	command.Env = env
	out, err := command.CombinedOutput()
	require.NoError(t, err, "%s", out)

	adapter := cosignadapter.Adapter{Bin: bin, Env: env, Transparency: release.TransparencyNone}
	require.NoError(t, adapter.SignImage(t.Context(), cosignadapter.SignImageInput{ImageRef: ref.Name(), KeyRef: filepath.Join(dir, "key.key")}, io.Discard))
	command = exec.CommandContext(t.Context(), bin, "verify", "--key", filepath.Join(dir, "key.pub"), "--insecure-ignore-tlog", ref.Name())
	command.Env = env
	out, err = command.CombinedOutput()
	require.NoError(t, err, "%s", out)
	t.Logf("real signature verified for retained index %s", ref.DigestStr())
	refs, err := remote.Referrers(ref)
	require.NoError(t, err)
	index, err := refs.IndexManifest()
	require.NoError(t, err)

	var bundle []byte

	for _, descriptor := range index.Manifests {
		image, err := remote.Image(ref.Context().Digest(descriptor.Digest.String()))
		require.NoError(t, err)
		layers, err := image.Layers()
		require.NoError(t, err)

		for _, layer := range layers {
			r, err := layer.Compressed()
			require.NoError(t, err)
			body, err := io.ReadAll(r)
			require.NoError(t, err)
			require.NoError(t, r.Close())
			t.Logf("actual cosign bundle: %s", body)
			bundle = body
		}
	}

	got, err := readHostedImageEvidence(t.Context(), ref.Name(), hostedRegistry{})
	require.NoError(t, err)
	require.True(t, got.Signature, "real verified signature must be discovered")
	t.Setenv("PATH", filepath.Dir(bin)+":/usr/bin:/bin")
	t.Setenv("HOME", dir)
	t.Setenv("DOCKER_CONFIG", dir)
	trial := &GitHubTrial{tb: t}
	got, err = trial.hostedImageEvidence(t.Context(), "fixture/image", ref.Name(), CosignTrust{key: filepath.Join(dir, "key.pub")}, hostedRegistry{})
	require.NoError(t, err)
	require.True(t, got.Signature)
	command = exec.CommandContext(t.Context(), bin, "generate-key-pair", "--output-key-prefix", filepath.Join(dir, "foreign"))
	command.Env = env
	out, err = command.CombinedOutput()
	require.NoError(t, err, "%s", out)
	_, err = trial.hostedImageEvidence(t.Context(), "fixture/image", ref.Name(), CosignTrust{key: filepath.Join(dir, "foreign.pub")}, hostedRegistry{})
	require.Error(t, err, "discovery must never bypass trusted-key verification")
	require.NotEmpty(t, bundle)

	for _, fault := range []string{"foreign-subject", "tampered-payload"} {
		t.Run(fault, func(t *testing.T) {
			indexBytes, body := raw, bundle
			if fault == "foreign-subject" {
				indexBytes = append(append([]byte{}, raw...), '\n')
			} else {
				body = hostedTamperBundle(t, bundle)
			}

			other := hostedRetainedIndexRegistry(t, indexBytes)
			desc, err := remote.Head(other)
			require.NoError(t, err)
			image, err := mutate.AppendLayers(empty.Image, static.NewLayer(body, types.MediaType("application/vnd.dev.sigstore.bundle.v0.3+json")))
			require.NoError(t, err)

			image = mutate.Subject(image, *desc).(v1.Image)
			hash, err := image.Digest()
			require.NoError(t, err)
			require.NoError(t, remote.Write(other.Context().Digest(hash.String()), image))
			got, err := readHostedImageEvidence(t.Context(), other.Name(), hostedRegistry{})
			require.NoError(t, err)
			require.True(t, got.Signature, "candidate discovery must reach cryptographic verification")
			_, err = trial.hostedImageEvidence(t.Context(), "fixture/image", other.Name(), CosignTrust{key: filepath.Join(dir, "key.pub")}, hostedRegistry{})
			require.Error(t, err, "invalid signature must not be accepted")
		})
	}
}

// Only exact retained index bytes are served; absent native child blobs are not
// invented. Real cosign signs the aggregate without recursive child traversal.
func hostedRetainedIndexRegistry(t *testing.T, raw []byte) name.Digest {
	t.Helper()

	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(raw))
	storage := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/fixture/image/manifests/"+digest {
			w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
			w.Header().Set("Docker-Content-Digest", digest)
			w.Header().Set("Content-Length", strconv.Itoa(len(raw)))

			if r.Method != http.MethodHead {
				_, _ = w.Write(raw)
			}

			return
		}

		storage.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	repo, err := name.NewRepository(strings.TrimPrefix(server.URL, "http://")+"/fixture/image", name.Insecure)
	require.NoError(t, err)

	return repo.Digest(digest)
}

func hostedTamperBundle(t *testing.T, body []byte) []byte {
	t.Helper()

	var bundle map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &bundle))

	var envelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(bundle["dsseEnvelope"], &envelope))

	var encoded string
	require.NoError(t, json.Unmarshal(envelope["payload"], &encoded))
	payload, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	envelope["payload"], err = json.Marshal(base64.StdEncoding.EncodeToString(append(payload, ' ')))
	require.NoError(t, err)
	bundle["dsseEnvelope"], err = json.Marshal(envelope)
	require.NoError(t, err)
	body, err = json.Marshal(bundle)
	require.NoError(t, err)

	return body
}
