package check

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ociname "github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/stretchr/testify/require"

	"github.com/team-loco/loco/cmd/internal/starter"
	"github.com/team-loco/loco/internal/platformrelease"
)

const releaseVersion = "1.0.0"

func TestKubeContextNeedsOneClustersDirectory(t *testing.T) {
	t.Parallel()
	command := Command()
	command.SetArgs([]string{filepath.Join("..", "..", "..", "examples", "gitops"), "--kube-context", "unused"})
	require.ErrorContains(t, command.Execute(),
		"holds the settings of more than one cluster: control-plane, worker; with --kube-context")
}

func TestCheckNamesTheDirectoriesItFoundNothingIn(t *testing.T) {
	t.Parallel()
	release := writeRelease(t)
	output := filepath.Join(t.TempDir(), "loco")
	require.NoError(t, starter.Init(starter.Options{Output: output}))
	single := filepath.Join(t.TempDir(), "loco")
	require.NoError(t, starter.Init(starter.Options{Output: single, SingleCluster: true, Name: "west"}))
	for directory, want := range map[string]string{
		output:                        "No problems found in control-plane, worker for Loco 1.0.0\n",
		filepath.Join(single, "west"): "No problems found in " + filepath.Join(single, "west") + " for Loco 1.0.0\n",
	} {
		fillIn(t, directory)
		var out bytes.Buffer
		command := Command()
		command.SetOut(&out)
		command.SetArgs([]string{directory, "--release", release})
		require.NoError(t, command.Execute())
		require.Equal(t, want, out.String())
	}
}

// fillIn sets every setting locoadm init leaves for the operator in the files under directory.
func fillIn(t *testing.T, directory string) {
	t.Helper()
	replacer := strings.NewReplacer("example.com", "loco.test", "PASSWORD", "hunter2", "CLIENT_ID", "loco",
		`region: ""`, "region: us-ca-1",
		"solvers: []", "solvers: [{dns01: {webhook: {groupName: acme.test, solverName: check}}}]")
	for _, pattern := range []string{"*.yaml", "*/*.yaml", "*/*/*.yaml"} {
		files, err := filepath.Glob(filepath.Join(directory, pattern))
		require.NoError(t, err)
		for _, file := range files {
			data, err := os.ReadFile(file)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(file, []byte(replacer.Replace(string(data))), 0600))
		}
	}
}

// writeRelease publishes a chart for each chart of a release, which renders nothing, and writes its release.json.
func writeRelease(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	artifacts := map[string]string{platformrelease.GatewayCRDs: push(t, server, platformrelease.GatewayCRDs, nil)}
	for _, chart := range platformrelease.Charts {
		artifacts[chart.Artifact] = push(t, server, chart.Artifact, map[string]string{
			chart.Release + "/Chart.yaml":  "apiVersion: v2\nname: " + chart.Release + "\nversion: 1.0.0\n",
			chart.Release + "/values.yaml": "{}",
		})
	}
	data, err := json.Marshal(map[string]any{"version": releaseVersion, "artifacts": artifacts})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "release.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	return path
}

// push publishes files as the gzipped tar archive in the only layer of an artifact, and returns its reference.
func push(t *testing.T, server *httptest.Server, artifact string, files map[string]string) string {
	t.Helper()
	var data bytes.Buffer
	compressed := gzip.NewWriter(&data)
	writer := tar.NewWriter(compressed)
	for file, content := range files {
		require.NoError(t, writer.WriteHeader(&tar.Header{Name: file, Mode: 0600, Size: int64(len(content))}))
		_, err := writer.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	require.NoError(t, compressed.Close())
	image, err := mutate.AppendLayers(empty.Image,
		static.NewLayer(data.Bytes(), types.MediaType("application/vnd.oci.image.layer.v1.tar+gzip")))
	require.NoError(t, err)
	repository, err := ociname.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/" + artifact)
	require.NoError(t, err)
	digest, err := image.Digest()
	require.NoError(t, err)
	reference := repository.Digest(digest.String())
	require.NoError(t, remote.Write(reference, image))
	return reference.String()
}
