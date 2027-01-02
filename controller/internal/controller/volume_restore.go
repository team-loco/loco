package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/team-loco/loco/controller/internal/volumecopy"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	// volumeRestoreRecheck is how often an app looks at its volume's restore, whose end it also gets as an event.
	volumeRestoreRecheck = 10 * time.Minute
	// volumeArrival is how long an app that has just been written waits for a volume that is not on the cluster.
	volumeArrival = time.Minute
)

const (
	reasonRestoreUnfinished = "the restore stopped before it was finished; Loco tries again within an hour"
	reasonRestoreNoRoom     = "no server in this region has room for the restored disk; Loco tries again within an hour"
	reasonRestoreMissing    = "the chosen backup no longer exists; delete this volume and restore another backup"
	reasonRestoreDiskFull   = "the files of the chosen backup do not fit on this disk; delete this volume and " +
		"restore to a larger one"
	reasonRestoreRefused = "the region's backup storage refused the restore; the region's operator must fix it"
	reasonRestoreMove    = "the files are restored, but the disk cannot be attached; the region's operator must fix it"
)

// restoreFailureReasons are the words for the volume's owner; they name nothing of the region's storage.
var restoreFailureReasons = map[volumecopy.Failure]string{
	volumecopy.FailureUnreachable: reasonBackupUnreachable,
	volumecopy.FailureRefused:     reasonRestoreRefused,
	volumecopy.FailureWrongKey:    reasonRestoreRefused,
	volumecopy.FailureMissing:     reasonRestoreMissing,
	volumecopy.FailureDiskFull:    reasonRestoreDiskFull,
}

// +kubebuilder:rbac:groups=core,resources=persistentvolumes,verbs=get;patch

// awaitRestore reports a volume that gets its disk from the restore. Its claim does not exist until the files are
// there, so nothing can mount it.
func awaitRestore(app *locov1alpha1.Placement) {
	if reason := backupFailure(app).Reason; reason != "" {
		setVolumeProblem(app, reason, false)
	} else {
		setVolumeReady(app, false)
	}
}

// restoreMoved is whether a restore has ended, or failed for another reason.
func restoreMoved(e event.UpdateEvent) bool {
	before := e.ObjectOld.(*locov1alpha1.Placement) //nolint:errcheck // The predicate takes Placements only.
	after := e.ObjectNew.(*locov1alpha1.Placement)  //nolint:errcheck // The predicate takes Placements only.
	return before.Restoring() != after.Restoring() || backupFailure(before).Reason != backupFailure(after).Reason
}

var (
	errVolumeRestoring = errors.New("the volume's files are still being restored")
	errVolumeExpected  = errors.New("the volume is not on the cluster yet")
)

// awaitVolume holds back a service or job whose volume has no files yet. Its revision stays pending, so the time a
// restore takes does not count against the deploy timeout.
func (r *PlacementReconciler) awaitVolume(ctx context.Context, app *locov1alpha1.Placement) error {
	mount := app.Spec.VolumeMount()
	if mount == nil {
		return nil
	}
	volume := &locov1alpha1.Placement{}
	key := client.ObjectKey{Namespace: app.Namespace, Name: locov1alpha1.PlacementName(mount.VolumeID)}
	err := r.Get(ctx, key, volume)
	if apierrors.IsNotFound(err) {
		return r.awaitArrival(ctx, app, mount.VolumeID)
	}
	if err != nil {
		return fmt.Errorf("get volume %s: %w", key, err)
	}
	if volume.Restoring() {
		return errVolumeRestoring
	}
	return nil
}

// awaitArrival holds back a service or job that arrived before its volume. One whose volume has a disk does not wait.
func (r *PlacementReconciler) awaitArrival(ctx context.Context, app *locov1alpha1.Placement, volumeID string) error {
	if r.Clock.Since(lastWritten(app)) >= volumeArrival {
		return nil
	}
	claim := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{Namespace: app.Namespace, Name: locov1alpha1.VolumeClaimName(volumeID)}
	err := r.APIReader.Get(ctx, key, claim)
	if apierrors.IsNotFound(err) {
		return errVolumeExpected
	}
	if err != nil {
		return fmt.Errorf("get the claim of volume %s: %w", volumeID, err)
	}
	return nil
}

