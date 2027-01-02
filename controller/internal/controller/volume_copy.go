package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/controller/internal/managed"
	"github.com/team-loco/loco/controller/internal/volumecopy"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	componentVolumeCopy = "volume-copy"
	labelVolumeTask     = "loco.io/volume-task"
	volumeCopyPrefix    = "volume-copy-"
	// volumeCopyNamespace holds the temporary disks and the Jobs. charts/loco-worker makes it.
	volumeCopyNamespace  = "loco-volume-copies"
	volumeCopyAccount    = "loco-volume-copy"
	volumeCopySource     = "/volume"
	volumeCopyScratch    = "/scratch"
	volumeCopyScratchDir = "scratch"
	// volumeCopyScratchSize holds restic's list of what the store has, which grows with the number of files. The
	// kubelet stops a copy that needs more.
	volumeCopyScratchSize = "5Gi"
	volumeCopyPassword    = "password"
	snapshotKind          = "VolumeSnapshot"
)

// sourceDisk is the disk a copy is made of.
type sourceDisk struct {
	claim *corev1.PersistentVolumeClaim
	// affinity selects the nodes that reach the disk, nil when every node does.
	affinity *corev1.NodeSelector
	driver   string
}

// volumeCopyName names everything a copy makes. Only one copy of a volume runs at a time.
func volumeCopyName(app *locov1alpha1.Placement) string { return volumeCopyPrefix + string(app.UID) }

// sourceDisk is the volume's disk, nil while it has none.
func (r *VolumeBackupReconciler) sourceDisk(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (*sourceDisk, error) {
	claim := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{Namespace: app.Namespace, Name: locov1alpha1.VolumeClaimName(app.Spec.ResourceID)}
	err := r.APIReader.Get(ctx, key, claim)
	if client.IgnoreNotFound(err) != nil {
		return nil, fmt.Errorf("get claim %s: %w", key, err)
	}
	if claim.Status.Phase != corev1.ClaimBound || !claim.DeletionTimestamp.IsZero() {
		return nil, nil //nolint:nilnil // A volume without a disk has nothing to copy.
	}
	disk := &corev1.PersistentVolume{}
	if err = r.APIReader.Get(ctx, client.ObjectKey{Name: claim.Spec.VolumeName}, disk); err != nil {
		return nil, fmt.Errorf("get disk %s: %w", claim.Spec.VolumeName, err)
	}
	source := &sourceDisk{claim: claim}
	if disk.Spec.CSI != nil {
		source.driver = disk.Spec.CSI.Driver
	}
	if disk.Spec.NodeAffinity != nil {
		source.affinity = disk.Spec.NodeAffinity.Required
	}
	return source, nil
}

// cloneDisk makes a temporary disk in Loco's namespace for copies with the volume's content, and reports true once the
// disk is there and the snapshots it came from are gone.
func (r *VolumeBackupReconciler) cloneDisk(ctx context.Context, app *locov1alpha1.Placement) (bool, error) {
	claim := &corev1.PersistentVolumeClaim{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: volumeCopyNamespace, Name: volumeCopyName(app)}, claim)
	switch {
	case apierrors.IsNotFound(err):
		return false, r.createClone(ctx, app)
	case err != nil:
		return false, fmt.Errorf("get the temporary claim: %w", err)
	case claim.Status.Phase == corev1.ClaimBound:
		// Some drivers refuse to grow a disk that has a snapshot.
		left, removeErr := r.remove(ctx, snapshotObjects(app)...)
		return len(left) == 0, removeErr
	case runningCopy(app).Node == "":
		// A class that waits for a first consumer makes the disk once the Job's pod has a node.
		_, err = r.runTask(ctx, app, volumecopy.TaskCopy)
		return false, err
	case claim.Annotations[annotationSelectedNode] == "":
		// The provisioner takes the node away after some failures, for the scheduler to choose again.
		original := claim.DeepCopy()
		metav1.SetMetaDataAnnotation(&claim.ObjectMeta, annotationSelectedNode, runningCopy(app).Node)
		if err = r.Patch(ctx, claim, client.MergeFrom(original)); err != nil {
			return false, fmt.Errorf("patch the temporary claim: %w", err)
		}
	}
	return false, nil
}

