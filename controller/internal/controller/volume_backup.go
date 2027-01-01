package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	nodeaffinity "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/utils/clock"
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
	volumeCopyPoll = 5 * time.Second
	// volumeCopyWait is how soon a copy that is due asks again for a free place.
	volumeCopyWait = 15 * time.Second
	// volumeSnapshotTimeout is how long the cluster's storage may take to freeze and clone a disk.
	volumeSnapshotTimeout = 10 * time.Minute
	// volumeCopyStartTimeout is how long after its start a copy may wait for its container to run.
	volumeCopyStartTimeout = 20 * time.Minute
	// volumeCopyTimeout is how long a whole copy may take.
	volumeCopyTimeout = 12 * time.Hour

	// EnvVolumeBackups is the JSON of VolumeBackupConfig.
	EnvVolumeBackups = "LOCO_VOLUME_BACKUPS"

	backupAccessKey     = "accessKey"
	backupSecretKey     = "secretKey"
	backupEncryptionKey = "encryptionKey"
)

const (
	reasonBackupSetup       = "backups are not set up correctly in this region; its operator must fix them"
	reasonBackupServerDown  = "the server that holds the volume's disk is down or closed for maintenance"
	reasonBackupSnapshot    = "the region's storage could not make a copy of the disk"
	reasonBackupNotStarted  = "the region had no room to run the copy"
	reasonBackupTooLong     = "the copy took longer than 12 hours"
	reasonBackupUnfinished  = "the copy stopped before it was finished"
	reasonBackupUnreachable = "the region's backup storage did not answer"
	reasonBackupRefused     = "the region's backup storage refused the copy; the region's operator must fix it"
	reasonBackupFull        = "the region's backup storage is full"
	reasonBackupUnreadable  = "some files on the disk could not be read"
)

// copyFailureReasons are the words for the volume's owner; they name nothing of the region's storage.
var copyFailureReasons = map[volumecopy.Failure]string{
	volumecopy.FailureUnreachable: reasonBackupUnreachable,
	volumecopy.FailureRefused:     reasonBackupRefused,
	volumecopy.FailureWrongKey:    reasonBackupRefused,
	volumecopy.FailureFull:        reasonBackupFull,
	volumecopy.FailureUnreadable:  reasonBackupUnreadable,
	volumecopy.FailureLocked:      reasonBackupUnfinished,
	volumecopy.FailureOther:       reasonBackupUnfinished,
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
	isURL := endpoint.Host != "" && (endpoint.Scheme == "http" || endpoint.Scheme == "https")
	hasNames := config.Bucket != "" && config.Region != "" && config.SecretName != "" &&
		config.SnapshotClassName != "" && config.Image != ""
	if !isURL || !hasNames || config.MaxConcurrent < 1 {
		return VolumeBackupConfig{}, fmt.Errorf("%s %w", EnvVolumeBackups, errBackupConfig)
	}
	return config, nil
}

// Enabled is whether the region makes copies.
func (c *VolumeBackupConfig) Enabled() bool { return c.Endpoint != "" }

