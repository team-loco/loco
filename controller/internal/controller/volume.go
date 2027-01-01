package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/controller/internal/managed"
	"github.com/team-loco/loco/controller/internal/tracing"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	volumeSpan = "placement.volume"
	// volumeRetry is how soon a volume that waits on the cluster's storage is checked again.
	volumeRetry = time.Minute
	// volumeCreateTimeout is how long a disk may take to appear before its volume reports a problem.
	volumeCreateTimeout = 5 * time.Minute

	claimKind                = "PersistentVolumeClaim"
	reasonProvisioningFailed = "ProvisioningFailed"
	reasonResizeFailed       = "VolumeResizeFailed"
	// annotationSelectedNode is set on a claim while a disk is being made for the replica that mounts it.
	annotationSelectedNode = "volume.kubernetes.io/selected-node"
)

const (
	detailVolumeGone = "the volume's disk is gone from the cluster with its data; " +
		"delete this volume and create another"
	detailVolumeNoRoom = "no node in this region has room for a %s disk; " +
		"create a smaller volume or ask the region's operator for more storage"
	detailVolumeRefused    = "the region's storage could not create the disk; Loco keeps trying"
	detailVolumeSlow       = "the region's storage has not created the disk yet; Loco keeps waiting"
	detailVolumeGrowFailed = "the region's storage could not grow the disk to %s" + detailVolumeUnchanged
	detailVolumeGrowNoRoom = "the node that holds the disk has no room to grow it to %s" + detailVolumeUnchanged
	detailVolumeUnchanged  = "; it keeps its current size and its data, and Loco keeps trying"
)

// errVolumeStorage is a fault in the cluster's storage settings that only its operator can fix.
var errVolumeStorage = errors.New("this region's storage for volumes is not set up")

// reconcileVolume keeps one claim for the volume and reports whether a replica can mount it. The claim
// goes with the Placement through its owner reference.
func (r *PlacementReconciler) reconcileVolume(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	var result ctrl.Result
	err := tracing.Step(ctx, volumeSpan, func(ctx context.Context) (err error) {
		result, err = r.ensureVolume(ctx, app)
		return err
	})
	if errors.Is(err, errVolumeStorage) {
		setVolumeProblem(app, err.Error(), false)
		return ctrl.Result{RequeueAfter: volumeRetry}, nil
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("set up the volume's disk: %w", err)
	}
	return result, nil
}

func (r *PlacementReconciler) ensureVolume(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	claim := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{Namespace: app.Namespace, Name: locov1alpha1.VolumeClaimName(app.Spec.ResourceID)}
	// The cache can miss a claim made moments ago, which would read as a lost disk.
	err := r.APIReader.Get(ctx, key, claim)
	if client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, fmt.Errorf("get claim %s: %w", key, err)
	}
	found := err == nil
	if (!found || !claim.DeletionTimestamp.IsZero() || claim.Status.Phase == corev1.ClaimLost) && volumeHeldData(app) {
		setVolumeProblem(app, detailVolumeGone, false)
		return ctrl.Result{}, nil
	}
	if found && !claim.DeletionTimestamp.IsZero() {
		setVolumeReady(app, false)
		return ctrl.Result{RequeueAfter: cacheBehindRequeue}, nil
	}
	size := resource.MustParse(app.Spec.VolumeSpec.Size)
	if found && claim.Spec.VolumeName != "" {
		return r.growVolume(ctx, app, claim, size)
	}

	class, err := r.volumeClass(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	if found && claim.Spec.Resources.Requests.Storage().Cmp(size) != 0 {
		// Kubernetes changes the size of a claim only once it has a disk; this one holds no data.
		uid, version := claim.UID, claim.ResourceVersion
		err = r.Delete(ctx, claim, client.Preconditions{UID: &uid, ResourceVersion: &version})
		if client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, fmt.Errorf("replace the empty claim %s: %w", key, err)
		}
		setVolumeReady(app, false)
		return ctrl.Result{RequeueAfter: cacheBehindRequeue}, nil
	}
	if !found {
		if claim, err = r.applyClaim(ctx, app, class.Name); err != nil {
			return ctrl.Result{}, err
		}
	}
	return r.observeEmptyClaim(ctx, app, claim, class)
}