// cloneFailure is what the cluster has reported for volumeSnapshotFailing about a snapshot or the temporary disk, ""
// for none.
func (r *VolumeBackupReconciler) cloneFailure(ctx context.Context, app *locov1alpha1.Placement) (string, error) {
	failure, err := r.snapshotFailure(ctx, app)
	if err != nil {
		return "", err
	}
	now := r.Clock.Now()
	if failure != "" {
		if now.Sub(runningCopy(app).FailingAt.Time) <= volumeSnapshotFailing {
			return "", nil
		}
		return failure, nil
	}
	if now.Sub(runningCopy(app).PhaseAt.Time) <= volumeSnapshotFailing {
		return "", nil
	}
	claim := &corev1.PersistentVolumeClaim{}
	err = r.APIReader.Get(ctx, client.ObjectKey{Namespace: volumeCopyNamespace, Name: volumeCopyName(app)}, claim)
	if err != nil {
		return "", client.IgnoreNotFound(err) //nolint:wrapcheck // The reconciler's own read.
	}
	failure, since, err := claimFailure(ctx, r.APIReader, now, claim, reasonProvisioningFailed)
	if err != nil {
		return "", err
	}
	if !driverFailed(failure) || now.Sub(since) <= volumeSnapshotFailing {
		return "", nil
	}
	return failure, nil
}

// snapshotFailure is what the driver last said about a snapshot it fails to make, "" for none. It records when the
// failures began: a driver can say something else at every try, which renews the time beside its words.
func (r *VolumeBackupReconciler) snapshotFailure(ctx context.Context, app *locov1alpha1.Placement) (string, error) {
	failure := ""
	for _, namespace := range []string{app.Namespace, volumeCopyNamespace} {
		snapshot := &snapshotv1.VolumeSnapshot{}
		err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: volumeCopyName(app)}, snapshot)
		if client.IgnoreNotFound(err) != nil {
			return "", fmt.Errorf("get a copy's snapshot: %w", err)
		}
		reported := ptr.Deref(ptr.Deref(snapshot.Status, snapshotv1.VolumeSnapshotStatus{}).Error,
			snapshotv1.VolumeSnapshotError{})
		if message := ptr.Deref(reported.Message, ""); driverFailed(message) {
			failure = message
		}
	}
	if (failure != "") == (runningCopy(app).FailingAt != nil) {
		return failure, nil
	}
	return failure, r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Running.FailingAt = nil
		if failure != "" {
			backups.Running.FailingAt = &metav1.Time{Time: r.Clock.Now()}
		}
	})
}

// driverFailed is whether a driver's words are a failure. The status codes of a call that goes on in the background
// are none.
func driverFailed(message string) bool {
	goesOn := slices.ContainsFunc([]string{"DeadlineExceeded", "Aborted", "Canceled", "Unavailable"},
		func(code string) bool { return strings.Contains(message, code) })
	return message != "" && !goesOn
}

