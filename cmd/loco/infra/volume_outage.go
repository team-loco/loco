package infra

import (
	"fmt"
	"io"
	"slices"

	"charm.land/lipgloss/v2"

	"github.com/team-loco/loco/cmd/internal/ui"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/internal/locofile"
)

// warnVolumeOutages names each built service whose deploy stops its running version for its volume and whose
// operation in the plan does not say it: the plan compares settings, and a new build alone changes none.
func warnVolumeOutages(
	w io.Writer, services map[string]locofile.Service, targets []buildTarget, operations []*planv1.PlanOperation,
) error {
	for _, target := range targets {
		if services[target.name].Volume == nil || planCoversOutage(operations, target.name) {
			continue
		}
		text := fmt.Sprintf("Warning: deploying %s %s.", target.name, locofile.VolumeOutageWarning)
		if _, err := lipgloss.Fprintln(w, lipgloss.NewStyle().Foreground(ui.Warn).Render(text)); err != nil {
			return err
		}
	}
	return nil
}

// planCoversOutage reports whether the service's operation carries the warning, or starts a service that does
// not run.
func planCoversOutage(operations []*planv1.PlanOperation, service string) bool {
	index := slices.IndexFunc(operations, func(op *planv1.PlanOperation) bool { return op.GetService() == service })
	if index < 0 {
		return false
	}
	op := operations[index]
	if op.GetKind() == planv1.PlanOperationKind_PLAN_OPERATION_KIND_CREATE {
		return true
	}
	return slices.Contains(op.GetWarnings(), locofile.VolumeOutageWarning) ||
		slices.ContainsFunc(
			op.GetChanges(),
			func(change *planv1.FieldChange) bool { return change.GetPath() == "enabled" },
		)
}