// volumeHeldData is whether the volume ever had a disk, which a replacement would silently start empty.
func volumeHeldData(app *locov1alpha1.Placement) bool {
	return app.Status.Rollout != nil && app.Status.Rollout.ProvenRevision > 0
}

// volumeClass reads the class new disks come from and refuses one that is missing or keeps deleted disks.
func (r *PlacementReconciler) volumeClass(ctx context.Context) (*storagev1.StorageClass, error) {
	if r.VolumeStorageClass == "" {
		return nil, fmt.Errorf("%w: volumes.storageClassName is empty", errVolumeStorage)
	}
	class := &storagev1.StorageClass{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: r.VolumeStorageClass}, class)
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: volumes.storageClassName names %q, which the cluster does not have",
			errVolumeStorage, r.VolumeStorageClass)
	}
	if err != nil {
		return nil, fmt.Errorf("get storage class %s: %w", r.VolumeStorageClass, err)
	}
	if policy := ptr.Deref(class.ReclaimPolicy, corev1.PersistentVolumeReclaimDelete); policy !=
		corev1.PersistentVolumeReclaimDelete {
		return nil, fmt.Errorf("%w: volumes.storageClassName names %q, which needs reclaimPolicy Delete and has %s",
			errVolumeStorage, class.Name, policy)
	}
	return class, nil
}

func (r *PlacementReconciler) applyClaim(
	ctx context.Context,
	app *locov1alpha1.Placement,
	className string,
) (*corev1.PersistentVolumeClaim, error) {
	name := locov1alpha1.VolumeClaimName(app.Spec.ResourceID)
	size := corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(app.Spec.VolumeSpec.Size)}
	spec := corev1ac.PersistentVolumeClaimSpec().
		WithAccessModes(corev1.ReadWriteOncePod).
		WithStorageClassName(className).
		WithResources(corev1ac.VolumeResourceRequirements().WithRequests(size))
	claim := corev1ac.PersistentVolumeClaim(name, app.Namespace).
		WithLabels(workloadLabels(app)).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(spec)
	if err := r.Apply(ctx, claim, managed.ApplyOptions()...); err != nil {
		return nil, fmt.Errorf("apply claim %s/%s: %w", app.Namespace, name, err)
	}
	applied := &corev1.PersistentVolumeClaim{}
	if err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: app.Namespace, Name: name}, applied); err != nil {
		return nil, fmt.Errorf("get claim %s/%s: %w", app.Namespace, name, err)
	}
	return applied, nil
}

