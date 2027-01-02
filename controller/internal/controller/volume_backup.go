package controller

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"time"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	nodeaffinity "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/utils/clock"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/team-loco/loco/controller/internal/tracing"
	"github.com/team-loco/loco/controller/internal/volumecopy"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	volumeBackupSpan    = "placement.volume_backup"
	volumeBackupWorkers = 4
	// volumeCopyPoll is how often a running copy is checked.
	volumeCopyPoll = 2 * time.Second
	// volumeCopyStep is how soon the next step follows one that is done.
	volumeCopyStep = 10 * time.Millisecond
	// volumeCopyWait is how soon a copy that is due asks again for a free place.
	volumeCopyWait = 15 * time.Second
	// volumeCopyStartTimeout is how long an upload may wait for its container to run.
	volumeCopyStartTimeout = 20 * time.Minute
	// volumeSnapshotFailing is how long the cluster may report the same failed snapshot or temporary disk.
	volumeSnapshotFailing = 5 * time.Minute
	// volumePruneTimeout is how long removing old copies may take.
	volumePruneTimeout = time.Hour
	// volumeHoldTimeout is how long a copy's cleanup may take, and how long a resize may wait for a copy, before
	// the volume says so.
	volumeHoldTimeout = 30 * time.Minute
	// volumeCleanupRetry is how often a cleanup past volumeHoldTimeout is tried and reported to the operator.
	volumeCleanupRetry = 5 * time.Minute
	// volumeOverdue is how long after it was due a copy that waits for a free place is shown as failed.
	volumeOverdue = 12 * time.Hour

	// A snapshot and an upload each get a fixed time and the time the disk's size takes at a slow rate.
	volumeTimeoutBase  = time.Hour
	volumeTimeoutMax   = 12 * time.Hour
	volumeSlowSnapshot = 50 << 20 // Bytes a second.
	volumeSlowCopy     = 10 << 20 // Bytes a second.

	// EnvVolumeBackups is the JSON of VolumeBackupConfig.
	EnvVolumeBackups = "LOCO_VOLUME_BACKUPS"

	backupAccessKey     = "accessKey"
	backupSecretKey     = "secretKey"
	backupEncryptionKey = "encryptionKey"
)

const (
	reasonBackupSetup      = "backups are not set up correctly in this region; its operator must fix them"
	reasonBackupServerDown = "the server that holds the volume's disk is down or closed for maintenance"
	reasonBackupSnapshot   = "the region's storage could not make a backup of the disk; Loco tries again within a day"
	reasonBackupNoSpace    = "the server that holds the volume's disk has too little free space to copy it"
	reasonBackupNotStarted = "the region had no room to run the backup"
	reasonBackupTooLong    = "the backup took too long for a disk of this size; Loco makes the next one within a day"
	reasonBackupWaited     = "the region had no free place for the backup; its operator must allow more backups at once"
	reasonBackupNodeBusy   = "the server that holds the volume's disk is busy with other backups; the region's operator " +
		"must look at it"
	reasonBackupLeftovers   = "the region could not remove what the last backup left behind; its operator must remove it"
	reasonBackupUnfinished  = "the backup stopped before it was finished"
	reasonBackupUnreachable = "the region's backup storage did not answer"
	reasonBackupRefused     = "the region's backup storage refused the backup; the region's operator must fix it"
	reasonBackupFull        = "the region's backup storage is full"
	reasonBackupUnreadable  = "some files on the disk could not be read"
	reasonBackupNoDisk      = "the volume has no disk to back up"
)

// copyFailureReasons are the words for the volume's owner; they name nothing of the region's storage.
var copyFailureReasons = map[volumecopy.Failure]string{
	volumecopy.FailureUnreachable: reasonBackupUnreachable,
	volumecopy.FailureRefused:     reasonBackupRefused,
	volumecopy.FailureWrongKey:    reasonBackupRefused,
	volumecopy.FailureFull:        reasonBackupFull,
	volumecopy.FailureUnreadable:  reasonBackupUnreadable,
}

var (
	errBackupConfig = errors.New(
		"needs endpoint (an http or https URL), bucket, region, secretName, snapshotClassName, image and maxConcurrent",
	)
	errBackupSetup = errors.New("volume backups are not set up correctly")
)