// lastWritten is when the cluster last stored a change to the Placement other than to its status.
func lastWritten(app *locov1alpha1.Placement) time.Time {
	last := app.CreationTimestamp.Time
	for _, fields := range app.ManagedFields {
		if fields.Subresource == "" && fields.Time.After(last) {
			last = fields.Time.Time
		}
	}
	return last
}

// placementsForVolume are the services and jobs that wait for the volume's files.
func (r *PlacementReconciler) placementsForVolume(ctx context.Context, obj client.Object) []reconcile.Request {
	volume := obj.(*locov1alpha1.Placement) //nolint:errcheck // The watch is on Placements.
	var apps locov1alpha1.PlacementList
	err := r.List(ctx, &apps, client.InNamespace(volume.Namespace), client.UnsafeDisableDeepCopy)
	if err != nil {
		slog.WarnContext(ctx, "failed to list the apps of a restored volume", "error", err)
		return nil
	}
	var requests []reconcile.Request
	for i := range apps.Items {
		mount := apps.Items[i].Spec.VolumeMount()
		if mount != nil && mount.VolumeID == volume.Spec.ResourceID {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&apps.Items[i])})
		}
	}
	return requests
}

// startRestore begins to fill the new volume's disk when the region has a place for it.
func (r *VolumeBackupReconciler) startRestore(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (ctrl.Result, error) {
	now := r.Clock.Now()
	due, _ := nextCopy(app, now)
	if due.After(now) {
		return ctrl.Result{RequeueAfter: due.Sub(now)}, nil
	}
	r.admissions.leave(client.ObjectKeyFromObject(app))
	if !r.Config.Enabled() {
		return r.fail(ctx, app, reasonBackupSetup, "the region has no backup storage")
	}
	err := r.checkSecret(ctx)
	if errors.Is(err, errBackupSetup) {
		return r.fail(ctx, app, reasonBackupSetup, err.Error())
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	if err = r.hold(ctx, app); err != nil {
		return ctrl.Result{}, err
	}
	refusal, err := r.begin(ctx, app, requestCopy(app, "", now), locov1alpha1.VolumeCopyRestore)
	switch {
	case err != nil:
		return ctrl.Result{}, err
	case refusal == "":
		return ctrl.Result{RequeueAfter: volumeCopyStep}, nil
	case r.overdue(app, now) && !saysItWaits(app):
		return r.fail(ctx, app, refusal, fmt.Sprintf("the restore was due at %s", due))
	default:
		return ctrl.Result{RequeueAfter: volumeCopyWait}, nil
	}
}

// begin records the phase when the request gets a place, and otherwise returns why it has none.
func (r *VolumeBackupReconciler) begin(
	ctx context.Context,
	app *locov1alpha1.Placement,
	request copyRequest,
	phase locov1alpha1.VolumeCopyPhase,
) (string, error) {
	now := metav1.Time{Time: request.at}
	running := &locov1alpha1.RunningVolumeCopy{
		Phase: phase, PhaseAt: now, StartedAt: now, Node: request.node, RequestedAt: request.requestedAt,
	}
	return r.admissions.admit(ctx, r.Client, r.Config.MaxConcurrent, request, running, func() error {
		return r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) { backups.Running = running })
	})
}

// restore writes the chosen copy to a disk in Loco's namespace for copies, where no app can reach it.
func (r *VolumeBackupReconciler) restore(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	elapsed := r.Clock.Since(runningCopy(app).PhaseAt.Time)
	if elapsed > volumeTimeout(app, volumeSlowCopy) {
		return r.fail(ctx, app, reasonRestoreUnfinished, "the restore reached its time limit")
	}
	claim, err := r.restoreClaim(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	run, err := r.runTask(ctx, app, volumecopy.TaskRestore)
	if err != nil {
		return ctrl.Result{}, err
	}
	if run.result == nil {
		if !run.started && elapsed > volumeCopyStartTimeout {
			return r.fail(ctx, app, reasonRestoreNoRoom, run.detail)
		}
		return ctrl.Result{RequeueAfter: volumeCopyPoll}, nil
	}
	if failure := run.result.Failure; failure != "" {
		reason := cmp.Or(restoreFailureReasons[failure], reasonRestoreUnfinished)
		return r.fail(ctx, app, reason, run.result.Detail)
	}
	err = r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Running.Phase, backups.Running.PhaseAt = locov1alpha1.VolumeCopyMove, metav1.Time{Time: r.Clock.Now()}
		backups.Running.Disk = claim.Spec.VolumeName
	})
	return ctrl.Result{RequeueAfter: volumeCopyStep}, err
}

