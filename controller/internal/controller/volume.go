package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	nodeaffinity "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/controller/internal/managed"
	"github.com/team-loco/loco/controller/internal/tracing"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	volumeSpan = "placement.volume"
	// volumeRetry is how soon a volume that waits on the cluster's storage is checked again.
	volumeRetry = time.Minute
	// volumeCreateTimeout is how long a disk may take to appear before its volume reports a problem.
	volumeCreateTimeout = 5 * time.Minute
	// volumeFailureAge is how long a recorded failure counts. Storage drivers retry at least every five minutes.
	volumeFailureAge = 10 * time.Minute

	claimKind                = "PersistentVolumeClaim"
	reasonProvisioningFailed = "ProvisioningFailed"
	reasonResizeFailed       = "VolumeResizeFailed"
	// annotationSelectedNode is set on a claim while a disk is being made for the replica that mounts it.
	annotationSelectedNode = "volume.kubernetes.io/selected-node"
)

const (
	detailVolumeGone = "the volume's disk is gone from the cluster with its data; " +
		"restore a backup to a new volume or create an empty one, and delete this volume last"
	detailVolumeNoRoom = "no node in this region has room for a %s disk; " +
		"create a smaller volume or ask the region's operator for more storage"
	detailVolumeRefused    = "the region's storage could not create the disk; Loco keeps trying"
	detailVolumeSlow       = "the region's storage has not created the disk yet; Loco keeps waiting"
	detailVolumeGrowFailed = "the region's storage could not grow the disk to %s" + detailVolumeUnchanged
	detailVolumeGrowNoRoom = "the node that holds the disk has no room to grow it to %s" + detailVolumeUnchanged
	detailVolumeGrowNoNode = "the node that holds the disk is gone, so the disk cannot grow to %s" + detailVolumeUnchanged
	detailVolumeGrowCopied = "the disk grows to %s after the region finishes the disk's backup" +
		detailVolumeUnchanged
	detailVolumeUnchanged = "; it keeps its current size and its data, and Loco keeps trying"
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
	if app.Restoring() {
		// The status of the restore brings the volume back.
		awaitRestore(app)
		return ctrl.Result{}, nil
	}
	claim := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{Namespace: app.Namespace, Name: locov1alpha1.VolumeClaimName(app.Spec.ResourceID)}
	// The cache can miss a claim made moments ago, which would read as a lost disk.
	err := r.APIReader.Get(ctx, key, claim)
	if client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, fmt.Errorf("get claim %s: %w", key, err)
	}
	found := err == nil
	usable := found && claim.DeletionTimestamp.IsZero() && claim.Status.Phase != corev1.ClaimLost
	if claim.Spec.VolumeName != "" {
		recordVolumeData(app)
	}
	// A volume whose disk is gone has no size.
	app.Status.VolumeSize = ""
	switch {
	case usable && claim.Spec.VolumeName != "":
		app.Status.VolumeSize = claim.Spec.Resources.Requests.Storage().String()
	case !volumeHeldData(app):
		app.Status.VolumeSize = "0"
	}
	if !usable && volumeHeldData(app) {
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

	resized := found && claim.Spec.Resources.Requests.Storage().Cmp(size) != 0
	className := r.VolumeStorageClass
	if found && !resized {
		className = ptr.Deref(claim.Spec.StorageClassName, "")
	}
	class, err := r.volumeClass(ctx, className)
	if err != nil {
		return ctrl.Result{}, err
	}
	if resized {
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
		if err = r.applyClaim(ctx, app, class.Name); err != nil {
			return ctrl.Result{}, err
		}
		if claim, err = r.appliedClaim(ctx, app); err != nil {
			return ctrl.Result{}, err
		}
	}
	return r.observeEmptyClaim(ctx, app, claim, class)
}

// recordVolumeData remembers that the volume has a disk, for the case that the disk is lost.
func recordVolumeData(app *locov1alpha1.Placement) {
	if app.Status.Rollout == nil {
		app.Status.Rollout = &locov1alpha1.RolloutStatus{}
	}
	app.Status.Rollout.ProvenRevision = app.Status.ObservedPlacementRevision
}

