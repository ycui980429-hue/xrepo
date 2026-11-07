package api

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xrepo/xrepo/internal/oci"
	"github.com/xrepo/xrepo/internal/pkg/hashx"
)

// buildArchivePayload 构造测试用 OCI Layout tar 归档字节。
func buildArchivePayload(t *testing.T, repository, tag string) []byte {
	t.Helper()

	layer := []byte("api-test-layer-" + repository)
	layerDigest, _ := hashx.FromBytes(hashx.SHA256, layer)

	configJson, _ := json.Marshal(map[string]any{
		"architecture": "amd64",
		"os":           "linux",
		"created":      "2024-06-01T10:00:00Z",
	})
	configDigest, _ := hashx.FromBytes(hashx.SHA256, configJson)

	manifest := oci.Manifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIManifest,
		Config: oci.Descriptor{
			MediaType: oci.MediaTypeOCIConfig,
			Digest:    configDigest,
			Size:      int64(len(configJson)),
		},
		Layers: []oci.Descriptor{{
			MediaType: oci.MediaTypeOCILayer,
			Digest:    layerDigest,
			Size:      int64(len(layer)),
		}},
	}
	manifestRaw, _ := json.Marshal(manifest)
	manifestDigest, _ := hashx.FromBytes(hashx.SHA256, manifestRaw)

	index := oci.Index{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIIndex,
		Manifests: []oci.Descriptor{{
			MediaType: oci.MediaTypeOCIManifest,
			Digest:    manifestDigest,
			Size:      int64(len(manifestRaw)),
			Annotations: map[string]string{
				"org.opencontainers.image.ref.name": tag,
				"io.xrepo.repository":               repository,
				"io.xrepo.tag":                      tag,
			},
		}},
	}
	indexRaw, _ := json.Marshal(index)

	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	writeEntry := func(name string, content []byte) {
		if err := writer.WriteHeader(&tar.Header{
			Name: name, Mode: 0o640, Size: int64(len(content)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("写归档头失败: %v", err)
		}
		if _, err := writer.Write(content); err != nil {
			t.Fatalf("写归档内容失败: %v", err)
		}
	}
	blobPath := func(digest string) string {
		parts := strings.SplitN(digest, ":", 2)
		return "blobs/" + parts[0] + "/" + parts[1]
	}

	writeEntry("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	writeEntry("index.json", indexRaw)
	writeEntry(blobPath(manifestDigest), manifestRaw)
	writeEntry(blobPath(configDigest), configJson)
	writeEntry(blobPath(layerDigest), layer)
	_ = writer.Close()

	return buffer.Bytes()
}
