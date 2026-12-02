package cronwatch

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// MissedReport describes the missed ticks a cron placement holds, or nil when it holds none.
func MissedReport(app *locoControllerV1.Placement) *agentv1.JobMissedReport {
	status := app.Status.Cron
	if status == nil || len(status.Missed) == 0 {
		return nil
	}
	report := &agentv1.JobMissedReport{
		PlacementId:        app.Spec.PlacementID,
		PlacementNamespace: app.Namespace,
		PlacementName:      app.Name,
	}
	for _, missed := range status.Missed {
		report.Ticks = append(report.Ticks, &agentv1.JobMissedTick{
			ScheduledAt:      timestamppb.New(missed.At.Time),
			Reason:           missedReason(missed.Reason),
			BlockedByJobName: missed.BlockedBy,
		})
	}
	return report
}

type savedMissed struct {
	key     client.ObjectKey
	through time.Time
}

// AcknowledgeMissed queues saved missed ticks for acknowledgement on the Placement.
func (w *Watcher) AcknowledgeMissed(ack *agentv1.JobMissedAck) {
	w.mu.Lock()
	for _, tick := range ack.GetTicks() {
		at := tick.GetScheduledAt().AsTime()
		if at.After(w.missed[ack.GetPlacementId()].through) {
			w.missed[ack.GetPlacementId()] = savedMissed{
				key:     client.ObjectKey{Namespace: ack.GetPlacementNamespace(), Name: ack.GetPlacementName()},
				through: at,
			}
		}
	}
	w.mu.Unlock()
	w.notify()
}

func (w *Watcher) clearMissed(ctx context.Context) {
	w.mu.Lock()
	pending := make(map[string]savedMissed, len(w.missed))
	maps.Copy(pending, w.missed)
	w.mu.Unlock()
	for placementID, saved := range pending {
		if err := w.acknowledgeSaved(ctx, saved.key, placementID, saved.through); err != nil {
			slog.WarnContext(ctx, "failed to acknowledge saved missed ticks", "placement_id", placementID, "error", err)
			continue
		}
		w.mu.Lock()
		if !w.missed[placementID].through.After(saved.through) {
			delete(w.missed, placementID)
		}
		w.mu.Unlock()
	}
}

func (w *Watcher) acknowledgeSaved(
	ctx context.Context,
	key client.ObjectKey,
	placementID string,
	through time.Time,
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		app := &locoControllerV1.Placement{}
		if err := w.client.Get(ctx, key, app); err != nil {
			return client.IgnoreNotFound(err)
		}
		if app.Spec.PlacementID != placementID {
			return nil
		}
		if raw := app.Annotations[locoControllerV1.AnnotationCronMissedSavedThrough]; raw != "" {
			previous, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return fmt.Errorf("parse missed tick acknowledgement: %w", err)
			}
			if !through.After(previous) {
				return nil
			}
		}
		original := app.DeepCopy()
		metav1.SetMetaDataAnnotation(
			&app.ObjectMeta,
			locoControllerV1.AnnotationCronMissedSavedThrough,
			through.UTC().Format(time.RFC3339),
		)
		patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
		if err := w.client.Patch(ctx, app, patch); err != nil {
			return fmt.Errorf("acknowledge missed ticks of %s: %w", key, err)
		}
		return nil
	})
}

func missedReason(reason locoControllerV1.CronMissedReason) deploymentv1.JobMissedReason {
	switch reason {
	case locoControllerV1.CronMissedClusterDown:
		return deploymentv1.JobMissedReason_JOB_MISSED_REASON_CLUSTER_DOWN
	case locoControllerV1.CronMissedStillRunning:
		return deploymentv1.JobMissedReason_JOB_MISSED_REASON_STILL_RUNNING
	case locoControllerV1.CronMissedBacklog:
		return deploymentv1.JobMissedReason_JOB_MISSED_REASON_BACKLOG
	case locoControllerV1.CronMissedScheduleChanged:
		return deploymentv1.JobMissedReason_JOB_MISSED_REASON_SCHEDULE_CHANGED
	default:
		return deploymentv1.JobMissedReason_JOB_MISSED_REASON_UNSPECIFIED
	}
}
