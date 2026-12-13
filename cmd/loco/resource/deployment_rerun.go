package resource

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/deploywatch"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

var errRollbackTarget = errors.New("cannot roll back to a deployment that never ran")

// canRollBackTo is whether the deployment ran; the dashboard offers the same deployments.
func canRollBackTo(d *deploymentv1.Deployment) bool {
	switch d.GetStatus() {
	case deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED,
		deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CRASHED:
		return false
	default:
		return true
	}
}

func newDeploymentRedeployCmd() *cobra.Command {
	return newDeploymentRerunCmd(
		deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_REDEPLOY,
		"redeploy <deployment-id>",
		"Run a deployment again",
		`Run a deployment again in the regions it ran in, as a new deployment with the same version and
settings. The resource's current deployment moves to the new one once its replicas are ready.

Without --yes the command asks first. --wait follows the new deployment until it runs, and fails
if it does not.

Examples:
  loco deployment redeploy 0199b6c4-5d1e-7f00-8000-000000000001
  loco deployment redeploy 0199b6c4-5d1e-7f00-8000-000000000001 --yes --wait
  loco deployment redeploy 0199b6c4-5d1e-7f00-8000-000000000001 --yes -o json`,
		"Redeploy %s from deployment %s in %s?",
	)
}

func newDeploymentRollbackCmd() *cobra.Command {
	return newDeploymentRerunCmd(
		deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK,
		"rollback <deployment-id>",
		"Put an earlier deployment back",
		`Put an earlier deployment back in the regions it ran in, as a new deployment with that
deployment's version and settings. Find the ID with loco deployment list. A deployment that failed
or crashed cannot be rolled back to.

Without --yes the command asks first. --wait follows the new deployment until it runs, and fails
if it does not.

Examples:
  loco deployment rollback 0199b6c4-5d1e-7f00-8000-000000000001
  loco deployment rollback 0199b6c4-5d1e-7f00-8000-000000000001 --yes --wait
  loco deployment rollback 0199b6c4-5d1e-7f00-8000-000000000001 --yes -o json`,
		"Roll %s back to deployment %s in %s?",
	)
}

// newDeploymentRerunCmd builds the command that creates a deployment from an earlier one with the
// given trigger. question takes the resource name, the source deployment ID and the regions.
func newDeploymentRerunCmd(
	trigger deploymentv1.DeploymentTrigger, use, short, long, question string,
) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Long:  long,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDeploymentRerun(cmd, args[0], trigger, question)
		},
	}
	cmd.Flags().String("host", "", "API host URL")
	cmd.Flags().BoolP("yes", "y", false, "Skip the confirmation prompt")
	cmd.Flags().Bool("wait", false, "Wait until the new deployment runs, and fail if it does not")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func runDeploymentRerun(
	cmd *cobra.Command, sourceID string, trigger deploymentv1.DeploymentTrigger, question string,
) error {
	wait, err := cmd.Flags().GetBool("wait")
	if err != nil {
		return fmt.Errorf("error reading wait flag: %w", err)
	}
	asJSON := cmdutil.JSONOutput(cmd)
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	t, err := cmdutil.ResolveLogin(cmd)
	if err != nil {
		return err
	}
	got, err := t.Clients.Deployment.GetDeployment(ctx, &deploymentv1.GetDeploymentRequest{DeploymentId: sourceID})
	if err != nil {
		return fmt.Errorf("get deployment %s: %w", sourceID, err)
	}
	source := got.GetDeployment()
	if trigger == deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK && !canRollBackTo(source) {
		return fmt.Errorf(
			"%w: deployment %s is %s",
			errRollbackTarget,
			sourceID,
			deploymentStatusLabel(source.GetStatus()),
		)
	}
	var regions []string
	for _, placement := range source.GetPlacements() {
		regions = append(regions, placement.GetRegion())
	}
	confirmed, err := cmdutil.Confirm(
		cmd,
		fmt.Sprintf(question, source.GetResourceName(), sourceID, strings.Join(regions, ", ")),
	)
	if err != nil || !confirmed {
		return err
	}
	created, err := t.Clients.Deployment.CreateDeployment(ctx, &deploymentv1.CreateDeploymentRequest{
		ResourceId:         source.GetResourceId(),
		EnvironmentId:      source.GetEnvironmentId(),
		Regions:            regions,
		Trigger:            trigger,
		SourceDeploymentId: sourceID,
	})
	if err != nil {
		return fmt.Errorf("create deployment from %s: %w", sourceID, err)
	}
	out := cmd.OutOrStdout()
	if asJSON {
		err = cmdutil.WriteJSON(out, created)
	} else {
		_, err = fmt.Fprintf(out, "Deployment: %s\n", created.GetDeploymentId())
	}
	if err != nil {
		return err
	}
	if !wait {
		return nil
	}
	subject := fmt.Sprintf("for %s in %s", source.GetResourceName(), strings.Join(regions, ", "))
	if !asJSON {
		return deploywatch.Wait(ctx, t.Clients.Deployment, out, created.GetDeploymentId(), subject)
	}
	final, err := followDeployment(ctx, t, out, created.GetDeploymentId(), true)
	if err != nil {
		return err
	}
	return deploywatch.Report(cmd.ErrOrStderr(), created.GetDeploymentId(), subject, final)
}