// createClone takes the next step towards the temporary claim.
func (r *VolumeBackupReconciler) createClone(ctx context.Context, app *locov1alpha1.Placement) error {
	source, err := r.sourceDisk(ctx, app)
	if err != nil || source == nil {
		return err
	}
	snapshot := &snapshotv1.VolumeSnapshot{}
	snapshot.Namespace, snapshot.Name = app.Namespace, volumeCopyName(app)
	snapshot.Labels = copyLabels()
	snapshot.Spec = snapshotv1.VolumeSnapshotSpec{
		Source:                  snapshotv1.VolumeSnapshotSource{PersistentVolumeClaimName: &source.claim.Name},
		VolumeSnapshotClassName: &r.Config.SnapshotClassName,
	}
	ready, err := r.ensureSnapshot(ctx, snapshot)
	if err != nil || !ready {
		return err
	}
	shared, err := r.shareSnapshot(ctx, app, snapshot)
	if err != nil || !shared {
		return err
	}

	size := *source.claim.Status.Capacity.Storage()
	if restored := snapshot.Status.RestoreSize; restored != nil && !restored.IsZero() {
		size = *restored
	}
	key := client.ObjectKey{Namespace: volumeCopyNamespace, Name: volumeCopyName(app)}
	claim := newClaim(key, ptr.Deref(source.claim.Spec.StorageClassName, ""), size)
	claim.Labels = copyLabels()
	if node := runningCopy(app).Node; node != "" {
		// The scheduler counts a clone as a whole new disk, which a node with enough room for it can lack.
		claim.Annotations = map[string]string{annotationSelectedNode: node}
	}
	claim.Spec.DataSource = &corev1.TypedLocalObjectReference{
		APIGroup: new(snapshotv1.GroupName), Kind: snapshotKind, Name: volumeCopyName(app),
	}
	if err = r.Create(ctx, claim); err != nil {
		return fmt.Errorf("create the temporary claim: %w", err)
	}
	return nil
}

// shareSnapshot gives the copies' namespace a second name for the customer's snapshot, so the disk made from it and
// the keys of the backup storage never meet in the customer's namespace.
func (r *VolumeBackupReconciler) shareSnapshot(
	ctx context.Context,
	app *locov1alpha1.Placement,
	snapshot *snapshotv1.VolumeSnapshot,
) (bool, error) {
	original := &snapshotv1.VolumeSnapshotContent{}
	name := ptr.Deref(snapshot.Status.BoundVolumeSnapshotContentName, "")
	if err := r.APIReader.Get(ctx, client.ObjectKey{Name: name}, original); err != nil {
		return false, fmt.Errorf("get snapshot content %s: %w", name, err)
	}
	if original.Status == nil || original.Status.SnapshotHandle == nil {
		return false, nil
	}
	content := &snapshotv1.VolumeSnapshotContent{}
	content.Name, content.Labels = volumeCopyName(app), copyLabels()
	content.Spec = snapshotv1.VolumeSnapshotContentSpec{
		VolumeSnapshotRef: corev1.ObjectReference{
			APIVersion: snapshotv1.SchemeGroupVersion.String(), Kind: snapshotKind,
			Namespace: volumeCopyNamespace, Name: volumeCopyName(app),
		},
		// The customer's own snapshot deletes what is on the disk.
		DeletionPolicy:          snapshotv1.VolumeSnapshotContentRetain,
		Driver:                  original.Spec.Driver,
		VolumeSnapshotClassName: original.Spec.VolumeSnapshotClassName,
		Source:                  snapshotv1.VolumeSnapshotContentSource{SnapshotHandle: original.Status.SnapshotHandle},
		SourceVolumeMode:        original.Spec.SourceVolumeMode,
	}
	err := r.Create(ctx, content)
	if client.IgnoreAlreadyExists(err) != nil {
		return false, fmt.Errorf("create snapshot content: %w", err)
	}
	shared := &snapshotv1.VolumeSnapshot{}
	shared.Namespace, shared.Name, shared.Labels = volumeCopyNamespace, volumeCopyName(app), copyLabels()
	shared.Spec = snapshotv1.VolumeSnapshotSpec{
		Source:                  snapshotv1.VolumeSnapshotSource{VolumeSnapshotContentName: &content.Name},
		VolumeSnapshotClassName: original.Spec.VolumeSnapshotClassName,
	}
	return r.ensureSnapshot(ctx, shared)
}