// volumeHeldData is whether the volume ever had a disk, which a replacement would silently start empty.
func volumeHeldData(app *locov1alpha1.Placement) bool {
	if app.Status.Backups != nil && app.Status.Backups.Restored {
		return true
	}
	if app.Spec.VolumeSpec.HadDisk {
		return true
	}
	return app.Status.Rollout != nil && app.Status.Rollout.ProvenRevision > 0
}

// volumeClass reads a class disks come from and refuses one that is missing or keeps deleted disks.
func (r *PlacementReconciler) volumeClass(ctx context.Context, name string) (*storagev1.StorageClass, error) {
	if name == "" {
		return nil, fmt.Errorf("%w: volumes.storageClassName is empty", errVolumeStorage)
	}
	class := &storagev1.StorageClass{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: name}, class)
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: its StorageClass %q is missing from the cluster", errVolumeStorage, name)
	}
	if err != nil {
		return nil, fmt.Errorf("get storage class %s: %w", name, err)
	}
	if policy := ptr.Deref(class.ReclaimPolicy, corev1.PersistentVolumeReclaimDelete); policy !=
		corev1.PersistentVolumeReclaimDelete {
		return nil, fmt.Errorf("%w: its StorageClass %q needs reclaimPolicy Delete and has %s",
			errVolumeStorage, class.Name, policy)
	}
	return class, nil
}

func (r *PlacementReconciler) applyClaim(
	ctx context.Context,
	app *locov1alpha1.Placement,
	className string,
) error {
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
		return fmt.Errorf("apply claim %s/%s: %w", app.Namespace, name, err)
	}
	return nil
}

// appliedClaim reads the claim past the cache, which can still miss what was applied.
func (r *PlacementReconciler) appliedClaim(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (*corev1.PersistentVolumeClaim, error) {
	key := volumeClaimKey(app)
	claim := &corev1.PersistentVolumeClaim{}
	if err := r.APIReader.Get(ctx, key, claim); err != nil {
		return nil, fmt.Errorf("get claim %s: %w", key, err)
	}
	return claim, nil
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
		if running := runningCopy(app); running != nil && canHaveSnapshot(running.Phase) {
			// Some drivers refuse to grow a disk that has a snapshot.
			if r.Clock.Since(running.PhaseAt.Time) > volumeHoldTimeout {
				setVolumeProblem(app, fmt.Sprintf(detailVolumeGrowCopied, app.Spec.VolumeSpec.Size), true)
			} else {
				setVolumeReady(app, true)
			}
			return ctrl.Result{RequeueAfter: volumeCopyWait}, nil
		}
		// Kubernetes cannot take a larger request back, and a replica does not start on a disk that fails to
		// grow on its node.
		grown, refusal, err := r.requestGrow(ctx, app, claim, size)
		if err != nil {
			return ctrl.Result{}, err
		}
		if refusal != "" {
			setVolumeProblem(app, fmt.Sprintf(refusal, app.Spec.VolumeSpec.Size), true)
			return ctrl.Result{RequeueAfter: volumeRetry}, nil
		}
		claim = grown
		app.Status.VolumeSize = claim.Spec.Resources.Requests.Storage().String()
	}
	if claim.Status.Phase != corev1.ClaimBound {
		return ctrl.Result{}, nil
	}
	if claim.Status.Capacity.Storage().Cmp(size) >= 0 {
		markStorageReady(app, r.Clock.Now())
		return ctrl.Result{}, nil
	}
	failure, failed := growFailure(claim)
	if !failed && growsOnNextMount(claim, size) {
		markStorageReady(app, r.Clock.Now())
		return ctrl.Result{}, nil
	}
	if !failed {
		// A driver that refuses a grow for now sets no condition on the claim, only an event.
		var err error
		if failure, _, err = claimFailure(ctx, r.APIReader, r.Clock.Now(), claim, reasonResizeFailed); err != nil {
			return ctrl.Result{}, err
		}
		failed = failure != ""
	}
	switch {
	case failed && outOfRoom(failure):
		setVolumeProblem(app, fmt.Sprintf(detailVolumeGrowNoRoom, app.Spec.VolumeSpec.Size), true)
	case failed:
		setVolumeProblem(app, fmt.Sprintf(detailVolumeGrowFailed, app.Spec.VolumeSpec.Size), true)
	default:
		setVolumeReady(app, true)
	}
	return ctrl.Result{RequeueAfter: volumeRetry}, nil
}

