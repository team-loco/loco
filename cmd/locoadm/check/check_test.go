package check

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestKubeContextNeedsOneClustersDirectory(t *testing.T) {
	t.Parallel()
	command := Command()
	command.SetArgs([]string{filepath.Join("..", "..", "..", "examples", "gitops"), "--kube-context", "unused"})
	require.ErrorContains(t, command.Execute(),
		"holds the settings of more than one cluster: control-plane, worker; with --kube-context")
}