// growVolume brings a claim that has a disk to the spec's size. The disk stays usable while it grows and
// when it cannot.
func (r *PlacementReconciler) growVolume(
	ctx context.Context,
	app *locov1alpha1.Placement,
	claim *corev1.PersistentVolumeClaim,
	size resource.Quantity,
) (ctrl.Result, error) {
	if claim.Spec.Resources.Requests.Storage().Cmp(size) < 0 {
		grown, err := r.applyClaim(ctx, app, ptr.Deref(claim.Spec.StorageClassName, ""))
		if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) {
			slog.WarnContext(ctx, "the cluster refused to grow a volume", "resource", app.Name, "error", err)
			setVolumeProblem(app, fmt.Sprintf(detailVolumeGrowFailed, app.Spec.VolumeSpec.Size), true)
			return ctrl.Result{RequeueAfter: volumeRetry}, nil
		}
		if err != nil {
			return ctrl.Result{}, err
		}
		claim = grown
	}
	if claim.Status.Phase != corev1.ClaimBound {
		return ctrl.Result{}, nil
	}
	// The file system of a disk no replica mounts grows when the next one does.
	grown := claim.Status.Capacity.Storage().Cmp(size) >= 0 ||
		hasCondition(claim, corev1.PersistentVolumeClaimFileSystemResizePending)
	if grown {
		markStorageReady(app, r.Clock.Now())
		app.Status.Rollout.ProvenRevision = app.Status.ObservedPlacementRevision
		return ctrl.Result{}, nil
	}
	// A driver that is out of room sets no condition on the claim, only an event.
	failure, err := r.claimFailure(ctx, claim, reasonResizeFailed)
	if err != nil {
		return ctrl.Result{}, err
	}
	switch {
	case outOfRoom(failure):
		setVolumeProblem(app, fmt.Sprintf(detailVolumeGrowNoRoom, app.Spec.VolumeSpec.Size), true)
	case failure != "" || growFailed(claim):
		setVolumeProblem(app, fmt.Sprintf(detailVolumeGrowFailed, app.Spec.VolumeSpec.Size), true)
	default:
		setVolumeReady(app, true)
	}
	app.Status.Rollout.ProvenRevision = app.Status.ObservedPlacementRevision
	return ctrl.Result{RequeueAfter: volumeRetry}, nil
}

func growFailed(claim *corev1.PersistentVolumeClaim) bool {
	switch claim.Status.AllocatedResourceStatuses[corev1.ResourceStorage] {
	case corev1.PersistentVolumeClaimControllerResizeInfeasible, corev1.PersistentVolumeClaimNodeResizeInfeasible:
		return true
	default:
		return hasCondition(claim, corev1.PersistentVolumeClaimControllerResizeError) ||
			hasCondition(claim, corev1.PersistentVolumeClaimNodeResizeError)
	}
}

