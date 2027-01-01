package jobs

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const (
	// volumeCopyTimeout covers a snapshot, a clone, the copy's pod and its upload of a small disk.
	volumeCopyTimeout = 5 * time.Minute
	encryptionKey     = "e2e-encryption-key"
	// volumeTestUser owns the written files, which the copy's container has to read all the same.
	volumeTestUser = 999
)

var (
	errNoCopy       = errors.New("the volume has no such copy yet")
	errNoFailure    = errors.New("the volume reports no failed copy yet")
	errCopyLeftover = errors.New("the copy left objects on the cluster")
)

// TestAVolumeIsCopiedToBackupStorage checks the copies of a volume a pod is writing to, what the volume says
// when the store refuses its keys, and that nothing of a copy stays on the cluster.
func TestAVolumeIsCopiedToBackupStorage(t *testing.T) {
	w := p.NewTenant(t)
	created, err := p.User.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
		WorkspaceId:   w.ID,
		EnvironmentId: w.EnvironmentID,
		Name:          "files",
		Type:          resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{
			Volume: &deploymentv1.VolumeSpec{Region: p.Region, SizeGib: 1},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	v := &backedUpVolume{w: w, id: created.GetResourceId()}
	t.Cleanup(func() {
		if t.Failed() {
			p.LogKubectl(t, "-n "+p.Namespace+" get jobs,pods,pvc,volumesnapshots,volumesnapshotcontents -o wide",
				"-n "+p.Namespace+" logs deployment/loco-controller --tail=200",
				"-n "+p.Namespace+" get events --sort-by=.metadata.creationTimestamp",
				"-n e2e-volumes logs deployment/driver --all-containers --tail=100")
		}
	})
	v.write(t, "first")

	setBackupKeys(t, "wrong-secret")
	v.makeDue(t)
	platform.Eventually(t, volumeCopyTimeout, "a copy the store refuses", func(ctx context.Context) error {
		backups, statusErr := v.backups(ctx)
		if statusErr != nil {
			return statusErr
		}
		if backups.Failure == nil {
			return errNoFailure
		}
		return nil
	})
	v.awaitCleanup(t)
	backups, err := v.backups(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(backups.Failure.Reason, "backup storage refused the copy") {
		t.Fatalf("reason = %q", backups.Failure.Reason)
	}

	setBackupKeys(t, platform.BackupSecretKey)
	v.makeDue(t)
	first := v.awaitCopies(t, 1)[0]
	if first.SizeBytes < int64(len("first")) {
		t.Fatalf("copy = %+v, want the size of its files", first)
	}
	v.awaitCleanup(t)
	p.MustKubectl(t, "-n", w.Namespace, "exec", "writer", "--", "sh", "-c", "echo second > /data/rows")
	v.makeDue(t)
	copies := v.awaitCopies(t, 2)
	v.awaitCleanup(t)

	for i, want := range []string{"first", "second"} {
		if got := v.restored(t, copies[i].ID); got != want {
			t.Errorf("copy %d holds %q, want %q", i, got, want)
		}
	}
	secrets := p.MustKubectl(t, "-n", w.Namespace, "get", "secrets", "-o", "yaml")
	if strings.Contains(secrets, platform.BackupSecret) {
		t.Fatal("the keys of the backup storage are in the customer's namespace")
	}
}

// backedUpVolume is a volume with a pod that writes to it.
type backedUpVolume struct {
	w  *platform.Workspace
	id string
}

// write keeps a pod writing to the volume, as a service would, after it stored content in /data/rows.
func (v *backedUpVolume) write(t *testing.T, content string) {
	t.Helper()
	claim := v1alpha1.VolumeClaimName(v.id)
	platform.Eventually(t, volumeCopyTimeout, "the volume's claim", func(ctx context.Context) error {
		_, err := p.Kubectl(ctx, "-n", v.w.Namespace, "get", "pvc", claim)
		return err
	})
	p.MustApply(t, fmt.Sprintf(`
apiVersion: v1
kind: Pod
metadata: {name: writer, namespace: %s}
spec:
  hostUsers: false
  terminationGracePeriodSeconds: 1
  securityContext:
    {runAsUser: %[2]d, runAsGroup: %[2]d, runAsNonRoot: true, fsGroup: %[2]d, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: writer
      image: %[3]s
      command: [sh, -ec, "umask 077; echo %[4]s > /data/rows; while true; do date >> /data/log; sleep 1; done"]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
      resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {cpu: 100m, memory: 64Mi}}
      volumeMounts: [{name: volume, mountPath: /data, subPath: data}]
  volumes: [{name: volume, persistentVolumeClaim: {claimName: %[5]s}}]
`, v.w.Namespace, volumeTestUser, p.PublicImage, content, claim))
	p.MustKubectl(t, "-n", v.w.Namespace, "wait", "pod/writer", "--for=condition=Ready", "--timeout=3m")
}

func setBackupKeys(t *testing.T, secretKey string) {
	t.Helper()
	p.MustApply(t, fmt.Sprintf(`
apiVersion: v1
kind: Secret
metadata: {name: %s, namespace: %s}
stringData: {accessKey: %q, secretKey: %q, encryptionKey: %q}
`, platform.BackupSecret, p.Namespace, platform.BackupAccessKey, secretKey, encryptionKey))
}

// makeDue gives the volume an old newest copy, so its slot of today has passed, and restarts the controller,
// which waits for the slot it computed before.
func (v *backedUpVolume) makeDue(t *testing.T) {
	t.Helper()
	old := v1alpha1.VolumeCopy{ID: "old", SizeBytes: 0}
	old.Time.Time = time.Now().Add(-48 * time.Hour)
	patch, err := json.Marshal(map[string]any{"status": map[string]any{
		"backups": map[string]any{"copies": []v1alpha1.VolumeCopy{old}, "failure": nil},
	}})
	if err != nil {
		t.Fatal(err)
	}
	p.MustKubectl(t, "-n", v.w.Namespace, "patch", "placement", v1alpha1.PlacementName(v.id),
		"--subresource=status", "--type=merge", "-p", string(patch))
	p.MustKubectl(t, "-n", p.Namespace, "rollout", "restart", "deployment/loco-controller")
	p.MustKubectl(t, "-n", p.Namespace, "rollout", "status", "deployment/loco-controller", "--timeout=3m")
}

func (v *backedUpVolume) backups(ctx context.Context) (v1alpha1.VolumeBackupStatus, error) {
	var placement v1alpha1.Placement
	if err := p.Get(ctx, &placement, "-n", v.w.Namespace, "placement", v1alpha1.PlacementName(v.id)); err != nil {
		return v1alpha1.VolumeBackupStatus{}, err
	}
	if placement.Status.Backups == nil {
		return v1alpha1.VolumeBackupStatus{}, nil
	}
	return *placement.Status.Backups, nil
}

// awaitCopies waits for the store's own list to replace the old copy makeDue made up.
func (v *backedUpVolume) awaitCopies(t *testing.T, count int) []v1alpha1.VolumeCopy {
	t.Helper()
	var copies []v1alpha1.VolumeCopy
	platform.Eventually(t, volumeCopyTimeout, fmt.Sprintf("%d copies", count), func(ctx context.Context) error {
		backups, err := v.backups(ctx)
		if err != nil {
			return err
		}
		copies = backups.Copies
		if len(copies) != count || copies[0].ID == "old" {
			return fmt.Errorf("%w: %+v", errNoCopy, backups)
		}
		return nil
	})
	return copies
}

// awaitCleanup waits for the copy to end and checks that it left nothing in either namespace.
func (v *backedUpVolume) awaitCleanup(t *testing.T) {
	t.Helper()
	platform.Eventually(t, volumeCopyTimeout, "the copy's objects to go", func(ctx context.Context) error {
		backups, err := v.backups(ctx)
		if err != nil {
			return err
		}
		left, err := p.Kubectl(ctx, "get", "jobs,pvc,volumesnapshots,volumesnapshotcontents", "-A",
			"-l", "app.kubernetes.io/component=volume-copy", "-o", "name")
		if err != nil {
			return err
		}
		if backups.Running != nil || strings.TrimSpace(left) != "" {
			return fmt.Errorf("%w: %v %s", errCopyLeftover, backups.Running, left)
		}
		return nil
	})
}

// restored reads /data/rows of a copy with restic and the password an operator can derive from the
// installation's encryption key.
func (v *backedUpVolume) restored(t *testing.T, id string) string {
	t.Helper()
	repository := v.w.EnvironmentID + "/" + v.id
	key, err := hkdf.Key(sha256.New, []byte(encryptionKey), nil, repository, sha256.Size)
	if err != nil {
		t.Fatal(err)
	}
	image := strings.TrimSpace(p.MustKubectl(t, "-n", p.Namespace, "get", "deployment", "loco-controller",
		"-o", "jsonpath={.spec.template.spec.containers[0].image}"))
	name := "restore-" + id[:8]
	p.DeleteOnCleanup(t, "-n", p.Namespace, "pod", name)
	p.MustApply(t, fmt.Sprintf(`
apiVersion: v1
kind: Pod
metadata: {name: %s, namespace: %s}
spec:
  restartPolicy: Never
  containers:
    - name: restic
      image: %s
      imagePullPolicy: Never
      command: [restic, --no-cache, --quiet, dump, %q, /volume/data/rows]
      env:
        - {name: RESTIC_REPOSITORY, value: %q}
        - {name: RESTIC_PASSWORD, value: %q}
        - {name: AWS_ACCESS_KEY_ID, value: %q}
        - {name: AWS_SECRET_ACCESS_KEY, value: %q}
`, name, p.Namespace, image, id, "s3:"+p.S3Endpoint+"/volume-copies/"+repository, hex.EncodeToString(key),
		platform.BackupAccessKey, platform.BackupSecretKey))
	p.MustKubectl(t, "-n", p.Namespace, "wait", "pod/"+name,
		"--for=jsonpath={.status.phase}=Succeeded", "--timeout=3m")
	return strings.TrimSpace(p.MustKubectl(t, "-n", p.Namespace, "logs", name))
}