func canHaveSnapshot(phase locov1alpha1.VolumeCopyPhase) bool {
	return phase == locov1alpha1.VolumeCopySnapshot || phase == locov1alpha1.VolumeCopyCleanup
}

// requestGrow asks for the claim's disk at the spec's size, or says why it cannot grow now.
func (r *PlacementReconciler) requestGrow(
	ctx context.Context,
	app *locov1alpha1.Placement,
	claim *corev1.PersistentVolumeClaim,
	size resource.Quantity,
) (grown *corev1.PersistentVolumeClaim, refusal string, err error) {
	// Grows on one server count each other.
	r.volumeGrows.mu.Lock()
	defer r.volumeGrows.mu.Unlock()
	if refusal, err = r.growRefusal(ctx, claim, size); err != nil || refusal != "" {
		return nil, refusal, err
	}
	err = r.applyClaim(ctx, app, ptr.Deref(claim.Spec.StorageClassName, ""))
	if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) {
		slog.WarnContext(ctx, "the cluster refused to grow a volume", "resource", app.Name, "error", err)
		return nil, detailVolumeGrowFailed, nil
	}
	if err != nil {
		return nil, "", err
	}
	r.volumeGrows.record(claim.Spec.VolumeName, size.Value())
	grown, err = r.appliedClaim(ctx, app)
	return grown, "", err
}

// growRefusal is why the claim's disk cannot grow to size now, "" when it can. A driver that publishes no free
// space for the nodes that reach the disk does not stop the grow.
func (r *PlacementReconciler) growRefusal(
	ctx context.Context,
	claim *corev1.PersistentVolumeClaim,
	size resource.Quantity,
) (string, error) {
	affinity, err := r.diskAffinity(ctx, claim)
	if err != nil || affinity == nil {
		return "", err
	}
	places, err := r.placesOf(ctx, affinity)
	if err != nil {
		return "", err
	}
	if len(places) == 0 {
		return detailVolumeGrowNoNode, nil
	}
	shared, room, err := r.poolRoom(ctx, claim)
	if err != nil {
		return "", err
	}
	if shared {
		if size.Value()-claim.Spec.Resources.Requests.Storage().Value() > room {
			return detailVolumeGrowNoRoom, nil
		}
		return "", nil
	}
	free, err := publishedFree(ctx, r.APIReader, ptr.Deref(claim.Spec.StorageClassName, ""), places)
	if err != nil || free == nil {
		return "", err
	}
	needed, err := r.promisedSpace(ctx, claim, affinity)
	if err != nil {
		return "", err
	}
	// The claim's status has the size the node made; a disk's own capacity counts a grow its node has yet to make.
	needed.Add(size)
	needed.Sub(*claim.Status.Capacity.Storage())
	if free.Cmp(needed) < 0 {
		return detailVolumeGrowNoRoom, nil
	}
	return "", nil
}

// diskAffinity selects the nodes that reach the claim's disk, nil when the disk names none.
func (r *PlacementReconciler) diskAffinity(
	ctx context.Context,
	claim *corev1.PersistentVolumeClaim,
) (*corev1.NodeSelector, error) {
	disk := &corev1.PersistentVolume{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: claim.Spec.VolumeName}, disk)
	if client.IgnoreNotFound(err) != nil {
		return nil, fmt.Errorf("get disk %s: %w", claim.Spec.VolumeName, err)
	}
	if disk.Spec.NodeAffinity == nil {
		return nil, nil
	}
	return disk.Spec.NodeAffinity.Required, nil
}