// VolumeBackupConfig is the region's backup storage. The zero value makes no copies.
type VolumeBackupConfig struct {
	// Endpoint is the S3 store's URL.
	Endpoint string `json:"endpoint"`
	Bucket   string `json:"bucket"`
	Region   string `json:"region"`
	// SecretName is the Secret in Loco's namespace with accessKey, secretKey and encryptionKey.
	SecretName        string `json:"secretName"`
	SnapshotClassName string `json:"snapshotClassName"`
	// MaxConcurrent is how many copies the region runs at once.
	MaxConcurrent int                         `json:"maxConcurrent"`
	Resources     corev1.ResourceRequirements `json:"resources"`
	// Image is the controller's own, which holds restic.
	Image string `json:"image"`
}

// ParseVolumeBackupConfig reads the value of EnvVolumeBackups, empty for a region without backups.
func ParseVolumeBackupConfig(raw string) (VolumeBackupConfig, error) {
	var config VolumeBackupConfig
	if raw == "" {
		return config, nil
	}
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return VolumeBackupConfig{}, fmt.Errorf("parse %s: %w", EnvVolumeBackups, err)
	}
	endpoint, err := url.Parse(config.Endpoint)
	if err != nil {
		return VolumeBackupConfig{}, fmt.Errorf("parse %s: %w", EnvVolumeBackups, err)
	}
	hasScheme := endpoint.Scheme == "http" || endpoint.Scheme == "https"
	isURL := endpoint.Host != "" && hasScheme
	names := []string{config.Bucket, config.Region, config.SecretName, config.SnapshotClassName, config.Image}
	complete := isURL && !slices.Contains(names, "")
	if !complete || config.MaxConcurrent < 1 {
		return VolumeBackupConfig{}, fmt.Errorf("%s %w", EnvVolumeBackups, errBackupConfig)
	}
	return config, nil
}

// Enabled is whether the region makes copies.
func (c *VolumeBackupConfig) Enabled() bool { return c.Endpoint != "" }

// VolumeBackupReconciler copies each volume to the region's backup storage once a day and on request, fills new volumes
// from these copies, and deletes the copies of deleted volumes. The phase in the Placement's status is the only record
// of a running copy, so any controller can carry it on.
type VolumeBackupReconciler struct {
	client.Client
	APIReader     client.Reader
	LocoNamespace string
	// VolumeStorageClass is the class restored disks come from, the same as for empty ones.
	VolumeStorageClass string
	Config             VolumeBackupConfig
	Clock              clock.PassiveClock

	admissions copyAdmissions
	// began is when this controller started, zero in tests that leave it out.
	began time.Time
}

// +kubebuilder:rbac:groups=snapshot.storage.k8s.io,resources=volumesnapshots,verbs=get;create;delete
// +kubebuilder:rbac:groups=snapshot.storage.k8s.io,resources=volumesnapshotcontents,verbs=get;create;delete
// +kubebuilder:rbac:groups=snapshot.storage.k8s.io,resources=volumesnapshotclasses,verbs=get