// restoreClaim is the claim the restore's Job mounts, made unless it exists.
func (r *VolumeBackupReconciler) restoreClaim(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (*corev1.PersistentVolumeClaim, error) {
	key := client.ObjectKey{Namespace: volumeCopyNamespace, Name: volumeCopyName(app)}
	claim := newClaim(key, r.VolumeStorageClass, resource.MustParse(app.Spec.VolumeSpec.Size))
	claim.Labels = copyLabels()
	return claim, r.ensureClaim(ctx, claim)
}

func newClaim(key client.ObjectKey, class string, size resource.Quantity) *corev1.PersistentVolumeClaim {
	claim := &corev1.PersistentVolumeClaim{}
	claim.Namespace, claim.Name = key.Namespace, key.Name
	claim.Spec = corev1.PersistentVolumeClaimSpec{
		AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod},
		StorageClassName: &class,
		Resources: corev1.VolumeResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceStorage: size},
		},
	}
	return claim
}

// ensureClaim creates the claim unless it exists, and fills it in from the cluster.
func (r *VolumeBackupReconciler) ensureClaim(ctx context.Context, claim *corev1.PersistentVolumeClaim) error {
	key := client.ObjectKeyFromObject(claim)
	existing := &corev1.PersistentVolumeClaim{}
	err := r.APIReader.Get(ctx, key, existing)
	switch {
	case err == nil:
		*claim = *existing
		return nil
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("get claim %s: %w", key, err)
	}
	if err = r.Create(ctx, claim); err != nil {
		return fmt.Errorf("create claim %s: %w", key, err)
	}
	return nil
}

// move hands the filled disk to the volume's own claim. The disk is kept from the removal of its first claim until
// the second one has it, and each step can be repeated.
func (r *VolumeBackupReconciler) move(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	running := runningCopy(app)
	disk := &corev1.PersistentVolume{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: running.Disk}, disk)
	if apierrors.IsNotFound(err) {
		return r.restartRestore(ctx, app)
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get disk %s: %w", running.Disk, err)
	}
	bound, err := r.handOver(ctx, app, disk)
	if err != nil {
		return ctrl.Result{}, err
	}
	now := r.Clock.Now()
	if !bound {
		stuck := now.Sub(running.PhaseAt.Time) > volumeHoldTimeout && app.Status.Backups.Failure == nil
		if stuck {
			slog.ErrorContext(ctx, "a restored disk cannot be handed to its volume", "resource", app.Spec.ResourceID,
				"environment", app.Spec.EnvironmentID, "disk", disk.Name)
			err = r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
				backups.Failure = &locov1alpha1.VolumeBackupFailure{
					Time: metav1.Time{Time: now}, Reason: reasonRestoreMove,
				}
			})
		}
		return ctrl.Result{RequeueAfter: volumeCopyPoll}, err
	}
	err = r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Running, backups.Failure, backups.RetryAt, backups.Restored = nil, nil, nil, true
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	r.admissions.forget(client.ObjectKeyFromObject(app))
	due, _ := nextCopy(app, now)
	return ctrl.Result{RequeueAfter: max(volumeCopyStep, due.Sub(now))}, nil
}