func hasCondition(claim *corev1.PersistentVolumeClaim, kind corev1.PersistentVolumeClaimConditionType) bool {
	for _, condition := range claim.Status.Conditions {
		if condition.Type == kind {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// observeEmptyClaim reports a claim that has no disk yet. A class that waits for the first replica makes the
// disk when one mounts it, so the volume is ready until that fails.
func (r *PlacementReconciler) observeEmptyClaim(
	ctx context.Context,
	app *locov1alpha1.Placement,
	claim *corev1.PersistentVolumeClaim,
	class *storagev1.StorageClass,
) (ctrl.Result, error) {
	waits := ptr.Deref(class.VolumeBindingMode, storagev1.VolumeBindingImmediate) ==
		storagev1.VolumeBindingWaitForFirstConsumer
	failure, err := r.claimFailure(ctx, claim, reasonProvisioningFailed)
	if err != nil {
		return ctrl.Result{}, err
	}
	switch {
	case failure != "":
		slog.WarnContext(ctx, "the cluster could not create a volume's disk", "resource", app.Name, "error", failure)
		detail := detailVolumeRefused
		if outOfRoom(failure) {
			detail = fmt.Sprintf(detailVolumeNoRoom, app.Spec.VolumeSpec.Size)
		}
		setVolumeProblem(app, detail, false)
	case waits:
		markStorageReady(app, r.Clock.Now())
		if claim.Annotations[annotationSelectedNode] == "" {
			return ctrl.Result{}, nil
		}
	case r.Clock.Since(claim.CreationTimestamp.Time) >= volumeCreateTimeout:
		setVolumeProblem(app, detailVolumeSlow, false)
	default:
		setVolumeReady(app, false)
	}
	return ctrl.Result{RequeueAfter: volumeRetry}, nil
}

// claimFailure is the newest message the cluster recorded on the claim under the event reason, "" when none.
func (r *PlacementReconciler) claimFailure(
	ctx context.Context,
	claim *corev1.PersistentVolumeClaim,
	reason string,
) (string, error) {
	var events eventsv1.EventList
	if err := r.APIReader.List(ctx, &events, client.InNamespace(claim.Namespace), client.MatchingFields{
		"regarding.kind": claimKind, "regarding.name": claim.Name,
	}); err != nil {
		return "", fmt.Errorf("list events of claim %s/%s: %w", claim.Namespace, claim.Name, err)
	}
	var newest metav1.Time
	failure := ""
	for i := range events.Items {
		e := &events.Items[i]
		if e.Regarding.UID != claim.UID || e.Reason != reason {
			continue
		}
		if at := eventTime(e); failure == "" || at.After(newest.Time) {
			newest, failure = at, e.Note
		}
	}
	return failure, nil
}

// outOfRoom is whether a storage driver's message says the disk does not fit.
func outOfRoom(message string) bool {
	message = strings.ToLower(message)
	for _, phrase := range []string{"resourceexhausted", "not enough", "no space", "insufficient"} {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}

// setVolumeProblem reports why the volume's disk is not as its spec asks; usable keeps it serving.
func setVolumeProblem(app *locov1alpha1.Placement, detail string, usable bool) {
	setPlacementProblem(app, locov1alpha1.ProblemVolumeNotReady, detail)
	setStorageReady(app, usable)
}

func setVolumeReady(app *locov1alpha1.Placement, ready bool) {
	if app.Status.Rollout == nil {
		app.Status.Rollout = &locov1alpha1.RolloutStatus{}
	}
	app.Status.Rollout.Problem = nil
	setStorageReady(app, ready)
}

// mountVolume mounts the volume's data folder at the spec's path and runs the container as its owner. A new
// disk's root holds lost+found, which databases refuse to start in.
func mountVolume(pod *corev1ac.PodSpecApplyConfiguration, mount *locov1alpha1.VolumeMount) {
	if mount == nil {
		return
	}
	claim := corev1ac.PersistentVolumeClaimVolumeSource().WithClaimName(locov1alpha1.VolumeClaimName(mount.VolumeID))
	pod.WithVolumes(corev1ac.Volume().WithName(volumeName).WithPersistentVolumeClaim(claim))
	pod.Containers[0].WithVolumeMounts(
		corev1ac.VolumeMount().WithName(volumeName).WithMountPath(mount.Path).WithSubPath(volumeDataFolder),
	)
	if mount.User != nil {
		pod.SecurityContext.
			WithRunAsUser(*mount.User).
			WithRunAsGroup(*mount.User).
			WithFSGroup(*mount.User).
			WithFSGroupChangePolicy(corev1.FSGroupChangeOnRootMismatch)
	}
}

const (
	volumeName       = "volume"
	volumeDataFolder = "data"
)

const (
	detailVolumeMissing   = "the volume's disk does not exist"
	detailVolumePending   = "the volume's disk is still being created"
	detailVolumeInUse     = "waiting for the previous replica to release the volume"
	detailVolumeNodeRoom  = "no node in this region has room for the volume's disk"
	detailVolumeNodeBusy  = "the node that holds the volume's disk is down or has no free CPU or memory for the replica"
	detailVolumeNotOnNode = "the volume's disk could not be attached to the replica's node"
)

// schedulingVolumeDetails maps what the scheduler says about a claim to what a user can act on, in the order
// one cause hides another.
var schedulingVolumeDetails = []struct{ phrase, detail string }{
	{"persistentvolumeclaim \"", detailVolumeMissing},
	{"unbound immediate PersistentVolumeClaims", detailVolumePending},
	{"ReadWriteOncePod", detailVolumeInUse},
	{"did not have enough free storage", detailVolumeNodeRoom},
	{"volume node affinity conflict", detailVolumeNodeBusy},
}

// schedulingDetail is why the scheduler found no node for a replica.
func schedulingDetail(message string) string {
	for _, known := range schedulingVolumeDetails {
		if strings.Contains(message, known.phrase) {
			return known.detail
		}
	}
	return message
}
