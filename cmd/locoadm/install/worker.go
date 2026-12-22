package install

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/install"
)

var errWorkerUnsupported = errors.New("installing a worker is not implemented")

// awaitControlPlane returns once the control plane on this cluster answers at its public address.
func awaitControlPlane(_ *cobra.Command, _ *install.Cluster, _ install.Directory) error {
	return errWorkerUnsupported
}

// registerWorker registers the cluster as name and delivers its join token.
func registerWorker(_ *cobra.Command, _ *install.Cluster, _ install.Directory, _ string) error {
	return errWorkerUnsupported
}