// ensureSnapshot creates the snapshot unless it exists, fills it in from the cluster and reports whether a disk
// can be made from it.
func (r *VolumeBackupReconciler) ensureSnapshot(
	ctx context.Context,
	snapshot *snapshotv1.VolumeSnapshot,
) (bool, error) {
	key := client.ObjectKeyFromObject(snapshot)
	existing := &snapshotv1.VolumeSnapshot{}
	err := r.APIReader.Get(ctx, key, existing)
	if apierrors.IsNotFound(err) {
		if err = r.Create(ctx, snapshot); err != nil {
			return false, fmt.Errorf("create snapshot %s: %w", key, err)
		}
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get snapshot %s: %w", key, err)
	}
	*snapshot = *existing
	status := ptr.Deref(snapshot.Status, snapshotv1.VolumeSnapshotStatus{})
	return ptr.Deref(status.ReadyToUse, false) && status.BoundVolumeSnapshotContentName != nil, nil
}

// snapshotProblem is what the cluster says about a temporary disk that did not appear, for the operator.
func (r *VolumeBackupReconciler) snapshotProblem(ctx context.Context, app *locov1alpha1.Placement) string {
	var found []string
	for _, namespace := range []string{app.Namespace, volumeCopyNamespace} {
		snapshot := &snapshotv1.VolumeSnapshot{}
		key := client.ObjectKey{Namespace: namespace, Name: volumeCopyName(app)}
		if err := r.APIReader.Get(ctx, key, snapshot); err != nil {
			found = append(found, err.Error())
			continue
		}
		status := ptr.Deref(snapshot.Status, snapshotv1.VolumeSnapshotStatus{})
		message := fmt.Sprintf("snapshot %s: ready %t", key, ptr.Deref(status.ReadyToUse, false))
		if status.Error != nil {
			message += ", " + ptr.Deref(status.Error.Message, "")
		}
		found = append(found, message)
	}
	claim := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{Namespace: volumeCopyNamespace, Name: volumeCopyName(app)}
	if err := r.APIReader.Get(ctx, key, claim); err != nil {
		found = append(found, err.Error())
	} else {
		found = append(found, fmt.Sprintf("claim %s: %s", key, claim.Status.Phase))
	}
	return strings.Join(found, "; ")
}

// copyRun is the state of a copy's Job.
type copyRun struct {
	// result is set once the Job has finished.
	result *volumecopy.Result
	// started is whether its container ran.
	started bool
	// detail is why the container does not run yet, for the operator.
	detail string
}

// runTask creates the task's Job unless it exists and reads how far it is.
func (r *VolumeBackupReconciler) runTask(
	ctx context.Context,
	app *locov1alpha1.Placement,
	task volumecopy.Task,
) (copyRun, error) {
	job := &batchv1.Job{}
	key := client.ObjectKey{Namespace: volumeCopyNamespace, Name: volumeCopyName(app)}
	err := r.APIReader.Get(ctx, key, job)
	if apierrors.IsNotFound(err) {
		built, buildErr := r.taskJob(ctx, app, task)
		if buildErr != nil {
			return copyRun{}, buildErr
		}
		if err = r.ensureKeys(ctx, app, task); err != nil {
			return copyRun{}, err
		}
		if err = r.Create(ctx, built); err != nil {
			return copyRun{}, fmt.Errorf("create job %s: %w", key, err)
		}
		return copyRun{}, nil
	}
	if err != nil {
		return copyRun{}, fmt.Errorf("get job %s: %w", key, err)
	}
	var pods corev1.PodList
	if err = r.APIReader.List(ctx, &pods, client.InNamespace(key.Namespace),
		client.MatchingLabels{batchv1.JobNameLabel: key.Name}); err != nil {
		return copyRun{}, fmt.Errorf("list the pods of job %s: %w", key, err)
	}
	run := copyRun{detail: "the Job has no pod"}
	message := ""
	for i := range pods.Items {
		pod := &pods.Items[i]
		run.started = run.started || pod.Status.Phase != corev1.PodPending
		run.detail = podDetail(pod)
		for _, container := range pod.Status.ContainerStatuses {
			if container.State.Terminated != nil {
				message = container.State.Terminated.Message
				run.detail = container.State.Terminated.Reason + " " + pod.Status.Message
			}
		}
	}
	if !jobEnded(job) {
		return run, nil
	}
	result := &volumecopy.Result{}
	if err = json.Unmarshal([]byte(message), result); err != nil {
		result = &volumecopy.Result{Failure: volumecopy.FailureOther, Detail: "no result: " + run.detail}
	}
	run.result = result
	return run, nil
}