// VolumeBackupReconciler copies each volume to the region's backup storage once a day. The phase in the
// Placement's status is the only record of a running copy, so any controller can carry it on.
type VolumeBackupReconciler struct {
	client.Client
	APIReader     client.Reader
	LocoNamespace string
	Config        VolumeBackupConfig
	Clock         clock.PassiveClock

	admissions copyAdmissions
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
		if !r.Config.Enabled() {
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
	if due := nextVolumeCopy(app, now); due.After(now) {
		return due.Sub(now), nil
	}
	full, err := r.admissions.full(ctx, r.Client, r.Config.MaxConcurrent)
	if err != nil || !full {
		return 0, err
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
	case running == nil && !r.Config.Enabled():
		return ctrl.Result{}, nil
	case running == nil:
		return r.start(ctx, app)
	case !r.Config.Enabled():
		return r.cleanUp(ctx, app)
	}
	switch running.Phase {
	case locov1alpha1.VolumeCopySnapshot:
		return r.snapshot(ctx, app)
	case locov1alpha1.VolumeCopyUpload:
		return r.upload(ctx, app)
	default:
		return r.cleanUp(ctx, app)
	}
}

// start begins the volume's copy when it is due, has a disk and the region has room for it.
func (r *VolumeBackupReconciler) start(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	now := r.Clock.Now()
	if due := nextVolumeCopy(app, now); due.After(now) {
		return ctrl.Result{RequeueAfter: due.Sub(now)}, nil
	}
	source, err := r.sourceDisk(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	if source == nil {
		next := latestSlot(app.UID, volumeCopyPeriod, now).Add(volumeCopyPeriod)
		return ctrl.Result{RequeueAfter: next.Sub(now)}, nil
	}
	err = r.checkSetup(ctx, source)
	if errors.Is(err, errBackupSetup) {
		return r.fail(ctx, app, reasonBackupSetup, err.Error())
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	node, usable, err := r.copyNode(ctx, source.affinity)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !usable {
		return r.fail(ctx, app, reasonBackupServerDown, "no node that reaches the disk is ready and schedulable")
	}
	if controllerutil.AddFinalizer(app, locov1alpha1.FinalizerVolumeBackups) {
		if err = r.patchFinalizers(ctx, app); err != nil {
			return ctrl.Result{}, err
		}
	}
	running := &locov1alpha1.RunningVolumeCopy{
		Phase: locov1alpha1.VolumeCopySnapshot, StartedAt: metav1.Time{Time: now}, Node: node,
	}
	key := client.ObjectKeyFromObject(app)
	admitted, err := r.admissions.admit(ctx, r.Client, r.Config.MaxConcurrent, key, running, func() error {
		return r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) { backups.Running = running })
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	if !admitted {
		return ctrl.Result{RequeueAfter: volumeCopyWait}, nil
	}
	return ctrl.Result{RequeueAfter: time.Second}, nil
}

// copyNode is the node a copy has to run on, empty when several reach the disk. It is not usable while none
// of them takes new work.
func (r *VolumeBackupReconciler) copyNode(
	ctx context.Context,
	affinity *corev1.NodeSelector,
) (node string, usable bool, err error) {
	var nodes corev1.NodeList
	if err = r.List(ctx, &nodes); err != nil {
		return "", false, fmt.Errorf("list nodes: %w", err)
	}
	reached := 0
	for i := range nodes.Items {
		if affinity != nil {
			matches, matchErr := nodeaffinity.MatchNodeSelectorTerms(&nodes.Items[i], affinity)
			if matchErr != nil {
				return "", false, fmt.Errorf("read a disk's node affinity: %w", matchErr)
			}
			if !matches {
				continue
			}
		}
		reached++
		node = nodes.Items[i].Name
		usable = usable || takesWork(&nodes.Items[i])
	}
	if reached != 1 {
		node = ""
	}
	return node, usable, nil
}

func takesWork(node *corev1.Node) bool {
	if node.Spec.Unschedulable {
		return false
	}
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
	secret := &corev1.Secret{}
	key := client.ObjectKey{Namespace: r.LocoNamespace, Name: r.Config.SecretName}
	if err = r.APIReader.Get(ctx, key, secret); apierrors.IsNotFound(err) {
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
	if r.Clock.Since(running.StartedAt.Time) > volumeSnapshotTimeout {
		return r.fail(ctx, app, reasonBackupSnapshot, r.snapshotProblem(ctx, app))
	}
	if down, err := r.nodeDown(ctx, running.Node); err != nil || down {
		return r.failWhenDown(ctx, app, err)
	}
	made, err := r.cloneDisk(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !made {
		return ctrl.Result{RequeueAfter: volumeCopyPoll}, nil
	}
	err = r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Running.Phase = locov1alpha1.VolumeCopyUpload
	})
	return ctrl.Result{RequeueAfter: volumeCopyPoll}, err
}

// upload runs the Job that sends the temporary disk's files and records its answer.
func (r *VolumeBackupReconciler) upload(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	running := runningCopy(app)
	elapsed := r.Clock.Since(running.StartedAt.Time)
	if elapsed > volumeCopyTimeout {
		return r.fail(ctx, app, reasonBackupTooLong, "the copy reached its time limit")
	}
	if down, err := r.nodeDown(ctx, running.Node); err != nil || down {
		return r.failWhenDown(ctx, app, err)
	}
	run, err := r.runCopy(ctx, app)
	switch {
	case err != nil:
		return ctrl.Result{}, err
	case run.result == nil && !run.started && elapsed > volumeCopyStartTimeout:
		return r.fail(ctx, app, reasonBackupNotStarted, run.detail)
	case run.result == nil:
		return ctrl.Result{RequeueAfter: volumeCopyPoll}, nil
	case run.result.Failure != "":
		return r.fail(ctx, app, copyFailureReasons[run.result.Failure], run.result.Detail)
	}
	err = r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Copies = nil
		for _, stored := range run.result.Copies {
			backups.Copies = append(backups.Copies, locov1alpha1.VolumeCopy{
				ID: stored.ID, Time: metav1.Time{Time: stored.Time}, SizeBytes: stored.SizeBytes,
			})
		}
		backups.Failure = nil
		backups.Running.Phase = locov1alpha1.VolumeCopyCleanup
	})
	return ctrl.Result{RequeueAfter: volumeCopyPoll}, err
}

func (r *VolumeBackupReconciler) nodeDown(ctx context.Context, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	node := &corev1.Node{}
	if err := r.Get(ctx, client.ObjectKey{Name: name}, node); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("get node %s: %w", name, err)
	}
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady {
			return condition.Status != corev1.ConditionTrue, nil
		}
	}
	return true, nil
}

