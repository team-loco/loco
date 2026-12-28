package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestChangedFilesIgnoresMetadataAndCompression(t *testing.T) {
	t.Parallel()
	input := map[string][]byte{"a.txt": []byte("alpha"), "nested/b.txt": []byte("beta")}
	data := mustArchive(t, input)
	require.Equal(t, data, mustArchive(t, input))
	var repackaged bytes.Buffer
	gz, err := gzip.NewWriterLevel(&repackaged, gzip.BestSpeed)
	require.NoError(t, err)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "nested/", Typeflag: tar.TypeDir, Mode: 0o755}))
	for _, name := range []string{"nested/b.txt", "a.txt"} {
		header := &tar.Header{Name: name, Mode: 0o600, Size: int64(len(input[name])), ModTime: time.Unix(1, 0)}
		require.NoError(t, tw.WriteHeader(header))
		_, err = tw.Write(input[name])
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	changed, err := changedFiles(data, repackaged.Bytes())
	require.NoError(t, err)
	require.Empty(t, changed)
}

func TestCanonicalJSONSortsKeysAndEscapesNonASCII(t *testing.T) {
	t.Parallel()
	want := []byte(`{"a":"<&>\u00e9\ud83d\ude80","z":1}`)
	got := encoded(struct {
		Z int    `json:"z"`
		A string `json:"a"`
	}{1, "<&>é🚀"})
	require.True(t, bytes.Equal(want, got), "canonical JSON differs: want %q, got %q", want, got)
}

func TestVersionFormat(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v0.1.0", "1.2", "1.02.0", "1.2.3-beta.1", "1.2.3-rc.01", "1.2.3+build"} {
		require.Error(t, validateVersion(version))
	}
}

func TestGatewayCRDsHoldsOnlyCRDs(t *testing.T) {
	t.Parallel()
	input, err := archive(
		map[string][]byte{
			"chart/crds/crds/gateway.yaml": []byte("kind: CustomResourceDefinition"),
			"chart/templates/ignored.yaml": []byte("ignored"),
		},
	)
	require.NoError(t, err)
	data, err := gatewayCRDs(input)
	require.NoError(t, err)
	output, err := archiveFiles(data)
	require.NoError(t, err)
	require.Equal(t, map[string][]byte{"gateway.yaml": []byte("kind: CustomResourceDefinition")}, output)
	_, err = gatewayCRDs(mustArchive(t, map[string][]byte{"chart/templates/ignored.yaml": []byte("ignored")}))
	require.ErrorContains(t, err, "contains no CRDs")
}

func mustArchive(t *testing.T, input map[string][]byte) []byte {
	t.Helper()
	data, err := archive(input)
	require.NoError(t, err)
	return data
}
