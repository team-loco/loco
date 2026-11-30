package appwatch

import (
	"github.com/team-loco/loco/agent/pkg/cronwatch"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// AttachMissed replays every cron placement's held missed ranges to sink and forwards later changes.
func (w *Watcher) AttachMissed(sink func(*agentv1.CronMissedReport)) func() {
	return w.missed.Attach(sink)
}

func (w *Watcher) observeMissed(placementID string, status *locoControllerV1.CronStatus) {
	report := cronwatch.MissedReport(placementID, status)
	if report == nil {
		w.missed.Forget(placementID)
		return
	}
	w.missed.Publish(placementID, report)
}