// ensureKeys gives the copy's pod the storage keys and the password of its own repository. The installation's
// encryption key, which opens every volume's copies, stays in Loco's namespace.
func (r *VolumeBackupReconciler) ensureKeys(
	ctx context.Context,
	app *locov1alpha1.Placement,
	task volumecopy.Task,
) error {
	installation := &corev1.Secret{}
	key := client.ObjectKey{Namespace: r.LocoNamespace, Name: r.Config.SecretName}
	if err := r.APIReader.Get(ctx, key, installation); err != nil {
		return fmt.Errorf("get secret %s: %w", key, err)
	}
	password, err := volumecopy.Password(string(installation.Data[backupEncryptionKey]), volumeRepository(app, task))
	if err != nil {
		return fmt.Errorf("make the password of a volume's copies: %w", err)
	}
	secret := &corev1.Secret{}
	secret.Namespace, secret.Name, secret.Labels = volumeCopyNamespace, volumeCopyName(app), copyLabels()
	secret.Data = map[string][]byte{
		backupAccessKey: installation.Data[backupAccessKey], backupSecretKey: installation.Data[backupSecretKey],
		volumeCopyPassword: []byte(password),
	}
	err = r.Create(ctx, secret)
	if client.IgnoreAlreadyExists(err) != nil {
		return fmt.Errorf("create secret %s: %w", secret.Name, err)
	}
	return nil
}

func podDetail(pod *corev1.Pod) string {
	for _, container := range pod.Status.ContainerStatuses {
		if waiting := container.State.Waiting; waiting != nil {
			return waiting.Reason + " " + waiting.Message
		}
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled && condition.Status != corev1.ConditionTrue {
			return condition.Message
		}
	}
	return string(pod.Status.Phase) + " " + pod.Status.Message
}

func jobEnded(job *batchv1.Job) bool {
	for _, condition := range job.Status.Conditions {
		ended := condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed
		if ended && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func (r *VolumeBackupReconciler) taskJob(
	ctx context.Context,
	app *locov1alpha1.Placement,
	task volumecopy.Task,
) (*batchv1.Job, error) {
	job := r.repositoryJob(app, task)
	switch task {
	case volumecopy.TaskPurge:
		return job, nil
	case volumecopy.TaskRestore:
		writeDisk(app, &job.Spec.Template.Spec)
		return job, nil
	case volumecopy.TaskPrune:
		listed := make([]string, 0, len(app.Status.Backups.Copies))
		for _, stored := range app.Status.Backups.Copies {
			listed = append(listed, stored.ID)
		}
		container := &job.Spec.Template.Spec.Containers[0]
		container.Env = append(container.Env,
			corev1.EnvVar{Name: volumecopy.EnvRemove, Value: strings.Join(runningCopy(app).Remove, ",")},
			corev1.EnvVar{Name: volumecopy.EnvKeep, Value: strings.Join(listed, ",")},
		)
		return job, nil
	case volumecopy.TaskCopy:
	}
	source, err := r.sourceDisk(ctx, app)
	if err != nil {
		return nil, err
	}
	readDisk(app, &job.Spec.Template.Spec)
	if source != nil && source.affinity != nil {
		job.Spec.Template.Spec.Affinity.NodeAffinity = &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: source.affinity,
		}
	}
	return job, nil
}

// readDisk gives the pod the temporary disk and the time of its content.
func readDisk(app *locov1alpha1.Placement, pod *corev1.PodSpec) {
	// Reads files of any user. Pod Security's baseline level allows it; the mount is read-only.
	container := mountDisk(app, pod, "DAC_OVERRIDE")
	container.Env = append(container.Env,
		corev1.EnvVar{Name: volumecopy.EnvTime, Value: runningCopy(app).StartedAt.UTC().Format(time.RFC3339)},
		corev1.EnvVar{Name: volumecopy.EnvSince, Value: app.CreationTimestamp.UTC().Format(time.RFC3339)},
	)
	if runningCopy(app).RequestedAt != nil {
		container.Env = append(container.Env, corev1.EnvVar{Name: volumecopy.EnvManual, Value: "true"})
	}
	// The node mounts the disk writable, which ext4 and XFS need to replay their journals.
	container.VolumeMounts[len(container.VolumeMounts)-1].ReadOnly = true
	// Admission keeps copies apart only for disks that one node reaches.
	pod.Affinity = &corev1.Affinity{
		PodAntiAffinity: &corev1.PodAntiAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
				LabelSelector: &metav1.LabelSelector{MatchLabels: taskLabels(volumecopy.TaskCopy)},
				TopologyKey:   corev1.LabelHostname,
			}},
		},
	}
}

