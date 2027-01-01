package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/controller/internal/managed"
	"github.com/team-loco/loco/controller/internal/volumecopy"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	componentVolumeCopy  = "volume-copy"
	volumeCopyPrefix     = "volume-copy-"
	volumeCopyAccount    = "loco-volume-copy"
	volumeCopySource     = "/volume"
	volumeCopyScratch    = "/scratch"
	volumeCopyScratchDir = "scratch"
	snapshotKind         = "VolumeSnapshot"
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

// cloneDisk makes a temporary disk in Loco's namespace with the volume's content, and reports true once the
// disk is there and the snapshots it came from are gone.
func (r *VolumeBackupReconciler) cloneDisk(ctx context.Context, app *locov1alpha1.Placement) (bool, error) {
	claim := &corev1.PersistentVolumeClaim{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: r.LocoNamespace, Name: volumeCopyName(app)}, claim)
	switch {
	case apierrors.IsNotFound(err):
		return false, r.createClone(ctx, app)
	case err != nil:
		return false, fmt.Errorf("get the temporary claim: %w", err)
	case claim.Status.Phase == corev1.ClaimBound:
		// Some drivers refuse to grow a disk that has a snapshot.
		return r.remove(ctx, r.snapshotObjects(app)...)
	case runningCopy(app).Node == "":
		// A class that waits for a first consumer makes the disk once the Job's pod has a node.
		_, err = r.runCopy(ctx, app)
		return false, err
	}
	return false, nil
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
	claim := &corev1.PersistentVolumeClaim{}
	claim.Namespace, claim.Name, claim.Labels = r.LocoNamespace, volumeCopyName(app), copyLabels()
	if node := runningCopy(app).Node; node != "" {
		// The scheduler counts a clone as a whole new disk, which a node with enough room for it can lack.
		claim.Annotations = map[string]string{annotationSelectedNode: node}
	}
	claim.Spec = corev1.PersistentVolumeClaimSpec{
		AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod},
		StorageClassName: source.claim.Spec.StorageClassName,
		Resources: corev1.VolumeResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceStorage: size},
		},
		DataSource: &corev1.TypedLocalObjectReference{
			APIGroup: new(snapshotv1.GroupName), Kind: snapshotKind, Name: volumeCopyName(app),
		},
	}
	if err = r.Create(ctx, claim); err != nil {
		return fmt.Errorf("create the temporary claim: %w", err)
	}
	return nil
}