// handOver takes the next step of a move, and reports true once the volume's claim has the disk.
func (r *VolumeBackupReconciler) handOver(
	ctx context.Context,
	app *locov1alpha1.Placement,
	disk *corev1.PersistentVolume,
) (bool, error) {
	if ptr.Deref(disk.Spec.ClaimRef, corev1.ObjectReference{}).Namespace == volumeCopyNamespace {
		err := r.patchDisk(ctx, disk, func() {
			disk.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimRetain
		})
		if err != nil {
			return false, err
		}
		left, err := r.remove(ctx, copyObjects(app)...)
		if err != nil || len(left) > 0 {
			return false, err
		}
	}
	// A claim larger than its disk binds to none. It grows once it has the disk.
	size := resource.MustParse(app.Spec.VolumeSpec.Size)
	if capacity := *disk.Spec.Capacity.Storage(); capacity.Cmp(size) < 0 {
		size = capacity
	}
	claim := newClaim(volumeClaimKey(app), disk.Spec.StorageClassName, size)
	claim.Labels, claim.Spec.VolumeName = workloadLabels(app), disk.Name
	claim.OwnerReferences = []metav1.OwnerReference{
		*metav1.NewControllerRef(app, locov1alpha1.GroupVersion.WithKind("Placement")),
	}
	err := r.ensureClaim(ctx, claim)
	if err != nil || claim.Spec.VolumeName != disk.Name {
		return false, err
	}
	err = r.patchDisk(ctx, disk, func() {
		// With the claim's UID the cluster deletes the disk once that claim is gone.
		disk.Spec.ClaimRef = &corev1.ObjectReference{
			APIVersion: "v1", Kind: claimKind, Namespace: claim.Namespace, Name: claim.Name, UID: claim.UID,
		}
	})
	if err != nil || claim.Status.Phase != corev1.ClaimBound {
		return false, err
	}
	return true, r.patchDisk(ctx, disk, func() {
		disk.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimDelete
	})
}

func volumeClaimKey(app *locov1alpha1.Placement) client.ObjectKey {
	return client.ObjectKey{Namespace: app.Namespace, Name: locov1alpha1.VolumeClaimName(app.Spec.ResourceID)}
}