func (r *VolumeBackupReconciler) failWhenDown(
	ctx context.Context,
	app *locov1alpha1.Placement,
	err error,
) (ctrl.Result, error) {
	if err != nil {
		return ctrl.Result{}, err
	}
	return r.fail(ctx, app, reasonBackupServerDown, "the copy's node is gone or not ready")
}

// fail records why the copy failed, and has a copy that started cleaned up. The detail is for the operator only.
func (r *VolumeBackupReconciler) fail(
	ctx context.Context,
	app *locov1alpha1.Placement,
	reason, detail string,
) (ctrl.Result, error) {
	slog.ErrorContext(ctx, "a volume's copy failed", "resource", app.Spec.ResourceID, "environment",
		app.Spec.EnvironmentID, "reason", reason, "detail", detail)
	err := r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) {
		backups.Failure = &locov1alpha1.VolumeBackupFailure{Time: metav1.Time{Time: r.Clock.Now()}, Reason: reason}
		if backups.Running != nil {
			backups.Running.Phase = locov1alpha1.VolumeCopyCleanup
		}
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	if runningCopy(app) == nil {
		return ctrl.Result{RequeueAfter: volumeCopyRetry}, nil
	}
	return ctrl.Result{RequeueAfter: volumeCopyPoll}, nil
}

// cleanUp removes what the copy made on the cluster and ends it once nothing is left.
func (r *VolumeBackupReconciler) cleanUp(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	gone, err := r.removeCopyObjects(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !gone {
		return ctrl.Result{RequeueAfter: volumeCopyPoll}, nil
	}
	err = r.record(ctx, app, func(backups *locov1alpha1.VolumeBackupStatus) { backups.Running = nil })
	if err != nil {
		return ctrl.Result{}, err
	}
	r.admissions.forget(client.ObjectKeyFromObject(app))
	now := r.Clock.Now()
	return ctrl.Result{RequeueAfter: max(volumeCopyPoll, nextVolumeCopy(app, now).Sub(now))}, nil
}

// release lets a deleted volume go once nothing of a copy is left on the cluster.
func (r *VolumeBackupReconciler) release(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(app, locov1alpha1.FinalizerVolumeBackups) {
		return ctrl.Result{}, nil
	}
	gone, err := r.removeCopyObjects(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !gone {
		return ctrl.Result{RequeueAfter: volumeCopyPoll}, nil
	}
	r.admissions.forget(client.ObjectKeyFromObject(app))
	controllerutil.RemoveFinalizer(app, locov1alpha1.FinalizerVolumeBackups)
	return ctrl.Result{}, r.patchFinalizers(ctx, app)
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
	if equality.Semantic.DeepEqual(original.Status, app.Status) {
		return nil
	}
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	if err := r.Status().Patch(ctx, app, patch); err != nil {
		return fmt.Errorf("patch a volume's backup status: %w", err)
	}
	return nil
}

// patchFinalizers writes the Placement's whole finalizer list, which the resource version keeps current.
func (r *VolumeBackupReconciler) patchFinalizers(ctx context.Context, app *locov1alpha1.Placement) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"finalizers": app.Finalizers, "resourceVersion": app.ResourceVersion,
	}})
	if err != nil {
		return fmt.Errorf("encode finalizers: %w", err)
	}
	if err = r.Patch(ctx, app, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("patch a volume's finalizers: %w", err)
	}
	return nil
}