// SetupWithManager starts the controller in every region: one whose backups were turned off still has copies
// to clean up and finalizers to remove.
func (r *VolumeBackupReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Clock == nil {
		r.Clock = clock.RealClock{}
	}
	r.began = r.Clock.Now()
	if err := indexRunningCopies(context.Background(), mgr.GetFieldIndexer()); err != nil {
		return err
	}
	isVolume := predicate.NewPredicateFuncs(func(obj client.Object) bool {
		app := obj.(*locov1alpha1.Placement) //nolint:errcheck // The predicate takes Placements only.
		return app.Spec.Type == locov1alpha1.ResourceTypeVolume
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&locov1alpha1.Placement{}, builder.WithPredicates(predicate.GenerationChangedPredicate{}, isVolume)).
		WithOptions(crcontroller.Options{MaxConcurrentReconciles: volumeBackupWorkers}).
		Named("volume-backup").
		Complete(r)
}

// Reconcile moves one volume's copy forward by a step and returns.
func (r *VolumeBackupReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	app := &locov1alpha1.Placement{}
	if err := r.Get(ctx, req.NamespacedName, app); err != nil {
		if apierrors.IsNotFound(err) {
			r.admissions.forget(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get cached Placement: %w", err)
	}
	if app.DeletionTimestamp.IsZero() && runningCopy(app) == nil {
		// Most volumes wait for their turn, which the cache alone decides.
		if !r.Config.Enabled() && !app.Restoring() {
			return ctrl.Result{}, nil
		}
		wait, err := r.untilStart(ctx, app)
		if err != nil || wait > 0 {
			return ctrl.Result{RequeueAfter: wait}, err
		}
	}
	return tracing.Reconcile(ctx, volumeBackupSpan, req, func(ctx context.Context) (ctrl.Result, error) {
		return r.advance(ctx, req)
	})
}

// untilStart is how long the volume's next copy has to wait, 0 when it can start.
func (r *VolumeBackupReconciler) untilStart(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (time.Duration, error) {
	now := r.Clock.Now()
	if due := nextVolumeCopy(app); due.After(now) {
		return due.Sub(now), nil
	}
	if !r.Config.Enabled() {
		// A restore fails at once.
		return 0, nil
	}
	full, err := r.admissions.full(ctx, r.Client, r.Config.MaxConcurrent, requestCopy(app, "", now))
	if err != nil || !full {
		return 0, err
	}
	if r.overdue(app, now) && !saysItWaits(app) {
		return 0, nil
	}
	return volumeCopyWait, nil
}

func (r *VolumeBackupReconciler) advance(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	// The cache can lag the last phase this controller recorded.
	app := &locov1alpha1.Placement{}
	if err := r.APIReader.Get(ctx, req.NamespacedName, app); err != nil {
		if client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, fmt.Errorf("get Placement: %w", err)
		}
		r.admissions.forget(req.NamespacedName)
		return ctrl.Result{}, nil
	}
	if !app.DeletionTimestamp.IsZero() {
		return r.release(ctx, app)
	}
	running := runningCopy(app)
	switch {
	case running == nil && app.Restoring():
		return r.startRestore(ctx, app)
	case running == nil && !r.Config.Enabled():
		return ctrl.Result{}, nil
	case running == nil:
		return r.start(ctx, app)
	case running.Phase == locov1alpha1.VolumeCopyMove:
		return r.move(ctx, app)
	case running.Phase == locov1alpha1.VolumeCopyCleanup:
		return r.cleanUp(ctx, app)
	case !r.Config.Enabled():
		return r.enter(ctx, app, locov1alpha1.VolumeCopyCleanup)
	}
	if running.Node != "" {
		node := &corev1.Node{}
		err := r.Get(ctx, client.ObjectKey{Name: running.Node}, node)
		if client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, fmt.Errorf("get node %s: %w", running.Node, err)
		}
		if err != nil || !nodeReady(node) {
			return r.fail(ctx, app, reasonBackupServerDown, "the backup's node is gone or not ready")
		}
	}
	switch running.Phase {
	case locov1alpha1.VolumeCopySnapshot:
		return r.snapshot(ctx, app)
	case locov1alpha1.VolumeCopyPrune:
		return r.prune(ctx, app)
	case locov1alpha1.VolumeCopyRestore:
		return r.restore(ctx, app)
	default:
		return r.upload(ctx, app)
	}
}

// enter moves the running copy to its next phase.
func (r *VolumeBackupReconciler) enter(
	ctx context.Context,
	app *locov1alpha1.Placement,
	phase locov1alpha1.VolumeCopyPhase,
) (ctrl.Result, error) {
	err := r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Running.Phase, backups.Running.PhaseAt = phase, metav1.Time{Time: r.Clock.Now()}
		backups.Running.FailingAt = nil
	})
	return ctrl.Result{RequeueAfter: volumeCopyStep}, err
}

