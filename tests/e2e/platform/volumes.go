package platform

import (
	"context"
	"path/filepath"
	"strings"
)

const (
	// BackupSecret is the Secret tests/e2e/volume-values.yaml names, which the tests make.
	BackupSecret = "e2e-volume-backups" //nolint:gosec // The name of a Secret.
	// BackupAccessKey and BackupSecretKey open the run's S3 store outside the cluster.
	BackupAccessKey = sourceAccessKey
	BackupSecretKey = sourceSecretKey
)

// setupVolumeDriver installs the storage driver of volumes and the snapshot API.
func (p *Platform) setupVolumeDriver(ctx context.Context) error {
	module, err := p.Command(ctx, "go", "-C", filepath.Join(p.root, "controller"), "list", "-m", "-f", "{{.Dir}}",
		"github.com/kubernetes-csi/external-snapshotter/client/v8")
	if err != nil {
		return err
	}
	if _, err = p.Kubectl(ctx, "apply", "--server-side", "-k",
		filepath.Join(strings.TrimSpace(module), "config", "crd")); err != nil {
		return err
	}
	if _, err = p.Kubectl(ctx, "apply", "-f",
		filepath.Join(p.root, "tests", "e2e", "fixtures", "volumes", "driver.yaml")); err != nil {
		return err
	}
	return p.WaitDeployments(ctx, "e2e-volumes", "app.kubernetes.io/name=driver", rolloutTimeout)
}