// shareSnapshot gives Loco's namespace a second name for the customer's snapshot, so the disk made from it and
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
			Namespace: r.LocoNamespace, Name: volumeCopyName(app),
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
	shared.Namespace, shared.Name, shared.Labels = r.LocoNamespace, volumeCopyName(app), copyLabels()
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
	for _, namespace := range []string{app.Namespace, r.LocoNamespace} {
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
	key := client.ObjectKey{Namespace: r.LocoNamespace, Name: volumeCopyName(app)}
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

// runCopy creates the copy's Job unless it exists and reads how far it is.
func (r *VolumeBackupReconciler) runCopy(ctx context.Context, app *locov1alpha1.Placement) (copyRun, error) {
	job := &batchv1.Job{}
	key := client.ObjectKey{Namespace: r.LocoNamespace, Name: volumeCopyName(app)}
	err := r.APIReader.Get(ctx, key, job)
	if apierrors.IsNotFound(err) {
		source, sourceErr := r.sourceDisk(ctx, app)
		if sourceErr != nil {
			return copyRun{}, sourceErr
		}
		var affinity *corev1.NodeSelector
		if source != nil {
			affinity = source.affinity
		}
		if err = r.Create(ctx, r.copyJob(app, affinity)); err != nil {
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
				run.detail = container.State.Terminated.Reason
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

func (r *VolumeBackupReconciler) copyJob(app *locov1alpha1.Placement, affinity *corev1.NodeSelector) *batchv1.Job {
	fromSecret := func(variable, key string) corev1.EnvVar {
		return corev1.EnvVar{Name: variable, ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{Name: r.Config.SecretName, Key: key},
		}}
	}
	store := "s3:" + strings.TrimSuffix(r.Config.Endpoint, "/") + "/" + r.Config.Bucket
	container := corev1.Container{
		Name: componentVolumeCopy, Image: r.Config.Image,
		Command:   []string{"/manager", volumecopy.Command},
		Resources: r.Config.Resources,
		Env: []corev1.EnvVar{
			{Name: volumecopy.EnvStore, Value: store},
			{Name: volumecopy.EnvRepository, Value: volumeRepository(app)},
			{Name: volumecopy.EnvTime, Value: runningCopy(app).StartedAt.UTC().Format(time.RFC3339)},
			{Name: volumecopy.EnvSource, Value: volumeCopySource},
			{Name: volumecopy.EnvScratch, Value: volumeCopyScratch},
			{Name: "AWS_DEFAULT_REGION", Value: r.Config.Region},
			fromSecret("AWS_ACCESS_KEY_ID", backupAccessKey),
			fromSecret("AWS_SECRET_ACCESS_KEY", backupSecretKey),
			fromSecret(volumecopy.EnvEncryptionKey, backupEncryptionKey),
		},
		VolumeMounts: []corev1.VolumeMount{
			// The node mounts the disk writable, which ext4 and XFS need to replay their journals.
			{Name: volumeName, MountPath: volumeCopySource, ReadOnly: true},
			{Name: volumeCopyScratchDir, MountPath: volumeCopyScratch},
		},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			ReadOnlyRootFilesystem:   new(true),
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
				// Reads files of any user. Pod Security's baseline level allows it; the mount is read-only.
				Add: []corev1.Capability{"DAC_OVERRIDE"},
			},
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
			{
				Name:                  volumeName,
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: volumeCopyName(app)},
			},
			{Name: volumeCopyScratchDir, EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
	}
	if affinity != nil {
		pod.Affinity = &corev1.Affinity{
			NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: affinity},
		}
	}
	job := &batchv1.Job{}
	job.Namespace, job.Name, job.Labels = r.LocoNamespace, volumeCopyName(app), copyLabels()
	job.Spec.BackoffLimit = new(int32(0))
	job.Spec.Template.Labels = copyLabels()
	job.Spec.Template.Spec = pod
	return job
}

// volumeRepository is where the volume's copies live in the store. One resource can have a volume in each
// environment.
func volumeRepository(app *locov1alpha1.Placement) string {
	return app.Spec.EnvironmentID + "/" + app.Spec.ResourceID
}

// copyLabels leave out the managed-by label: a temporary disk is none of the disks Loco plans node space with.
func copyLabels() map[string]string {
	return map[string]string{managed.LabelComponent: componentVolumeCopy}
}

// snapshotObjects are the snapshots of a copy in the order they can go.
func (r *VolumeBackupReconciler) snapshotObjects(app *locov1alpha1.Placement) []client.Object {
	shared, content := &snapshotv1.VolumeSnapshot{}, &snapshotv1.VolumeSnapshotContent{}
	shared.Namespace, shared.Name = r.LocoNamespace, volumeCopyName(app)
	content.Name = volumeCopyName(app)
	original := &snapshotv1.VolumeSnapshot{}
	original.Namespace, original.Name = app.Namespace, volumeCopyName(app)
	return []client.Object{shared, content, original}
}

func (r *VolumeBackupReconciler) removeCopyObjects(ctx context.Context, app *locov1alpha1.Placement) (bool, error) {
	job, claim := &batchv1.Job{}, &corev1.PersistentVolumeClaim{}
	job.Namespace, job.Name = r.LocoNamespace, volumeCopyName(app)
	claim.Namespace, claim.Name = r.LocoNamespace, volumeCopyName(app)
	return r.remove(ctx, append([]client.Object{job, claim}, r.snapshotObjects(app)...)...)
}

// remove deletes the objects one after another and reports whether all of them are gone.
func (r *VolumeBackupReconciler) remove(ctx context.Context, objects ...client.Object) (bool, error) {
	for _, object := range objects {
		var options []client.DeleteOption
		if _, isJob := object.(*batchv1.Job); isJob {
			// The Job stays until its pod has let go of the temporary disk.
			options = append(options, client.PropagationPolicy("Foreground"))
		}
		err := r.Delete(ctx, object, options...)
		switch {
		case err == nil:
			return false, nil
		case !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err):
			return false, fmt.Errorf("delete %T %s: %w", object, object.GetName(), err)
		}
	}
	return true, nil
}