// start begins the volume's copy when it is due, has a disk and the region has room for it.
func (r *VolumeBackupReconciler) start(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	now := r.Clock.Now()
	if due := nextVolumeCopy(app); due.After(now) {
		return ctrl.Result{RequeueAfter: due.Sub(now)}, nil
	}
	refusal := ""
	defer func() {
		if refusal == "" {
			r.admissions.leave(client.ObjectKeyFromObject(app))
		}
	}()
	source, err := r.sourceDisk(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	if source == nil {
		if app.Spec.VolumeSpec.HadDisk {
			// The copies of a lost volume are deleted with it, though it makes no more.
			if err = r.hold(ctx, app); err != nil {
				return ctrl.Result{}, err
			}
		}
		if request := pendingRequest(app); request != nil {
			return r.failRequest(ctx, app, request, reasonBackupNoDisk, "the claim has no disk")
		}
		next := latestSlot(app.UID, volumeCopyPeriod, now).Add(volumeCopyPeriod)
		return ctrl.Result{RequeueAfter: next.Sub(now)}, nil
	}
	if growing(source.claim) && !r.overdue(app, now) {
		return ctrl.Result{RequeueAfter: volumeCopyWait}, nil
	}
	err = r.checkSetup(ctx, source)
	if errors.Is(err, errBackupSetup) {
		return r.fail(ctx, app, reasonBackupSetup, err.Error())
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	node, places, err := r.copyNode(ctx, source.affinity)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(places) == 0 {
		return r.fail(ctx, app, reasonBackupServerDown, "no node that reaches the disk is ready and schedulable")
	}
	free, err := publishedFree(ctx, r.APIReader, ptr.Deref(source.claim.Spec.StorageClassName, ""), places)
	if err != nil {
		return ctrl.Result{}, err
	}
	if size := source.claim.Status.Capacity.Storage(); free != nil && free.Cmp(*size) < 0 {
		return r.fail(ctx, app, reasonBackupNoSpace, fmt.Sprintf("a backup needs %s and %s is free", size, free))
	}
	if err = r.hold(ctx, app); err != nil {
		return ctrl.Result{}, err
	}
	request := requestCopy(app, node, now)
	refusal, err = r.begin(ctx, app, request, locov1alpha1.VolumeCopySnapshot)
	if err != nil {
		return ctrl.Result{}, err
	}
	switch {
	case refusal == "":
		return ctrl.Result{RequeueAfter: volumeCopyStep}, nil
	case r.overdue(app, now) && !saysItWaits(app):
		return r.fail(ctx, app, refusal, fmt.Sprintf("the backup was due at %s", request.due))
	default:
		return ctrl.Result{RequeueAfter: volumeCopyWait}, nil
	}
}

// hold keeps the Placement until what this controller makes for it is gone.
func (r *VolumeBackupReconciler) hold(ctx context.Context, app *locov1alpha1.Placement) error {
	original := app.DeepCopy()
	if !controllerutil.AddFinalizer(app, locov1alpha1.FinalizerVolumeBackups) {
		return nil
	}
	return r.patchFinalizers(ctx, original, app)
}

// growing is whether the cluster is making the claim's disk larger. A grow that failed or waits for the next mount
// does not count, as either can last.
func growing(claim *corev1.PersistentVolumeClaim) bool {
	size := *claim.Spec.Resources.Requests.Storage()
	if claim.Status.Capacity.Storage().Cmp(size) >= 0 {
		return false
	}
	_, failed := growFailure(claim)
	return !failed && !growsOnNextMount(claim, size)
}

// copyNode is the node a copy has to run on, empty when several reach the disk, and the labels of each of them
// that takes new work.
func (r *VolumeBackupReconciler) copyNode(
	ctx context.Context,
	affinity *corev1.NodeSelector,
) (node string, places []labels.Set, err error) {
	var nodes corev1.NodeList
	if err = r.List(ctx, &nodes); err != nil {
		return "", nil, fmt.Errorf("list nodes: %w", err)
	}
	reached := 0
	for i := range nodes.Items {
		if affinity != nil {
			matches, matchErr := nodeaffinity.MatchNodeSelectorTerms(&nodes.Items[i], affinity)
			if matchErr != nil {
				return "", nil, fmt.Errorf("read a disk's node affinity: %w", matchErr)
			}
			if !matches {
				continue
			}
		}
		reached++
		node = nodes.Items[i].Name
		if takesPods(&nodes.Items[i]) {
			places = append(places, nodes.Items[i].Labels)
		}
	}
	if reached != 1 {
		node = ""
	}
	return node, places, nil
}

func takesPods(node *corev1.Node) bool {
	return nodeReady(node) && !node.Spec.Unschedulable
}

func nodeReady(node *corev1.Node) bool {
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// checkSetup finds what would stop every copy in the region, before one starts.
func (r *VolumeBackupReconciler) checkSetup(ctx context.Context, source *sourceDisk) error {
	class := &snapshotv1.VolumeSnapshotClass{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: r.Config.SnapshotClassName}, class)
	switch {
	case meta.IsNoMatchError(err):
		return fmt.Errorf("%w: the cluster has no VolumeSnapshot API", errBackupSetup)
	case apierrors.IsNotFound(err):
		return fmt.Errorf("%w: VolumeSnapshotClass %q is missing", errBackupSetup, r.Config.SnapshotClassName)
	case err != nil:
		return fmt.Errorf("get snapshot class %s: %w", r.Config.SnapshotClassName, err)
	case class.DeletionPolicy != snapshotv1.VolumeSnapshotContentDelete:
		return fmt.Errorf("%w: VolumeSnapshotClass %q needs deletionPolicy Delete and has %s",
			errBackupSetup, class.Name, class.DeletionPolicy)
	case class.Driver != source.driver:
		return fmt.Errorf("%w: VolumeSnapshotClass %q is for the driver %s and the disk uses %s",
			errBackupSetup, class.Name, class.Driver, source.driver)
	}
	return r.checkSecret(ctx)
}

// checkSecret finds what is missing of the keys of the backup storage.
func (r *VolumeBackupReconciler) checkSecret(ctx context.Context) error {
	secret := &corev1.Secret{}
	key := client.ObjectKey{Namespace: r.LocoNamespace, Name: r.Config.SecretName}
	err := r.APIReader.Get(ctx, key, secret)
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: Secret %s is missing", errBackupSetup, key)
	}
	if err != nil {
		return fmt.Errorf("get secret %s: %w", key, err)
	}
	for _, name := range []string{backupAccessKey, backupSecretKey, backupEncryptionKey} {
		if len(secret.Data[name]) == 0 {
			return fmt.Errorf("%w: Secret %s has no %s", errBackupSetup, key, name)
		}
	}
	return nil
}

// snapshot makes the temporary disk and removes the snapshots behind it.
func (r *VolumeBackupReconciler) snapshot(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	running := runningCopy(app)
	if r.Clock.Since(running.StartedAt.Time) > volumeTimeout(app, volumeSlowSnapshot) {
		return r.fail(ctx, app, reasonBackupSnapshot, r.snapshotProblem(ctx, app))
	}
	made, err := r.cloneDisk(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !made {
		failure, failureErr := r.cloneFailure(ctx, app)
		if failureErr != nil {
			return ctrl.Result{}, failureErr
		}
		if failure != "" {
			return r.fail(ctx, app, reasonBackupSnapshot, failure)
		}
		return ctrl.Result{RequeueAfter: volumeCopyPoll}, nil
	}
	return r.enter(ctx, app, locov1alpha1.VolumeCopyUpload)
}

// volumeTimeout is how long a step may take for a disk of the volume's size at the rate in bytes a second.
func volumeTimeout(app *locov1alpha1.Placement, rate int64) time.Duration {
	size := resource.MustParse(app.Spec.VolumeSpec.Size)
	seconds := min(size.Value()/rate, int64(volumeTimeoutMax/time.Second))
	return min(volumeTimeoutBase+time.Duration(seconds)*time.Second, volumeTimeoutMax)
}

// upload runs the Job that sends the temporary disk's files and records its answer.
func (r *VolumeBackupReconciler) upload(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	running := runningCopy(app)
	if r.Clock.Since(running.PhaseAt.Time) > volumeTimeout(app, volumeSlowCopy) {
		return r.fail(ctx, app, reasonBackupTooLong, "the upload reached its time limit")
	}
	run, err := r.runTask(ctx, app, volumecopy.TaskCopy)
	switch {
	case err != nil:
		return ctrl.Result{}, err
	case run.result == nil:
		if !run.started && r.Clock.Since(running.PhaseAt.Time) > volumeCopyStartTimeout {
			return r.fail(ctx, app, reasonBackupNotStarted, run.detail)
		}
		return ctrl.Result{RequeueAfter: volumeCopyPoll}, nil
	case run.result.Failure != "":
		reason := cmp.Or(copyFailureReasons[run.result.Failure], reasonBackupUnfinished)
		return r.fail(ctx, app, reason, run.result.Detail)
	}
	err = r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Copies, backups.Failure, backups.Running.Remove = run.result.Copies, nil, run.result.Remove
		if running.RequestedAt != nil {
			backups.AnsweredAt = running.RequestedAt
		}
		backups.Running.Phase, backups.Running.PhaseAt = locov1alpha1.VolumeCopyCleanup, metav1.Time{
			Time: r.Clock.Now(),
		}
	})
	return ctrl.Result{RequeueAfter: volumeCopyStep}, err
}

