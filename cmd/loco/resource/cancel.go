package resource

import (
	"errors"
	"fmt"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

var errNothingToCancel = errors.New("no deployment is building or rolling out")

func newCancelCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cancel <name>",
		Short: "Cancel a deployment that is building or rolling out, or a job's run",
		Long: `Cancel the newest deployment of a service or job that is still building or rolling out
in one environment.

Regions the deployment does not run yet go back to the version that served them before; regions
it already runs keep it. --env or LOCO_ENV names the environment; a workspace with a single
environment uses it.

With --run, stop one pending or running run of a job instead; a run that already ended
stays as it is.

Examples:
  loco resource cancel web --env production
  loco resource cancel nightly-backup --run 0199b6c4-5d1e-7f00-8000-000000000001`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			runID, err := cmd.Flags().GetString("run")
			if err != nil {
				return fmt.Errorf("error reading run flag: %w", err)
			}
			if runID != "" {
				return cancelRun(cmd, args[0], runID)
			}
			ctx := cmd.Context()
			target, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			target, err = target.WithEnvironment(ctx, cmd, false)
			if err != nil {
				return err
			}
			resource, err := target.Service(ctx, args[0])
			if err != nil {
				return err
			}
			if cmdutil.IsBucket(resource) {
				return fmt.Errorf("%s %w", args[0], cmdutil.ErrIsBucket)
			}
			listed, err := target.Clients.Deployment.ListDeployments(ctx, &deploymentv1.ListDeploymentsRequest{
				ResourceId: resource.GetId(), EnvironmentId: target.Environment.GetId(),
			})
			if err != nil {
				return fmt.Errorf("list deployments of %q: %w", args[0], err)
			}
			var inFlight *deploymentv1.Deployment
			for _, deployment := range listed.GetDeployments() {
				if cancelable(deployment) {
					inFlight = deployment
					break
				}
			}
			if inFlight == nil {
				return fmt.Errorf("%w for %s in %s", errNothingToCancel, args[0], target.Environment.GetSlug())
			}
			canceled, err := target.Clients.Deployment.CancelDeployment(ctx, &deploymentv1.CancelDeploymentRequest{
				DeploymentId: inFlight.GetId(),
			})
			if connect.CodeOf(err) == connect.CodeFailedPrecondition {
				return fmt.Errorf("deployment %s of %s in %s already finished or runs in every region, "+
					"so there is nothing to cancel", inFlight.GetId(), args[0], target.Environment.GetSlug())
			}
			if err != nil {
				return fmt.Errorf("cancel deployment %s: %w", inFlight.GetId(), err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), canceled)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Canceled deployment %s of %s in %s\n",
				inFlight.GetId(), args[0], target.Environment.GetSlug())
			return nil
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().String("run", "", "ID of a job's run to cancel")
	cmd.MarkFlagsMutuallyExclusive("run", "env")
	return cmd
}

// cancelable is whether a deployment still builds or rolls out, or serves without ever having been ready.
// The API's inFlight (api/service/deployment_cancel.go) owns this rule; its placement check can still refuse
// a deployment this accepts once every region runs it.
func cancelable(deployment *deploymentv1.Deployment) bool {
	switch deployment.GetStatus() {
	case deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_BUILDING,
		deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_DEPLOYING:
		return true
	case deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING,
		deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_DEGRADED:
		return deployment.GetStartedAt() == nil
	default:
		return false
	}
}
