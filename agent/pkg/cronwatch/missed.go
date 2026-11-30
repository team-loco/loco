package cronwatch

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// MissedReport describes the missed ranges a cron placement holds, or nil when it holds none.
func MissedReport(placementID string, status *locoControllerV1.CronStatus) *agentv1.CronMissedReport {
	if status == nil || len(status.Missed) == 0 {
		return nil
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
	return report
}

// AcknowledgeMissed records saved missed ranges for Run to drop from the placement's status.
func (w *Watcher) AcknowledgeMissed(ack *agentv1.CronMissedAck) {
	w.mu.Lock()
	w.missed[ack.GetPlacementId()] = append(w.missed[ack.GetPlacementId()], ack.GetRanges()...)
	w.mu.Unlock()
	w.notify()
}

func (w *Watcher) clearMissed(ctx context.Context) {
	w.mu.Lock()
	pending := make(map[string][]*agentv1.CronMissedRange, len(w.missed))
	maps.Copy(pending, w.missed)
	w.mu.Unlock()
	for placementID, ranges := range pending {
		if err := w.dropSaved(ctx, placementID, ranges); err != nil {
			slog.WarnContext(ctx, "failed to clear saved missed ranges", "placement_id", placementID, "error", err)
			continue
		}
		w.mu.Lock()
		w.missed[placementID] = w.missed[placementID][len(ranges):]
		if len(w.missed[placementID]) == 0 {
			delete(w.missed, placementID)
		}
		w.mu.Unlock()
	}
}

// dropSaved removes from the placement's status every held range a saved range covers.
func (w *Watcher) dropSaved(ctx context.Context, placementID string, saved []*agentv1.CronMissedRange) error {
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
			func(r locoControllerV1.CronMissedRange) bool {
				return slices.ContainsFunc(saved, func(s *agentv1.CronMissedRange) bool { return covers(s, r) })
			},
		)
		if len(app.Status.Cron.Missed) == held {
			return nil
		}
		patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
		if err := w.client.Status().Patch(ctx, app, patch); err != nil {
			return fmt.Errorf("clear missed ranges of %s: %w", key, err)
		}
		return nil
	})
}

// covers reports whether saved is the same range as held, or held has not grown past it.
func covers(saved *agentv1.CronMissedRange, held locoControllerV1.CronMissedRange) bool {
	sameRange := saved.GetReason() == missedReason(held.Reason) && saved.GetFrom().AsTime().Equal(held.From.Time)
	if !sameRange {
		return false
	}
	grown := held.To.After(saved.GetTo().AsTime())
	return !grown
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