// prune runs the Job that removes old copies from the backup storage. The volume's list has none of them, so a
// failure changes nothing for its owner, and the next copy names them again.
func (r *VolumeBackupReconciler) prune(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	running := runningCopy(app)
	result := &volumecopy.Result{Failure: volumecopy.FailureOther, Detail: "the removal reached its time limit"}
	if r.Clock.Since(running.PhaseAt.Time) <= volumePruneTimeout {
		run, err := r.runTask(ctx, app, volumecopy.TaskPrune)
		if err != nil {
			return ctrl.Result{}, err
		}
		if run.result == nil {
			return ctrl.Result{RequeueAfter: volumeCopyPoll}, nil
		}
		result = run.result
	}
	if result.Failure != "" {
		slog.ErrorContext(ctx, "a volume's old backups could not be removed", "resource", app.Spec.ResourceID,
			"environment", app.Spec.EnvironmentID, "copies", len(running.Remove), "detail", result.Detail)
	}
	err := r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Running.Phase, backups.Running.PhaseAt = locov1alpha1.VolumeCopyCleanup, metav1.Time{
			Time: r.Clock.Now(),
		}
		backups.Running.Remove = nil
	})
	return ctrl.Result{RequeueAfter: volumeCopyStep}, err
}

// retryVolumeCopy is the earliest time of the next copy after one failed.
func retryVolumeCopy(app *locov1alpha1.Placement, reason string, now time.Time) time.Time {
	switch reason {
	case reasonBackupWaited, reasonBackupNodeBusy:
		// It keeps its turn.
		return nextVolumeCopy(app)
	case reasonBackupTooLong, reasonBackupSnapshot, reasonRestoreMissing, reasonRestoreDiskFull:
		return volumeCopySlot(app, now).Add(volumeCopyPeriod)
	default:
		return now.Add(volumeCopyRetry)
	}
}

