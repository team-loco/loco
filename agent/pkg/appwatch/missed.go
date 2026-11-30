package appwatch

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// AttachMissed replays the missed ranges every cron placement holds to sink and forwards later
// changes to it.
func (w *Watcher) AttachMissed(sink func(*agentv1.CronMissedReport)) func() {
	return w.missed.Attach(sink)
}

// ClearMissed drops from the cron Application's status the ranges the control plane saved: each
// acked range removes the held range of its reason and from whose to is not later than the acked
// to, so a range that grew since stays to be reported again.
func (w *Watcher) ClearMissed(ctx context.Context, ack *agentv1.CronMissedAck) error {
	key := client.ObjectKey{Namespace: w.namespace, Name: locoControllerV1.ApplicationName(ack.GetPlacementId())}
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
			func(r locoControllerV1.CronMissedRange) bool {
				return slices.ContainsFunc(ack.GetRanges(), func(saved *agentv1.CronMissedRange) bool {
					return covers(saved, r)
				})
			},
		)
		if len(app.Status.Cron.Missed) == held {
			return nil
		}
		patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
		if err := w.client.Status().Patch(ctx, app, patch); err != nil {
			return fmt.Errorf("clear missed ranges of %s: %w", key, err)
		}
		slog.InfoContext(ctx, "cleared saved missed ranges", "placement_id", ack.GetPlacementId(),
			"cleared", held-len(app.Status.Cron.Missed))
		return nil
	})
}

func covers(saved *agentv1.CronMissedRange, held locoControllerV1.CronMissedRange) bool {
	return saved.GetReason() == missedReason(held.Reason) &&
		saved.GetFrom().AsTime().Equal(held.From.Time) &&
		!held.To.After(saved.GetTo().AsTime())
}

func (w *Watcher) observeMissed(placementID string, status *locoControllerV1.CronStatus) {
	if status == nil || len(status.Missed) == 0 {
		w.missed.Forget(placementID)
		return
	}
	report := &agentv1.CronMissedReport{PlacementId: placementID}
	for _, missed := range status.Missed {
		report.Ranges = append(report.Ranges, &agentv1.CronMissedRange{
			From:   timestamppb.New(missed.From.Time),
			To:     timestamppb.New(missed.To.Time),
			Count:  missed.Count,
			Reason: missedReason(missed.Reason),
		})
	}
	w.missed.Publish(placementID, report)
}

func missedReason(reason locoControllerV1.CronMissedReason) deploymentv1.CronMissedReason {
	switch reason {
	case locoControllerV1.CronMissedClusterDown:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_CLUSTER_DOWN
	case locoControllerV1.CronMissedStillRunning:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_STILL_RUNNING
	case locoControllerV1.CronMissedPaused:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_PAUSED
	case locoControllerV1.CronMissedBacklog:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_BACKLOG
	case locoControllerV1.CronMissedScheduleChanged:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_SCHEDULE_CHANGED
	default:
		return deploymentv1.CronMissedReason_CRON_MISSED_REASON_UNSPECIFIED
	}
}
