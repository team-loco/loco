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

	corev1 "k8s.io/api/core/v1"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const (
	// volumeCopyTimeout covers a snapshot, a clone, the copy's pod and its upload of a small disk.
	volumeCopyTimeout = 5 * time.Minute
	encryptionKey     = "e2e-encryption-key"
	// copyNamespace is where the worker chart lets copies run.
	copyNamespace = "loco-volume-copies"
	// madeUpCopy is the ID of a copy the store does not hold.
	madeUpCopy     = "0000000000000000000000000000000000000000000000000000000000000000"
	volumeTestName = "files"
	// volumeTestUser owns the written files, which the copy's container has to read all the same.
	volumeTestUser = 999
)

var (
	errNoCopy       = errors.New("the volume has no such copy yet")
	errNoFailure    = errors.New("the volume reports no failed copy yet")
	errVolumeLeft   = errors.New("the deleted volume is still there")
	errCopyLeftover = errors.New("the copy left objects on the cluster")
)

// TestAVolumeIsCopiedToBackupStorage checks the copies of a volume a pod is writing to, what the volume says
// when the store refuses its keys, a copy someone asks for, and that nothing of a copy stays on the cluster.
func TestAVolumeIsCopiedToBackupStorage(t *testing.T) {
	w := p.NewTenant(t)
	created, err := p.User.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
		WorkspaceId:   w.ID,
		EnvironmentId: w.EnvironmentID,
		Name:          volumeTestName,
		Type:          resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{
			Volume: &deploymentv1.VolumeSpec{Region: p.Region, SizeGib: 1},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	v := &backedUpVolume{w: w, id: created.GetResourceId(), phases: map[string]bool{}}
	t.Cleanup(func() {
		if t.Failed() {
			p.LogKubectl(t, "-n "+copyNamespace+" get jobs,pods,pvc,volumesnapshots,volumesnapshotcontents -o wide",
				"-n "+p.Namespace+" logs deployment/loco-controller --tail=100",
				"-n "+copyNamespace+" get events --sort-by=.metadata.creationTimestamp",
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
	if !strings.Contains(backups.Failure.Reason, "backup storage refused the backup") {
		t.Fatalf("reason = %q", backups.Failure.Reason)
	}

	setBackupKeys(t, platform.BackupSecretKey)
	v.makeDue(t)
	first := v.awaitCopy(t)
	if first.SizeBytes < 50<<20 {
		t.Fatalf("copy = %+v, want the size of its files", first)
	}
	v.awaitCleanup(t)
	v.expectFiles(t, first.ID, "first")
	v.exec(t, "echo second > /data/rows")
	v.makeDue(t)
	second := v.awaitCopy(t)
	v.awaitCleanup(t)
	// The second daily copy of a day takes the place of the first.
	if stored := v.expectFiles(t, second.ID, "second"); stored != second.ID {
		t.Errorf("the store holds the copies %q, want only %s", stored, second.ID)
	}
	v.exec(t, "echo third > /data/rows")
	manual := v.backUpNow(t)
	v.awaitCleanup(t)
	stored := v.expectFiles(t, manual, "third")
	if !strings.Contains(stored, second.ID) || !strings.Contains(stored, manual) {
		t.Errorf("the store holds the copies %q, want the daily %s and the manual %s", stored, second.ID, manual)
	}
	secrets := p.MustKubectl(t, "-n", w.Namespace, "get", "secrets", "-o", "yaml")
	if strings.Contains(secrets, platform.BackupSecret) {
		t.Fatal("the keys of the backup storage are in the customer's namespace")
	}
	v.deleteForGood(t)
	if left := v.storedCopies(t); left != "" {
		t.Errorf("the store still holds the deleted volume's copies %q", left)
	}
}

// backUpNow asks the API for a backup, waits until the API lists it beside the daily one, and returns its ID.
func (v *backedUpVolume) backUpNow(t *testing.T) string {
	t.Helper()
	request := &resourcev1.TriggerVolumeBackupRequest{ResourceId: v.id, EnvironmentId: v.w.EnvironmentID}
	if _, err := p.User.Resource.TriggerVolumeBackup(t.Context(), request); err != nil {
		t.Fatalf("ask for a backup: %v", err)
	}
	var made string
	platform.Eventually(t, volumeCopyTimeout, "the manual backup", func(ctx context.Context) error {
		listed, err := p.User.Resource.ListVolumeBackups(ctx, &resourcev1.ListVolumeBackupsRequest{
			ResourceId: v.id, EnvironmentId: v.w.EnvironmentID,
		})
		if err != nil {
			return err
		}
		backups := listed.GetBackups().GetBackups()
		if len(backups) != 2 || listed.GetRequestedAt() != nil {
			return fmt.Errorf("%w: %v", errNoCopy, listed)
		}
		if backups[0].GetManual() || !backups[1].GetManual() {
			t.Fatalf("backups = %v, want a daily one and then a manual one", backups)
		}
		made = backups[1].GetId()
		return nil
	})
	return made
}

// expectFiles restores a copy, compares it with the volume and returns the IDs of the copies in the store.
func (v *backedUpVolume) expectFiles(t *testing.T, id, rows string) string {
	t.Helper()
	restored := v.restore(t, id)
	blob := v.exec(t, "sha256sum < /data/blob")
	if restored["rows"] != rows || restored["blob"] != blob {
		t.Errorf(
			"copy %s holds rows %q and blob %q, want %q and %q",
			id,
			restored["rows"],
			restored["blob"],
			rows,
			blob,
		)
	}
	// The pod wrote a line a second while the copy ran, so the copy holds the log up to one moment.
	log := v.exec(t, "cat /data/log")
	if restored["log"] == "" || !strings.HasPrefix(log, restored["log"]) || log == restored["log"] {
		t.Errorf("copy %s holds the log %q, want the start of %q", id, restored["log"], log)
	}
	return restored["copies"]
}

// backedUpVolume is a volume with a pod that writes to it.
type backedUpVolume struct {
	w  *platform.Workspace
	id string
	// phases are the steps of the running copy the test has logged.
	phases map[string]bool
}

// deleteForGood deletes the volume and waits for the region to let it go, which the backups' finalizer holds.
func (v *backedUpVolume) deleteForGood(t *testing.T) {
	t.Helper()
	p.MustKubectl(t, "-n", v.w.Namespace, "delete", "pod", "writer")
	v.w.DeleteVolume(t, v.id, volumeTestName)
	awaitNoVolumes(t, v.w)
}

// awaitNoVolumes waits until the region has let go of every volume and disk of the workspace.
func awaitNoVolumes(t *testing.T, w *platform.Workspace) {
	t.Helper()
	platform.Eventually(t, volumeCopyTimeout, "the volume to go", func(ctx context.Context) error {
		left, err := p.Kubectl(ctx, "-n", w.Namespace, "get", "placement,pvc", "-o", "name", "--ignore-not-found")
		if err != nil {
			return err
		}
		if strings.TrimSpace(left) != "" {
			return fmt.Errorf("%w: %s", errVolumeLeft, left)
		}
		return nil
	})
}

func (v *backedUpVolume) exec(t *testing.T, script string) string {
	t.Helper()
	return strings.TrimSpace(p.MustKubectl(t, "-n", v.w.Namespace, "exec", "writer", "--", "sh", "-c", script))
}

// write keeps a pod writing to the volume, as a service would, after it stored content in /data/rows and 50 MiB
// in /data/blob.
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
      command:
        - sh
        - -ec
        - |
          umask 077
          dd if=/dev/urandom of=/data/blob bs=1M count=50
          echo %[4]s > /data/rows
          while true; do date >> /data/log; sleep 1; done
      readinessProbe: {exec: {command: [test, -s, /data/log]}, periodSeconds: 1}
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
	old := v1alpha1.VolumeCopy{ID: madeUpCopy, SizeBytes: 0}
	old.Time.Time = time.Now().Add(-48 * time.Hour)
	patch, err := json.Marshal(map[string]any{"status": map[string]any{
		"backups": map[string]any{"copies": []v1alpha1.VolumeCopy{old}, "failure": nil, "retryAt": nil},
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

// awaitCopy waits for the volume to list one copy, and not the one makeDue made up.
func (v *backedUpVolume) awaitCopy(t *testing.T) v1alpha1.VolumeCopy {
	t.Helper()
	var made v1alpha1.VolumeCopy
	platform.Eventually(t, volumeCopyTimeout, "a new copy", func(ctx context.Context) error {
		backups, err := v.backups(ctx)
		if err != nil {
			return err
		}
		if backups.Running != nil {
			v.logPhase(t, backups.Running)
		}
		if len(backups.Copies) != 1 || backups.Copies[0].ID == madeUpCopy {
			return fmt.Errorf("%w: %+v", errNoCopy, backups)
		}
		made = backups.Copies[0]
		return nil
	})
	return made
}

// logPhase logs how long each step of the running copy took to begin.
func (v *backedUpVolume) logPhase(t *testing.T, running *v1alpha1.RunningVolumeCopy) {
	t.Helper()
	step := string(running.Phase) + running.StartedAt.String()
	if !v.phases[step] {
		v.phases[step] = true
		t.Logf("%s began %s after the copy", running.Phase, running.PhaseAt.Sub(running.StartedAt.Time))
	}
}

// awaitCleanup waits for the copy to end and checks that it left nothing in either namespace.
func (v *backedUpVolume) awaitCleanup(t *testing.T) {
	t.Helper()
	var last *v1alpha1.RunningVolumeCopy
	defer func() {
		if last != nil {
			t.Logf("the copy ended %s after it began", time.Since(last.StartedAt.Time).Round(time.Second))
		}
	}()
	platform.Eventually(t, volumeCopyTimeout, "the copy's objects to go", func(ctx context.Context) error {
		backups, err := v.backups(ctx)
		if err != nil {
			return err
		}
		if backups.Running != nil {
			last = backups.Running
			v.logPhase(t, last)
		}
		left, err := p.Kubectl(ctx, "get", "jobs,secrets,pvc,volumesnapshots,volumesnapshotcontents", "-A",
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

// storedCopies is the IDs of the copies in the store.
func (v *backedUpVolume) storedCopies(t *testing.T) string {
	t.Helper()
	name := "copies-" + v.id[:8]
	p.DeleteOnCleanup(t, "-n", copyNamespace, "pod", name)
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
      command: [restic, --no-cache, list, snapshots]
      env: %s
`, name, copyNamespace, controllerImage(t), v.resticEnv(t)))
	p.MustKubectl(
		t,
		"-n",
		copyNamespace,
		"wait",
		"pod/"+name,
		"--for=jsonpath={.status.phase}=Succeeded",
		"--timeout=3m",
	)
	return strings.TrimSpace(p.MustKubectl(t, "-n", copyNamespace, "logs", name))
}

func controllerImage(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(p.MustKubectl(t, "-n", p.Namespace, "get", "deployment", "loco-controller",
		"-o", "jsonpath={.spec.template.spec.containers[0].image}"))
}

// resticEnv opens the volume's copies with the password an operator can derive from the installation's encryption key.
func (v *backedUpVolume) resticEnv(t *testing.T) string {
	t.Helper()
	repository := v.w.EnvironmentID + "/" + v.id
	key, err := hkdf.Key(sha256.New, []byte(encryptionKey), nil, repository, sha256.Size)
	if err != nil {
		t.Fatal(err)
	}
	env, err := json.Marshal([]corev1.EnvVar{
		{Name: "RESTIC_REPOSITORY", Value: "s3:" + p.S3Endpoint + "/volume-copies/" + repository},
		{Name: "RESTIC_PASSWORD", Value: hex.EncodeToString(key)},
		{Name: "AWS_ACCESS_KEY_ID", Value: platform.BackupAccessKey},
		{Name: "AWS_SECRET_ACCESS_KEY", Value: platform.BackupSecretKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(env)
}

// restore gets a copy back with restic and the password an operator can derive from the installation's encryption
// key. It returns the rows and the log, the checksum of the blob and the IDs of the copies in the store.
func (v *backedUpVolume) restore(t *testing.T, id string) map[string]string {
	t.Helper()
	image, env := controllerImage(t), v.resticEnv(t)
	name := "restore-" + id[:8]
	p.DeleteOnCleanup(t, "-n", copyNamespace, "pod", name)
	p.MustApply(t, fmt.Sprintf(`
apiVersion: v1
kind: Pod
metadata: {name: %s, namespace: %s}
spec:
  restartPolicy: Never
  securityContext: {runAsUser: 0, runAsGroup: 0, runAsNonRoot: false}
  initContainers:
    - name: restic
      image: %s
      imagePullPolicy: Never
      command: [restic, --no-cache, restore, %q, --target, /restored]
      env: %s
      volumeMounts: [{name: restored, mountPath: /restored}]
    - name: copies
      image: %s
      imagePullPolicy: Never
      command: [restic, --no-cache, list, snapshots]
      env: %s
  containers:
    - name: files
      image: %s
      command: [sleep, "600"]
      volumeMounts: [{name: restored, mountPath: /restored}]
  volumes: [{name: restored, emptyDir: {}}]
`, name, copyNamespace, image, id, env, image, env, p.PublicImage))
	p.MustKubectl(t, "-n", copyNamespace, "wait", "pod/"+name, "--for=condition=Ready", "--timeout=3m")
	files := map[string]string{
		"copies": strings.TrimSpace(p.MustKubectl(t, "-n", copyNamespace, "logs", name, "-c", "copies")),
	}
	for file, read := range map[string]string{"rows": "cat", "log": "cat", "blob": "sha256sum"} {
		files[file] = strings.TrimSpace(p.MustKubectl(t, "-n", copyNamespace, "exec", name, "-c", "files", "--",
			"sh", "-c", read+" < /restored/volume/data/"+file))
	}
	return files
}