// fail records why the copy or restore failed, and has a copy that started cleaned up. The detail is for the
// operator only.
func (r *VolumeBackupReconciler) fail(
	ctx context.Context,
	app *locov1alpha1.Placement,
	reason, detail string,
) (ctrl.Result, error) {
	now := r.Clock.Now()
	request := dueRequest(app, now)
	if running := runningCopy(app); running != nil {
		request = running.RequestedAt
	}
	if request != nil {
		return r.failRequest(ctx, app, request, reason, detail)
	}
	return r.recordFailure(ctx, app, reason, detail, retryVolumeCopy(app, reason, now), nil)
}

// failRequest is fail for a copy that someone asked for. It leaves the time of the next daily copy as it is.
func (r *VolumeBackupReconciler) failRequest(
	ctx context.Context,
	app *locov1alpha1.Placement,
	request *metav1.MicroTime,
	reason, detail string,
) (ctrl.Result, error) {
	retryAt := backupFailure(app).RetryAt.Time
	if retryAt.IsZero() {
		retryAt = r.Clock.Now()
	}
	if waitsForPlace(reason) {
		// It keeps its turn.
		request = nil
	}
	return r.recordFailure(ctx, app, reason, detail, retryAt, request)
}

// recordFailure writes the failure and the request it answers, nil for none.
func (r *VolumeBackupReconciler) recordFailure(
	ctx context.Context,
	app *locov1alpha1.Placement,
	reason, detail string,
	retryAt time.Time,
	answered *metav1.MicroTime,
) (ctrl.Result, error) {
	slog.ErrorContext(ctx, "a volume's backup failed", "resource", app.Spec.ResourceID, "environment",
		app.Spec.EnvironmentID, "reason", reason, "detail", detail)
	now := r.Clock.Now()
	err := r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Failure = &locov1alpha1.VolumeBackupFailure{
			Time: metav1.Time{Time: now}, Reason: reason, RetryAt: metav1.Time{Time: retryAt},
		}
		if answered != nil {
			backups.AnsweredAt = answered
		}
		if backups.Running != nil {
			backups.Running.Phase, backups.Running.PhaseAt = locov1alpha1.VolumeCopyCleanup, metav1.Time{Time: now}
		}
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	if runningCopy(app) == nil {
		return ctrl.Result{RequeueAfter: max(volumeCopyWait, nextVolumeCopy(app).Sub(now))}, nil
	}
	return ctrl.Result{RequeueAfter: volumeCopyStep}, nil
}

