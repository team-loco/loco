package cronwatch

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// MissedReport describes the missed ticks a cron placement holds, or nil when it holds none.
func MissedReport(placementID string, status *locoControllerV1.CronStatus) *agentv1.CronMissedReport {
	if status == nil || len(status.Missed) == 0 {
		return nil
	}
	report := &agentv1.CronMissedReport{PlacementId: placementID}
	for _, missed := range status.Missed {
		report.Ticks = append(report.Ticks, &agentv1.CronMissedTick{
			ScheduledAt:      timestamppb.New(missed.At.Time),
			Reason:           missedReason(missed.Reason),
			BlockedByJobName: missed.BlockedBy,
		})
	}
	return report
}

// AcknowledgeMissed records saved missed ticks for Run to drop from the placement's status.
func (w *Watcher) AcknowledgeMissed(ack *agentv1.CronMissedAck) {
	w.mu.Lock()
	for _, tick := range ack.GetTicks() {
		w.missed[ack.GetPlacementId()] = append(w.missed[ack.GetPlacementId()], tick.GetScheduledAt().AsTime())
	}
	w.mu.Unlock()
	w.notify()
}

func (w *Watcher) clearMissed(ctx context.Context) {
	w.mu.Lock()
	pending := make(map[string][]time.Time, len(w.missed))
	maps.Copy(pending, w.missed)
	w.mu.Unlock()
	for placementID, saved := range pending {
		if err := w.dropSaved(ctx, placementID, saved); err != nil {
			slog.WarnContext(ctx, "failed to clear saved missed ticks", "placement_id", placementID, "error", err)
			continue
		}
		w.mu.Lock()
		w.missed[placementID] = w.missed[placementID][len(saved):]
		if len(w.missed[placementID]) == 0 {
			delete(w.missed, placementID)
		}
		w.mu.Unlock()
	}
}

// dropSaved removes the saved ticks from the placement's status.
func (w *Watcher) dropSaved(ctx context.Context, placementID string, saved []time.Time) error {
	key := client.ObjectKey{Namespace: w.namespace, Name: locoControllerV1.ApplicationName(placementID)}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		app := &locoControllerV1.Application{}
		if err := w.client.Get(ctx, key, app); err != nil {
			return client.IgnoreNotFound(err)
		}
		if app.Status.Cron == nil {
			return nil
		}
		original := app.DeepCopy()
		held := len(app.Status.Cron.Missed)
		app.Status.Cron.Missed = slices.DeleteFunc(
			app.Status.Cron.Missed,
			func(t locoControllerV1.CronMissedTick) bool {
				return slices.ContainsFunc(saved, t.At.Time.Equal)
			},
		)
		if len(app.Status.Cron.Missed) == held {
			return nil
		}
		patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
		if err := w.client.Status().Patch(ctx, app, patch); err != nil {
			return fmt.Errorf("clear missed ticks of %s: %w", key, err)
		}
		return nil
	})
}

func missedReason(reason locoControllerV1.CronMissedReason) deploymentv1.CronMissedReason {
	switch reason {
	case locoControllerV1.CronMissedClusterDown:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_CLUSTER_DOWN
	case locoControllerV1.CronMissedStillRunning:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_STILL_RUNNING
	case locoControllerV1.CronMissedBacklog:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_BACKLOG
	case locoControllerV1.CronMissedScheduleChanged:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_SCHEDULE_CHANGED
	default:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_UNSPECIFIED
	}
}
