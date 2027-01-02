package controller

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	// volumeCopyPeriod is how often each volume is copied, at a time of day spread by the Placement's UID.
	volumeCopyPeriod = 24 * time.Hour
	// volumeCopyRetry is how soon a failed copy is tried again.
	volumeCopyRetry = time.Hour
	// volumeWaitForgotten is how long a copy that stopped asking for a place keeps its turn.
	volumeWaitForgotten = 4 * volumeCopyWait

	runningCopiesIndex = "loco.placement.runningCopies"
	runningCopiesValue = "true"
)

// nextCopy is when the volume's next copy or restore is due, in the past for one that is late, and the request it
// answers, nil for none. A daily copy that is due goes before a request.
func nextCopy(app *locov1alpha1.Placement, now time.Time) (due time.Time, request *metav1.MicroTime) {
	if app.Restoring() {
		return ptr.Deref(retryAt(app), app.CreationTimestamp).Time, nil
	}
	daily := nextDailyCopy(app)
	request = pendingRequest(app)
	if request == nil || !daily.After(now) {
		return daily, nil
	}
	return request.Time, request
}

// nextDailyCopy is when the volume's next daily copy is due, which no requested one changes.
func nextDailyCopy(app *locov1alpha1.Placement) time.Time {
	backups := ptr.Deref(app.Status.Backups, locov1alpha1.VolumeBackupStatus{})
	last := app.CreationTimestamp.Time
	for _, stored := range slices.Backward(backups.Copies) {
		if !stored.Manual {
			last = stored.Time.Time
			break
		}
	}
	// The last copy's time has lost its fraction of a second.
	due := volumeCopySlot(app, last.Add(time.Second)).Add(volumeCopyPeriod)
	if retry := ptr.Deref(backups.RetryAt, metav1.Time{}); retry.After(due) {
		return retry.Time
	}
	return due
}

// pendingRequest is when someone asked for a copy that is neither made nor failed yet, nil without one.
func pendingRequest(app *locov1alpha1.Placement) *metav1.MicroTime {
	request := app.Spec.VolumeSpec.BackupRequestedAt
	if request == nil {
		return nil
	}
	answered := ptr.Deref(app.Status.Backups, locov1alpha1.VolumeBackupStatus{}).AnsweredAt
	if answered != nil && !request.After(answered.Time) {
		return nil
	}
	return request
}

// expiredRequest is a pending request that is too old to be answered with a copy, nil without one.
func expiredRequest(app *locov1alpha1.Placement, now time.Time) *metav1.MicroTime {
	request := pendingRequest(app)
	if request == nil || now.Sub(request.Time) <= locov1alpha1.VolumeBackupRequestLife {
		return nil
	}
	return request
}

// retryAt is the earliest time of the next try after a daily copy, a restore or a purge failed, nil when none did.
func retryAt(app *locov1alpha1.Placement) *metav1.Time {
	return ptr.Deref(app.Status.Backups, locov1alpha1.VolumeBackupStatus{}).RetryAt
}

// volumeCopySlot is the volume's last daily slot, in whole seconds like the times of copies.
func volumeCopySlot(app *locov1alpha1.Placement, now time.Time) time.Time {
	return latestSlot(app.UID, volumeCopyPeriod, now).Truncate(time.Second)
}

// overdue is whether a copy has waited too long since it was due and this controller could start it.
func (r *VolumeBackupReconciler) overdue(app *locov1alpha1.Placement, now time.Time) bool {
	due, _ := nextCopy(app, now)
	return now.Sub(due) > volumeOverdue && now.Sub(r.began) > volumeOverdue
}

// saysItWaits is whether the volume already tells its owner that its copy waits for a free place.
func saysItWaits(app *locov1alpha1.Placement) bool {
	return waitsForPlace(backupFailure(app).Reason)
}

// backupFailure is why the volume's last copy or restore failed, the zero value when it did not.
func backupFailure(app *locov1alpha1.Placement) locov1alpha1.VolumeBackupFailure {
	backups := ptr.Deref(app.Status.Backups, locov1alpha1.VolumeBackupStatus{})
	return ptr.Deref(backups.Failure, locov1alpha1.VolumeBackupFailure{})
}

func waitsForPlace(reason string) bool {
	return reason == reasonBackupWaited || reason == reasonBackupNodeBusy
}

func runningCopy(app *locov1alpha1.Placement) *locov1alpha1.RunningVolumeCopy {
	if app.Status.Backups == nil {
		return nil
	}
	return app.Status.Backups.Running
}

// copyAdmissions decides which copies may start. The running copies are the Placements whose status says so;
// admitted holds the ones the cache does not show yet.
type copyAdmissions struct {
	mu       sync.Mutex
	admitted map[types.NamespacedName]*locov1alpha1.RunningVolumeCopy
	// waiting is the last request of each copy that found no place.
	waiting map[types.NamespacedName]copyRequest
}

// copyRequest asks for a place for one copy.
type copyRequest struct {
	key types.NamespacedName
	// node is the one node the copy can run on, empty when several can.
	node string
	// due is when the copy should have started; the one that is due longest goes first.
	due time.Time
	at  time.Time
	// restores is whether someone waits for the files, which goes before every daily copy.
	restores bool
	// requestedAt is the request that the copy answers, which every other copy goes before.
	requestedAt *metav1.MicroTime
}