// cleanUp removes what the copy made on the cluster. Once nothing is left the copy ends, or goes on to remove old
// copies.
func (r *VolumeBackupReconciler) cleanUp(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	wait, late, err := r.removeCopyObjects(ctx, app, runningCopy(app).PhaseAt.Time)
	if err != nil {
		return ctrl.Result{}, err
	}
	now := r.Clock.Now()
	if wait > 0 {
		if late && app.Status.Backups.Failure == nil {
			err = r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
				backups.Failure = &locov1alpha1.VolumeBackupFailure{
					Time: metav1.Time{Time: now}, Reason: reasonBackupLeftovers, RetryAt: metav1.Time{Time: now},
				}
			})
		}
		return ctrl.Result{RequeueAfter: wait}, err
	}
	prunes := len(runningCopy(app).Remove) > 0 && r.Config.Enabled()
	if prunes {
		// The next copy names the same old copies again.
		read, readErr := r.restoredFrom(ctx, app)
		if readErr != nil {
			return ctrl.Result{}, readErr
		}
		prunes = !read
	}
	err = r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		if prunes {
			backups.Running.Phase, backups.Running.PhaseAt = locov1alpha1.VolumeCopyPrune, metav1.Time{Time: now}
			backups.Running.Node = ""
		} else {
			backups.Running = nil
		}
		if backups.Failure != nil && backups.Failure.Reason == reasonBackupLeftovers {
			backups.Failure = nil
		}
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	if prunes {
		return ctrl.Result{RequeueAfter: volumeCopyStep}, nil
	}
	r.admissions.forget(client.ObjectKeyFromObject(app))
	return ctrl.Result{RequeueAfter: max(volumeCopyStep, nextVolumeCopy(app).Sub(now))}, nil
}

// removeCopyObjects deletes what the copy made. Until all of it is gone, wait is when to look again, and late is
// whether that has taken too long since the cleanup began.
func (r *VolumeBackupReconciler) removeCopyObjects(
	ctx context.Context,
	app *locov1alpha1.Placement,
	since time.Time,
) (wait time.Duration, late bool, err error) {
	left, err := r.remove(ctx, copyObjects(app)...)
	if err != nil || len(left) == 0 {
		return 0, false, err
	}
	if r.Clock.Since(since) <= volumeHoldTimeout {
		return volumeCopyPoll, false, nil
	}
	slog.ErrorContext(ctx, "what a volume's backup left behind cannot be removed", "resource", app.Spec.ResourceID,
		"environment", app.Spec.EnvironmentID, "objects", left)
	return volumeCleanupRetry, true, nil
}

// record changes the volume's backup status. The resource version in the patch stops a second writer.
func (r *VolumeBackupReconciler) record(
	ctx context.Context,
	app *locov1alpha1.Placement,
	change func(*locov1alpha1.VolumeBackupStatus),
) error {
	original := app.DeepCopy()
	if app.Status.Backups == nil {
		app.Status.Backups = &locov1alpha1.VolumeBackupStatus{}
	}
	change(app.Status.Backups)
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	if err := r.Status().Patch(ctx, app, patch); err != nil {
		return fmt.Errorf("patch a volume's backup status: %w", err)
	}
	return nil
}

// patchFinalizers writes the Placement's whole finalizer list. The resource version in the patch keeps it current.
func (r *VolumeBackupReconciler) patchFinalizers(ctx context.Context, original, app *locov1alpha1.Placement) error {
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	if err := r.Patch(ctx, app, patch); err != nil {
		return fmt.Errorf("patch a volume's finalizers: %w", err)
	}
	return nil
}