// writeDisk gives the pod the disk to restore to and the copy to write.
func writeDisk(app *locov1alpha1.Placement, pod *corev1.PodSpec) {
	// Writes files of any user with their owners, modes and capabilities. Pod Security's baseline level allows it.
	container := mountDisk(app, pod, "DAC_OVERRIDE", "CHOWN", "FOWNER", "FSETID", "SETFCAP")
	// A disk that only this node reaches keeps the volume's apps here for good.
	pod.NodeSelector = platformNodes(app.Spec.VolumeSpec.RestoreFrom.Platform)
	container.Env = append(container.Env,
		corev1.EnvVar{Name: volumecopy.EnvCopy, Value: app.Spec.VolumeSpec.RestoreFrom.BackupID},
	)
}

func mountDisk(
	app *locov1alpha1.Placement,
	pod *corev1.PodSpec,
	capabilities ...corev1.Capability,
) *corev1.Container {
	container := &pod.Containers[0]
	container.SecurityContext.Capabilities.Add = capabilities
	container.Env = append(container.Env, corev1.EnvVar{Name: volumecopy.EnvSource, Value: volumeCopySource})
	container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{
		Name: volumeName, MountPath: volumeCopySource,
	})
	pod.Volumes = append(pod.Volumes, corev1.Volume{
		Name:                  volumeName,
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: volumeCopyName(app)},
	})
	return container
}

// repositoryJob runs the task with nothing but the volume's repository.
func (r *VolumeBackupReconciler) repositoryJob(app *locov1alpha1.Placement, task volumecopy.Task) *batchv1.Job {
	fromSecret := func(variable, key string) corev1.EnvVar {
		return corev1.EnvVar{Name: variable, ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{Name: volumeCopyName(app), Key: key},
		}}
	}
	store := "s3:" + strings.TrimSuffix(r.Config.Endpoint, "/") + "/" + r.Config.Bucket
	container := corev1.Container{
		Name: componentVolumeCopy, Image: r.Config.Image,
		Command:   []string{"/manager", volumecopy.Command, string(task)},
		Resources: r.Config.Resources,
		Env: []corev1.EnvVar{
			{Name: volumecopy.EnvStore, Value: store},
			{Name: volumecopy.EnvRepository, Value: volumeRepository(app, task)},
			{Name: volumecopy.EnvScratch, Value: volumeCopyScratch},
			{Name: "AWS_DEFAULT_REGION", Value: r.Config.Region},
			fromSecret("AWS_ACCESS_KEY_ID", backupAccessKey),
			fromSecret("AWS_SECRET_ACCESS_KEY", backupSecretKey),
			fromSecret(volumecopy.EnvPassword, volumeCopyPassword),
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: volumeCopyScratchDir, MountPath: volumeCopyScratch},
		},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			ReadOnlyRootFilesystem:   new(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
	}
	pod := corev1.PodSpec{
		ServiceAccountName:           volumeCopyAccount,
		AutomountServiceAccountToken: new(false),
		EnableServiceLinks:           new(false),
		HostUsers:                    new(false),
		RestartPolicy:                corev1.RestartPolicyNever,
		SecurityContext: &corev1.PodSecurityContext{
			RunAsUser: new(int64(0)), RunAsGroup: new(int64(0)), RunAsNonRoot: new(false),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Containers: []corev1.Container{container},
		Volumes: []corev1.Volume{
			{Name: volumeCopyScratchDir, EmptyDir: &corev1.EmptyDirVolumeSource{
				SizeLimit: new(resource.MustParse(volumeCopyScratchSize)),
			}},
		},
	}
	job := &batchv1.Job{}
	job.Namespace, job.Name, job.Labels = volumeCopyNamespace, volumeCopyName(app), copyLabels()
	job.Spec.BackoffLimit = new(int32(0))
	job.Spec.Template.Labels = taskLabels(task)
	job.Spec.Template.Spec = pod
	return job
}

