package controller

import (
	"context"
	"fmt"
	"sync"
	"time"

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

	runningCopiesIndex = "loco.placement.runningCopies"
	runningCopiesValue = "true"
)

// nextVolumeCopy is when the volume's next copy is due, in the past for one that is late.
func nextVolumeCopy(app *locov1alpha1.Placement, now time.Time) time.Time {
	backups := ptr.Deref(app.Status.Backups, locov1alpha1.VolumeBackupStatus{})
	last := app.CreationTimestamp.Time
	if count := len(backups.Copies); count > 0 {
		last = backups.Copies[count-1].Time.Time
	}
	due := volumeCopySlot(app, now)
	if !due.After(last) {
		due = due.Add(volumeCopyPeriod)
	}
	if backups.Failure != nil && backups.Failure.RetryAt.After(due) {
		return backups.Failure.RetryAt.Time
	}
	return due
}

// volumeCopySlot is the volume's last daily slot, in whole seconds like the times of copies.
func volumeCopySlot(app *locov1alpha1.Placement, now time.Time) time.Time {
	return latestSlot(app.UID, volumeCopyPeriod, now).Truncate(time.Second)
}

// overdue is whether a copy that is due has waited too long for a free place.
func overdue(app *locov1alpha1.Placement, now time.Time) bool {
	return now.Sub(volumeCopySlot(app, now)) > volumeOverdue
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
	// waiting is the node of each copy that found no place.
	waiting map[types.NamespacedName]string
}

// admit records the copy with start when the cluster and the copy's node have room for one more.
func (a *copyAdmissions) admit(
	ctx context.Context,
	reader client.Reader,
	limit int,
	key types.NamespacedName,
	running *locov1alpha1.RunningVolumeCopy,
	start func() error,
) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	free, err := a.hasRoom(ctx, reader, limit, running.Node)
	if err != nil {
		return false, err
	}
	if !free {
		if a.waiting == nil {
			a.waiting = map[types.NamespacedName]string{}
		}
		a.waiting[key] = running.Node
		return false, nil
	}
	if err = start(); err != nil {
		return false, err
	}
	if a.admitted == nil {
		a.admitted = map[types.NamespacedName]*locov1alpha1.RunningVolumeCopy{}
	}
	a.admitted[key] = running
	delete(a.waiting, key)
	return true, nil
}

// full reports whether the cluster, or the node the volume's copy waits for, runs as many copies as it may.
func (a *copyAdmissions) full(
	ctx context.Context,
	reader client.Reader,
	limit int,
	key types.NamespacedName,
) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	free, err := a.hasRoom(ctx, reader, limit, a.waiting[key])
	return !free, err
}

// forget drops a copy that has ended or whose volume is gone.
func (a *copyAdmissions) forget(key types.NamespacedName) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.admitted, key)
	delete(a.waiting, key)
}

// hasRoom counts the running copies. One in cleanup sends nothing, so it holds only its node: a node that is
// down can keep it there for as long as the node is down.
func (a *copyAdmissions) hasRoom(ctx context.Context, reader client.Reader, limit int, node string) (bool, error) {
	var placements locov1alpha1.PlacementList
	err := reader.List(ctx, &placements,
		client.MatchingFields{runningCopiesIndex: runningCopiesValue}, client.UnsafeDisableDeepCopy)
	if err != nil {
		return false, fmt.Errorf("list running copies: %w", err)
	}
	copies := make([]*locov1alpha1.RunningVolumeCopy, 0, len(placements.Items)+len(a.admitted))
	for i := range placements.Items {
		copies = append(copies, runningCopy(&placements.Items[i]))
		delete(a.admitted, client.ObjectKeyFromObject(&placements.Items[i]))
	}
	for _, running := range a.admitted {
		copies = append(copies, running)
	}
	active := 0
	for _, running := range copies {
		if node != "" && running.Node == node {
			return false, nil
		}
		if running.Phase != locov1alpha1.VolumeCopyCleanup {
			active++
		}
	}
	return active < limit, nil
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