func (c copyRequest) before(other copyRequest) bool {
	if c.restores != other.restores {
		return c.restores
	}
	if daily, otherDaily := c.requestedAt == nil, other.requestedAt == nil; daily != otherDaily {
		return daily
	}
	return c.due.Before(other.due)
}

func requestCopy(app *locov1alpha1.Placement, node string, now time.Time) copyRequest {
	due, request := nextCopy(app, now)
	return copyRequest{
		key: client.ObjectKeyFromObject(app), node: node, due: due, at: now, restores: app.Restoring(),
		requestedAt: request,
	}
}

// admit records the copy with start when it has a place, and otherwise returns why it has none.
func (a *copyAdmissions) admit(
	ctx context.Context,
	reader client.Reader,
	limit int,
	request copyRequest,
	running *locov1alpha1.RunningVolumeCopy,
	start func() error,
) (refusal string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if refusal, err = a.refuse(ctx, reader, limit, request); err != nil || refusal != "" {
		return refusal, err
	}
	if err = start(); err != nil {
		return "", err
	}
	if a.admitted == nil {
		a.admitted = map[types.NamespacedName]*locov1alpha1.RunningVolumeCopy{}
	}
	a.admitted[request.key] = running
	delete(a.waiting, request.key)
	return "", nil
}

// full reports whether the copy has no place, as far as the cache and its last request tell.
func (a *copyAdmissions) full(
	ctx context.Context,
	reader client.Reader,
	limit int,
	request copyRequest,
) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	request.node = a.waiting[request.key].node
	refusal, err := a.refuse(ctx, reader, limit, request)
	return refusal != "", err
}

// leave gives up the turn of a copy that stopped waiting for a place.
func (a *copyAdmissions) leave(key types.NamespacedName) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.waiting, key)
}

// forget drops a copy that has ended or whose volume is gone.
func (a *copyAdmissions) forget(key types.NamespacedName) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.admitted, key)
	delete(a.waiting, key)
}

// refuse is why the copy cannot start, "" when it can. The copy then keeps its turn until it leaves or stops asking.
func (a *copyAdmissions) refuse(
	ctx context.Context,
	reader client.Reader,
	limit int,
	request copyRequest,
) (string, error) {
	copies, err := a.running(ctx, reader, request.key)
	if err != nil {
		return "", err
	}
	refusal := a.refusal(copies, limit, request)
	if refusal != "" {
		if a.waiting == nil {
			a.waiting = map[types.NamespacedName]copyRequest{}
		}
		a.waiting[request.key] = request
	}
	return refusal, nil
}

// refusal looks at the waiting copies only while there is a place to give, and stops at the one that gets the last.
// A copy in cleanup sends nothing, so it holds only its node: a node that is down can keep it there for as long as
// the node is down.
func (a *copyAdmissions) refusal(
	copies []*locov1alpha1.RunningVolumeCopy,
	limit int,
	request copyRequest,
) string {
	active, busy := 0, map[string]bool{}
	for _, running := range copies {
		busy[running.Node] = true
		if running.Phase != locov1alpha1.VolumeCopyCleanup {
			active++
		}
	}
	// A disk that several nodes reach finds a free one.
	busy[""] = false
	if busy[request.node] {
		return reasonBackupNodeBusy
	}
	if active >= limit {
		return reasonBackupWaited
	}
	for key, other := range a.waiting {
		if request.at.Sub(other.at) > volumeWaitForgotten {
			delete(a.waiting, key)
			continue
		}
		if busy[other.node] || !other.before(request) {
			continue
		}
		if other.node != "" && other.node == request.node {
			return reasonBackupNodeBusy
		}
		busy[other.node] = other.node != ""
		active++
		if active >= limit {
			return reasonBackupWaited
		}
	}
	return ""
}

// running lists the copies between their start and the end of their cleanup, without the one that asks: the place of
// a deleted volume's copy passes to the deletion of its copies.
func (a *copyAdmissions) running(
	ctx context.Context,
	reader client.Reader,
	asks types.NamespacedName,
) ([]*locov1alpha1.RunningVolumeCopy, error) {
	var placements locov1alpha1.PlacementList
	err := reader.List(ctx, &placements,
		client.MatchingFields{runningCopiesIndex: runningCopiesValue}, client.UnsafeDisableDeepCopy)
	if err != nil {
		return nil, fmt.Errorf("list running copies: %w", err)
	}
	copies := make([]*locov1alpha1.RunningVolumeCopy, 0, len(placements.Items)+len(a.admitted))
	for i := range placements.Items {
		key := client.ObjectKeyFromObject(&placements.Items[i])
		delete(a.admitted, key)
		if key != asks {
			copies = append(copies, runningCopy(&placements.Items[i]))
		}
	}
	for key, admitted := range a.admitted {
		if key != asks {
			copies = append(copies, admitted)
		}
	}
	return copies, nil
}

func indexRunningCopies(ctx context.Context, indexer client.FieldIndexer) error {
	if err := indexer.IndexField(ctx, &locov1alpha1.Placement{}, runningCopiesIndex, runsCopy); err != nil {
		return fmt.Errorf("index Placements with a running copy: %w", err)
	}
	return nil
}

func runsCopy(obj client.Object) []string {
	app := obj.(*locov1alpha1.Placement) //nolint:errcheck // The index takes Placements only.
	if runningCopy(app) == nil {
		return nil
	}
	return []string{runningCopiesValue}
}
