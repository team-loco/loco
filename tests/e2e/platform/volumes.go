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

// volumeFilesystem gives the disks a filesystem of their own, which a snapshot can freeze. The node's /dev lacks the
// loop devices that were added after the node started.
const volumeFilesystem = `
! mountpoint -q /var/lib/csi-hostpath-data || exit 0
truncate -s 20G /var/lib/csi-hostpath.img
mkfs.ext4 -q /var/lib/csi-hostpath.img
loop=$(losetup --find | cut -d' ' -f1)
[ -e "$loop" ] || mknod "$loop" b 7 "${loop#/dev/loop}"
losetup "$loop" /var/lib/csi-hostpath.img
mkdir -p /var/lib/csi-hostpath-data
mount -o noatime "$loop" /var/lib/csi-hostpath-data`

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
	if _, err = p.Command(ctx, "docker", "exec", p.Node(), "sh", "-ec", volumeFilesystem); err != nil {
		return err
	}
	if _, err = p.Kubectl(ctx, "apply", "-f",
		filepath.Join(p.root, "tests", "e2e", "fixtures", "volumes", "driver.yaml")); err != nil {
		return err
	}
	return p.WaitDeployments(ctx, "e2e-volumes", "app.kubernetes.io/name=driver", rolloutTimeout)
}
