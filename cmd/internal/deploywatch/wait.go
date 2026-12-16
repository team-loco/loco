package deploywatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/team-loco/loco/cmd/internal/problemfacts"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
)

// ErrNotRunning is returned by Wait when the deployment failed, crashed or was canceled.
var ErrNotRunning = errors.New("deployment did not run")

// Wait prints the deployment's activity and each region's placement changes until it ends. It
// returns nil when the deployment runs or a newer one replaced it, and an error wrapping
// ErrNotRunning when it failed, crashed or was canceled. subject names what it deploys, such as
// "for web in us-ca-1".
func Wait(
	ctx context.Context,
	client deploymentv1connect.DeploymentServiceClient,
	w io.Writer,
	id, subject string,
) error {
	states := map[string]deploymentv1.PlacementStatus{}
	current, err := Follow(ctx, client, id, func(event *deploymentv1.WatchDeploymentResponse) error {
		for _, entry := range event.GetActivity() {
			line := problemfacts.Line(entry.GetMessage(), entry.GetDetail(), problemfacts.Of(entry.GetFacts()))
			if _, err := fmt.Fprintln(w, withSource(line, entry.GetRegion(), entry.GetReplicaName())); err != nil {
				return err
			}
		}
		return writePlacementChanges(w, states, event.GetDeployment())
	})
	if err != nil {
		return err
	}
	return Report(w, id, subject, current)
}

// Report prints how an ended deployment finished and returns nil when it runs or a newer
// deployment replaced it, and an error wrapping ErrNotRunning otherwise.
func Report(w io.Writer, id, subject string, current *deploymentv1.Deployment) error {
	var err error
	if running := keptRunning(current); running != "" {
		_, err = fmt.Fprintf(w, "Deployment %s %s is unchanged; deployment %s already runs it.\n", id, subject, running)
		return err
	}
	switch current.GetStatus() {
	case deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING,
		deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_SUPERSEDED:
		_, err = fmt.Fprintf(w, "Deployment %s %s is running.\n", id, subject)
		return err
	}
	outcome := "failed"
	if current.GetStatus() == deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CRASHED {
		outcome = "crashed"
	}
	if current.GetStatus() == deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELED {
		outcome = "was canceled"
		if by := current.GetCanceledBy().GetName(); by != "" {
			outcome += " by " + by
		} else if newer := supersededBy(current); newer != "" {
			_, err = fmt.Fprintf(w, "Deployment %s %s was superseded by %s.\n", id, subject, newer)
			return err
		}
	}
	return fmt.Errorf("%w: deployment %s %s %s%s", ErrNotRunning, id, subject, outcome, placementProblems(current))
}

// writePlacementChanges prints one line for each region whose placement status changed.
func writePlacementChanges(
	w io.Writer,
	states map[string]deploymentv1.PlacementStatus,
	deployment *deploymentv1.Deployment,
) error {
	for _, placement := range deployment.GetPlacements() {
		region, status := placement.GetRegion(), placement.GetStatus()
		if status == deploymentv1.PlacementStatus_PLACEMENT_STATUS_UNSPECIFIED || states[region] == status {
			continue
		}
		states[region] = status
		label := strings.ToLower(strings.TrimPrefix(status.String(), "PLACEMENT_STATUS_"))
		if status == deploymentv1.PlacementStatus_PLACEMENT_STATUS_PENDING {
			label = "waiting for the build"
		}
		if unchanged(placement) {
			label = "unchanged"
		}
		if _, err := fmt.Fprintln(w, withSource(label, region)); err != nil {
			return err
		}
	}
	return nil
}

// keptRunning is the deployment that runs every region of a deployment that changed nothing, or "".
func keptRunning(deployment *deploymentv1.Deployment) string {
	placements := deployment.GetPlacements()
	changed := func(placement *deploymentv1.DeploymentPlacement) bool { return !unchanged(placement) }
	if len(placements) == 0 || slices.ContainsFunc(placements, changed) {
		return ""
	}
	return placements[0].GetSupersededBy()
}

// unchanged is whether the API left the region to the deployment that already ran the same image
// and configuration: it is superseded without ever starting, which no replacement after a rollout does.
func unchanged(placement *deploymentv1.DeploymentPlacement) bool {
	endedUnstarted := placement.GetStatus() == deploymentv1.PlacementStatus_PLACEMENT_STATUS_SUPERSEDED &&
		placement.GetStartedAt() == nil
	return endedUnstarted && placement.GetSupersededBy() != ""
}

// supersededBy is the newer deployment that replaced one of the deployment's regions, if any.
func supersededBy(deployment *deploymentv1.Deployment) string {
	for _, placement := range deployment.GetPlacements() {
		if placement.GetSupersededBy() != "" {
			return placement.GetSupersededBy()
		}
	}
	return ""
}

// placementProblems lists the problem of each region that reports one, naming the region when
// the deployment has several.
func placementProblems(deployment *deploymentv1.Deployment) string {
	var problems []string
	for _, placement := range deployment.GetPlacements() {
		problem := placement.GetProblem()
		if problem == nil {
			continue
		}
		message := problemfacts.Line(problem.GetMessage(), problem.GetDetail(), problemfacts.Of(problem.GetFacts()))
		if len(deployment.GetPlacements()) > 1 {
			message = placement.GetRegion() + ": " + message
		}
		problems = append(problems, message)
	}
	if len(problems) == 0 {
		return ""
	}
	return ": " + strings.Join(problems, "; ")
}

// withSource prefixes a line with the region and replica it is about, such as "us-ca-1 web-1: Serving traffic".
func withSource(line string, source ...string) string {
	source = slices.DeleteFunc(source, func(part string) bool { return part == "" })
	if len(source) == 0 {
		return line
	}
	return strings.Join(source, " ") + ": " + line
}