// restartRestore starts over after the restored disk was lost before the volume got it.
func (r *VolumeBackupReconciler) restartRestore(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (ctrl.Result, error) {
	claim := &corev1.PersistentVolumeClaim{}
	claim.Namespace, claim.Name = volumeClaimKey(app).Namespace, volumeClaimKey(app).Name
	if _, err := r.remove(ctx, claim); err != nil {
		return ctrl.Result{}, err
	}
	return r.fail(ctx, app, reasonRestoreUnfinished, "the disk "+runningCopy(app).Disk+" is gone")
}

// patchDisk writes the change unless the disk already has it.
func (r *VolumeBackupReconciler) patchDisk(ctx context.Context, disk *corev1.PersistentVolume, change func()) error {
	original := disk.DeepCopy()
	change()
	if equality.Semantic.DeepEqual(disk.Spec, original.Spec) {
		return nil
	}
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	if err := r.Patch(ctx, disk, patch); err != nil {
		return fmt.Errorf("patch disk %s: %w", disk.Name, err)
	}
	return nil
}

// restoredFrom is whether a new volume still waits for the files of one of this volume's copies.
func (r *VolumeBackupReconciler) restoredFrom(ctx context.Context, app *locov1alpha1.Placement) (bool, error) {
	var placements locov1alpha1.PlacementList
	err := r.List(ctx, &placements, client.InNamespace(app.Namespace), client.UnsafeDisableDeepCopy)
	if err != nil {
		return false, fmt.Errorf("list the volumes of an environment: %w", err)
	}
	for i := range placements.Items {
		other := &placements.Items[i]
		if !other.Restoring() || !other.DeletionTimestamp.IsZero() {
			continue
		}
		reads := other.Spec.VolumeSpec.RestoreFrom.VolumeID == app.Spec.ResourceID
		if reads && backupFailure(other).Reason != reasonRestoreMissing {
			return true, nil
		}
	}
	return false, nil
}

// release lets a deleted volume go once nothing of a copy or restore is left on the cluster. The backups of a volume
// that the API deleted for good are deleted first; those of any other stay.
func (r *VolumeBackupReconciler) release(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(app, locov1alpha1.FinalizerVolumeBackups) {
		return ctrl.Result{}, nil
	}
	if running := runningCopy(app); running != nil && running.Phase == locov1alpha1.VolumeCopyPurge {
		return r.purge(ctx, app)
	}
	if err := r.dropDisk(ctx, app); err != nil {
		return ctrl.Result{}, err
	}
	wait, _, err := r.removeCopyObjects(ctx, app, app.DeletionTimestamp.Time)
	if err != nil || wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, err
	}
	if !app.DeletedForGood() {
		return r.abandon(ctx, app, "the control plane did not delete the volume")
	}
	if !r.Config.Enabled() {
		return r.abandon(ctx, app, keptBackupsOff)
	}
	now := r.Clock.Now()
	retry := ptr.Deref(retryAt(app), metav1.Time{})
	if backupFailure(app).Reason == reasonPurge && retry.After(now) {
		return ctrl.Result{RequeueAfter: retry.Sub(now)}, nil
	}
	read, err := r.restoredFrom(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	if read {
		return ctrl.Result{RequeueAfter: volumeCopyWait}, nil
	}
	request := copyRequest{key: client.ObjectKeyFromObject(app), due: app.DeletionTimestamp.Time, at: now}
	refusal, err := r.begin(ctx, app, request, locov1alpha1.VolumeCopyPurge)
	if err != nil || refusal != "" {
		return ctrl.Result{RequeueAfter: volumeCopyWait}, err
	}
	return ctrl.Result{RequeueAfter: volumeCopyStep}, nil
}

// reasonPurge is never shown: the volume is deleted.
const reasonPurge = "the backups could not be deleted"

// purge runs the Job that deletes the volume's copies. It is tried every hour until it succeeds.
func (r *VolumeBackupReconciler) purge(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	if !r.Config.Enabled() {
		return r.abandon(ctx, app, keptBackupsOff)
	}
	result := &volumecopy.Result{Failure: volumecopy.FailureOther, Detail: "the deletion reached its time limit"}
	if r.Clock.Since(runningCopy(app).PhaseAt.Time) <= volumePruneTimeout {
		run, err := r.runTask(ctx, app, volumecopy.TaskPurge)
		if err != nil {
			return ctrl.Result{}, err
		}
		if run.result == nil {
			return ctrl.Result{RequeueAfter: volumeCopyPoll}, nil
		}
		result = run.result
	}
	if result.Failure == "" {
		return r.letGo(ctx, app)
	}
	slog.ErrorContext(ctx, "the backups of a deleted volume could not be deleted", "resource", app.Spec.ResourceID,
		"environment", app.Spec.EnvironmentID, "detail", result.Detail)
	now := r.Clock.Now()
	err := r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Running = nil
		backups.Failure = &locov1alpha1.VolumeBackupFailure{Time: metav1.Time{Time: now}, Reason: reasonPurge}
		backups.RetryAt = &metav1.Time{Time: now.Add(volumeCopyRetry)}
	})
	r.admissions.forget(client.ObjectKeyFromObject(app))
	return ctrl.Result{RequeueAfter: volumeCopyStep}, err
}

const keptBackupsOff = "backups are off"

// abandon lets a deleted volume go and leaves its backups in the store.
func (r *VolumeBackupReconciler) abandon(
	ctx context.Context, app *locov1alpha1.Placement, reason string,
) (ctrl.Result, error) {
	slog.WarnContext(ctx, "the backups of a deleted volume stay in the backup storage", "reason", reason,
		"resource", app.Spec.ResourceID, "environment", app.Spec.EnvironmentID)
	return r.letGo(ctx, app)
}

// letGo deletes what the last Job left and ends the hold on the Placement.
func (r *VolumeBackupReconciler) letGo(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	if _, err := r.remove(ctx, copyObjects(app)...); err != nil {
		return ctrl.Result{}, err
	}
	r.admissions.forget(client.ObjectKeyFromObject(app))
	original := app.DeepCopy()
	controllerutil.RemoveFinalizer(app, locov1alpha1.FinalizerVolumeBackups)
	return ctrl.Result{}, r.patchFinalizers(ctx, original, app)
}

// dropDisk lets the cluster delete a disk that a restore has kept.
func (r *VolumeBackupReconciler) dropDisk(ctx context.Context, app *locov1alpha1.Placement) error {
	running := runningCopy(app)
	if running == nil || running.Disk == "" {
		return nil
	}
	disk := &corev1.PersistentVolume{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: running.Disk}, disk)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get disk %s: %w", running.Disk, err)
	}
	return r.patchDisk(ctx, disk, func() {
		disk.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimDelete
	})
}