// volumeRepository is where the copies that the task works on live in the store: another volume's for a restore, and
// the volume's own for everything else. One resource can have a volume in each environment.
func volumeRepository(app *locov1alpha1.Placement, task volumecopy.Task) string {
	volumeID := app.Spec.ResourceID
	if task == volumecopy.TaskRestore {
		volumeID = app.Spec.VolumeSpec.RestoreFrom.VolumeID
	}
	return app.Spec.EnvironmentID + "/" + volumeID
}

// copyLabels leave out the managed-by label: a temporary disk is none of the disks Loco plans node space with.
func copyLabels() map[string]string {
	return map[string]string{managed.LabelComponent: componentVolumeCopy}
}

// taskLabels also name what the pod does.
func taskLabels(task volumecopy.Task) map[string]string {
	labels := copyLabels()
	labels[labelVolumeTask] = string(task)
	return labels
}

// snapshotObjects are the snapshots of a copy.
func snapshotObjects(app *locov1alpha1.Placement) []client.Object {
	shared, content := &snapshotv1.VolumeSnapshot{}, &snapshotv1.VolumeSnapshotContent{}
	shared.Namespace, shared.Name = volumeCopyNamespace, volumeCopyName(app)
	content.Name = volumeCopyName(app)
	original := &snapshotv1.VolumeSnapshot{}
	original.Namespace, original.Name = app.Namespace, volumeCopyName(app)
	return []client.Object{shared, content, original}
}

// copyObjects are everything a copy makes on the cluster.
func copyObjects(app *locov1alpha1.Placement) []client.Object {
	objects := snapshotObjects(app)
	for _, object := range []client.Object{&batchv1.Job{}, &corev1.Secret{}, &corev1.PersistentVolumeClaim{}} {
		object.SetNamespace(volumeCopyNamespace)
		object.SetName(volumeCopyName(app))
		objects = append(objects, object)
	}
	return objects
}

// remove deletes the objects and returns the ones that were still there. The cluster holds back each one that
// another needs.
func (r *VolumeBackupReconciler) remove(ctx context.Context, objects ...client.Object) ([]string, error) {
	var left []string
	for _, object := range objects {
		var options []client.DeleteOption
		if _, isJob := object.(*batchv1.Job); isJob {
			// The Job stays until its pod has let go of the temporary disk.
			options = append(options, client.PropagationPolicy("Foreground"))
		}
		err := r.Delete(ctx, object, options...)
		switch {
		case err == nil:
			left = append(left, fmt.Sprintf("%T %s", object, client.ObjectKeyFromObject(object)))
		case !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err):
			return nil, fmt.Errorf("delete %T %s: %w", object, object.GetName(), err)
		}
	}
	return left, nil
}