// placesOf is the labels of each node the affinity selects.
func (r *PlacementReconciler) placesOf(ctx context.Context, affinity *corev1.NodeSelector) ([]labels.Set, error) {
	var nodes corev1.NodeList
	if err := r.List(ctx, &nodes); err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	var places []labels.Set
	for i := range nodes.Items {
		matches, err := nodeaffinity.MatchNodeSelectorTerms(&nodes.Items[i], affinity)
		if err != nil {
			return nil, fmt.Errorf("read a disk's node affinity: %w", err)
		}
		if matches {
			places = append(places, nodes.Items[i].Labels)
		}
	}
	return places, nil
}

// publishedFree is the most free space a driver publishes for the class at one of the places, nil when none.
func publishedFree(
	ctx context.Context,
	reader client.Reader,
	class string,
	places []labels.Set,
) (*resource.Quantity, error) {
	var published storagev1.CSIStorageCapacityList
	if err := reader.List(ctx, &published); err != nil {
		return nil, fmt.Errorf("list storage capacity: %w", err)
	}
	var free *resource.Quantity
	for i := range published.Items {
		segment := &published.Items[i]
		if segment.StorageClassName != class || segment.Capacity == nil {
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(segment.NodeTopology)
		if err != nil {
			return nil, fmt.Errorf("read storage capacity %s/%s: %w", segment.Namespace, segment.Name, err)
		}
		if !slices.ContainsFunc(places, func(place labels.Set) bool { return selector.Matches(place) }) {
			continue
		}
		if free == nil || segment.Capacity.Cmp(*free) > 0 {
			free = segment.Capacity
		}
	}
	return free, nil
}

// promisedSpace is what the other disks with the claim's affinity have yet to take for grows already asked for.
func (r *PlacementReconciler) promisedSpace(
	ctx context.Context,
	claim *corev1.PersistentVolumeClaim,
	affinity *corev1.NodeSelector,
) (resource.Quantity, error) {
	var promised resource.Quantity
	var claims corev1.PersistentVolumeClaimList
	if err := r.List(ctx, &claims); err != nil {
		return promised, fmt.Errorf("list claims: %w", err)
	}
	for i := range claims.Items {
		other := &claims.Items[i]
		if other.UID == claim.UID || other.Status.Phase != corev1.ClaimBound {
			continue
		}
		added := other.Spec.Resources.Requests.Storage().DeepCopy()
		added.Sub(*other.Status.Capacity.Storage())
		if added.Sign() <= 0 {
			continue
		}
		place, err := r.diskAffinity(ctx, other)
		if err != nil {
			return promised, err
		}
		if equality.Semantic.DeepEqual(place, affinity) {
			promised.Add(added)
		}
	}
	return promised, nil
}

// growFailure is what the claim says about a grow that its driver or node failed.
func growFailure(claim *corev1.PersistentVolumeClaim) (message string, failed bool) {
	for _, condition := range claim.Status.Conditions {
		switch condition.Type {
		case corev1.PersistentVolumeClaimControllerResizeError, corev1.PersistentVolumeClaimNodeResizeError:
			if condition.Status == corev1.ConditionTrue {
				return condition.Message, true
			}
		}
	}
	switch claim.Status.AllocatedResourceStatuses[corev1.ResourceStorage] {
	case corev1.PersistentVolumeClaimControllerResizeInfeasible, corev1.PersistentVolumeClaimNodeResizeInfeasible:
		return "", true
	default:
		return "", false
	}
}

// growsOnNextMount is whether the driver has finished the grow to size but for the disk's file system, which
// its node grows while a replica mounts it. The condition can be left over from an earlier, smaller grow.
func growsOnNextMount(claim *corev1.PersistentVolumeClaim, size resource.Quantity) bool {
	return claim.Status.AllocatedResources.Storage().Cmp(size) >= 0 &&
		slices.ContainsFunc(claim.Status.Conditions, func(condition corev1.PersistentVolumeClaimCondition) bool {
			return condition.Type == corev1.PersistentVolumeClaimFileSystemResizePending &&
				condition.Status == corev1.ConditionTrue
		})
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
	failure, _, err := claimFailure(ctx, r.APIReader, r.Clock.Now(), claim, reasonProvisioningFailed)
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

// claimFailure is the newest message the cluster recorded on the claim under the event reason within
// volumeFailureAge, "" when none. Since is when the first of these messages came.
func claimFailure(
	ctx context.Context,
	reader client.Reader,
	now time.Time,
	claim *corev1.PersistentVolumeClaim,
	reason string,
) (failure string, since time.Time, err error) {
	var events eventsv1.EventList
	if err = reader.List(ctx, &events, client.InNamespace(claim.Namespace), client.MatchingFields{
		"regarding.kind": claimKind, "regarding.name": claim.Name,
	}); err != nil {
		return "", since, fmt.Errorf("list events of claim %s/%s: %w", claim.Namespace, claim.Name, err)
	}
	var newest metav1.Time
	for i := range events.Items {
		e := &events.Items[i]
		if e.Regarding.UID != claim.UID || e.Reason != reason {
			continue
		}
		at := eventTime(e)
		if now.Sub(at.Time) > volumeFailureAge {
			continue
		}
		if first := firstEventTime(e); since.IsZero() || first.Before(since) {
			since = first
		}
		if failure == "" || at.After(newest.Time) {
			newest, failure = at, e.Note
		}
	}
	return failure, since, nil
}

// outOfRoom is whether a failure says the disk does not fit: the status code of a driver, or the words of
// lvextend on the disk's node.
func outOfRoom(message string) bool {
	return strings.Contains(message, "ResourceExhausted") ||
		strings.Contains(strings.ToLower(message), "insufficient free space")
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
func mountVolume(template *corev1ac.PodTemplateSpecApplyConfiguration, mount *locov1alpha1.VolumeMount) {
	if mount == nil {
		return
	}
	pod := template.Spec.WithTerminationGracePeriodSeconds(volumeShutdownSeconds)
	template.WithLabels(map[string]string{locolabels.LabelVolumeID: mount.VolumeID})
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
	// The node collector keeps the usage of pod volumes with this name (charts/loco-worker/values.yaml).
	volumeName       = "volume"
	volumeDataFolder = "data"
	// volumeShutdownSeconds is how long a process with a volume may take to write its data out after the
	// signal to stop.
	volumeShutdownSeconds = 120
	// volumeReleaseTime is how long a replica may wait for the previous one to release the volume: the
	// shutdown time, and a margin for its node to unmount the disk.
	volumeReleaseTime = (volumeShutdownSeconds + 30) * time.Second
)

const (
	detailVolumeMissing = "the volume's disk does not exist"
	detailVolumePending = "the volume's disk is still being created"
	detailVolumeInUse   = "waiting for the previous replica to release the volume"
	// detailNodeDown follows detailVolumeInUse once the wait is a problem.
	detailNodeDown        = "; if that replica's node is down, the new one starts once the node is back"
	detailVolumeNodeRoom  = "no node in this region has room for the volume's disk"
	detailVolumeNodeSlots = "the nodes that can run the replica already have as many disks as they can take; " +
		"the region's operator must free one or add a node"
	detailVolumeNodeBusy = "the volume's disk is on a node that is full, down or gone; " +
		"the region's operator must free room on that node or bring it back"
	detailVolumeNotOnNode = "the volume's disk could not be attached to the replica's node"
)

// schedulingVolumeDetails maps what the scheduler says about a claim to what a user can act on, in the order
// one cause hides another.
var schedulingVolumeDetails = []struct{ phrase, detail string }{
	{"persistentvolumeclaim \"", detailVolumeMissing},
	{"unbound immediate PersistentVolumeClaims", detailVolumePending},
	{"ReadWriteOncePod", detailVolumeInUse},
	{"did not have enough free storage", detailVolumeNodeRoom},
	{"node(s) exceed max volume count", detailVolumeNodeSlots},
	{"didn't match PersistentVolume's node affinity", detailVolumeNodeBusy},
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
