package resource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/deploywatch"
	"github.com/team-loco/loco/cmd/internal/paginate"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var errDeploymentNotRunning = errors.New("deployment did not run")

const (
	defaultDeploymentListLimit = 20
	deploymentStatusPrefix     = "DEPLOYMENT_STATUS_"
	deploymentTriggerPrefix    = "DEPLOYMENT_TRIGGER_"
	maxDeploymentPageSize      = 200
)

// BuildDeploymentCmd creates the "deployment" parent command.
func BuildDeploymentCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "deployment",
		Aliases: []string{"deployments"},
		Short:   "Inspect deployments",
		Long:    "Commands for the rollouts `loco deploy` and the dashboard start.",
	}
	cmd.AddCommand(
		newDeploymentListCmd(),
		newDeploymentGetCmd(),
		newDeploymentRedeployCmd(),
		newDeploymentRollbackCmd(),
	)
	return cmd
}

func newDeploymentListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list [name]",
		Short: "List deployments, newest first",
		Long: `List a resource's deployments in one environment, newest first. Without a name, list every
deployment in the workspace's environment. --env or LOCO_ENV names the environment; a workspace
with a single environment uses it.

--status is one of building, deploying, running, failed, canceled, superseded, degraded, crashed.

Examples:
  loco deployment list myapp
  loco deployment list --status failed --status crashed -n 50
  loco deployment list myapp -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			return runDeploymentList(cmd, name)
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmd.Flags().IntP("limit", "n", defaultDeploymentListLimit, "Number of deployments to show")
	cmd.Flags().StringSlice("status", nil, "Only deployments with this status; repeat for several")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func runDeploymentList(cmd *cobra.Command, name string) error {
	asJSON := cmdutil.JSONOutput(cmd)
	limit, err := cmd.Flags().GetInt("limit")
	if err != nil {
		return fmt.Errorf("error reading limit flag: %w", err)
	}
	if limit < 1 {
		return errors.New("--limit must be at least 1")
	}
	statuses, err := readDeploymentStatuses(cmd)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	t, err := cmdutil.ResolveTarget(ctx, cmd)
	if err != nil {
		return err
	}
	t, err = t.WithEnvironment(ctx, cmd, false)
	if err != nil {
		return err
	}
	req := &deploymentv1.ListDeploymentsRequest{
		EnvironmentId: t.Environment.GetId(),
		Statuses:      statuses,
	}
	if name == "" {
		req.WorkspaceId = t.WorkspaceID
	} else {
		resource, serviceErr := t.Service(ctx, name)
		if serviceErr != nil {
			return serviceErr
		}
		req.ResourceId = resource.GetId()
	}

	req.PageSize = int32(min(limit, maxDeploymentPageSize))
	deployments, err := paginate.First(limit, func(token string) ([]*deploymentv1.Deployment, string, error) {
		req.PageToken = token
		resp, listErr := t.Clients.Deployment.ListDeployments(ctx, req)
		if listErr != nil {
			return nil, "", listErr
		}
		return resp.GetDeployments(), resp.GetNextPageToken(), nil
	})
	if err != nil {
		return fmt.Errorf("list deployments: %w", err)
	}

	if asJSON {
		return cmdutil.WriteJSON(cmd.OutOrStdout(), &deploymentv1.ListDeploymentsResponse{Deployments: deployments})
	}
	if len(deployments) == 0 {
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "No deployments match.")
		return err
	}
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tRESOURCE\tSTATUS\tBUILD OR IMAGE\tCREATED\tTRIGGERED BY")
	for _, d := range deployments {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			d.GetId(),
			dashIfEmpty(d.GetResourceName()),
			deploymentStatusLabel(d.GetStatus()),
			dashIfEmpty(deploymentSource(d)),
			dashIfEmpty(rfc3339(d.GetCreatedAt())),
			dashIfEmpty(deploymentTriggeredBy(d)),
		)
	}
	return w.Flush()
}

func readDeploymentStatuses(cmd *cobra.Command) ([]deploymentv1.DeploymentStatus, error) {
	names, err := cmd.Flags().GetStringSlice("status")
	if err != nil {
		return nil, fmt.Errorf("error reading status flag: %w", err)
	}
	var statuses []deploymentv1.DeploymentStatus
	for _, name := range names {
		status, parseErr := parseEnum[deploymentv1.DeploymentStatus](
			name, "status", deploymentStatusPrefix, deploymentv1.DeploymentStatus_value,
		)
		if parseErr != nil {
			return nil, parseErr
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

func deploymentStatusLabel(status deploymentv1.DeploymentStatus) string {
	return knownLabel(status.String(), deploymentStatusPrefix)
}

// deploymentSource is the image or build the deployment runs. A list summary carries it in Build,
// GetDeployment in the spec.
func deploymentSource(d *deploymentv1.Deployment) string {
	build := d.GetBuild()
	if build == nil {
		build = d.GetSpec().GetService().GetBuild()
	}
	if build == nil {
		build = d.GetSpec().GetJob().GetBuild()
	}
	if build.GetImage() != "" {
		return build.GetImage()
	}
	if build.GetBuildId() != "" {
		return "build " + build.GetBuildId()
	}
	for _, placement := range d.GetPlacements() {
		if placement.GetImage() != "" {
			return placement.GetImage()
		}
	}
	return ""
}

// deploymentTriggeredBy names who requested the deployment, or what kind of rollout it is.
func deploymentTriggeredBy(d *deploymentv1.Deployment) string {
	if name := d.GetRequestedBy().GetName(); name != "" {
		return name
	}
	return knownLabel(d.GetTrigger().String(), deploymentTriggerPrefix)
}

func newDeploymentGetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "get <deployment-id>",
		Short: "Show one deployment",
		Long: `Show one deployment. With --follow, keep running until the deployment finishes and print each
status change; Ctrl-C stops following without canceling the deployment.

Examples:
  loco deployment get 0199b6c4-5d1e-7f00-8000-000000000001
  loco deployment get 0199b6c4-5d1e-7f00-8000-000000000001 --follow -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDeploymentGet(cmd, args[0])
		},
	}
	cmd.Flags().String("host", "", "API host URL")
	cmd.Flags().BoolP("follow", "f", false, "Follow the deployment until it finishes")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func runDeploymentGet(cmd *cobra.Command, id string) error {
	asJSON := cmdutil.JSONOutput(cmd)
	follow, err := cmd.Flags().GetBool("follow")
	if err != nil {
		return fmt.Errorf("error reading follow flag: %w", err)
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	t, err := cmdutil.ResolveLogin(cmd)
	if err != nil {
		return err
	}
	if follow {
		_, err = followDeployment(ctx, t, cmd.OutOrStdout(), id, asJSON)
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	resp, err := t.Clients.Deployment.GetDeployment(ctx, &deploymentv1.GetDeploymentRequest{DeploymentId: id})
	if err != nil {
		return fmt.Errorf("get deployment %s: %w", id, err)
	}
	if asJSON {
		return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
	}
	return writeDeploymentDetails(cmd.OutOrStdout(), resp.GetDeployment())
}

func writeDeploymentDetails(out io.Writer, d *deploymentv1.Deployment) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	rows := [][2]string{
		{"ID", d.GetId()},
		{"Resource", d.GetResourceName()},
		{"Environment", d.GetEnvironmentId()},
		{"Status", deploymentStatusLabel(d.GetStatus())},
		{"Triggered by", deploymentTriggeredBy(d)},
		{"Image", deploymentSource(d)},
		{"Commit", d.GetCommit().GetSha()},
		{"Created", rfc3339(d.GetCreatedAt())},
	}
	if d.GetStartedAt() != nil {
		rows = append(rows, [2]string{"Started", rfc3339(d.GetStartedAt())})
	}
	if d.GetCompletedAt() != nil {
		rows = append(rows, [2]string{"Completed", rfc3339(d.GetCompletedAt())})
	}
	for _, row := range rows {
		if row[1] != "" {
			fmt.Fprintf(w, "%s:\t%s\n", row[0], row[1])
		}
	}
	for _, placement := range d.GetPlacements() {
		fmt.Fprintf(w, "Region %s:\t%s, %d replicas\n",
			placement.GetRegion(), dashIfEmpty(knownLabel(placement.GetStatus().String(), "PLACEMENT_STATUS_")),
			placement.GetDesiredReplicas())
	}
	return w.Flush()
}

// followDeployment prints the deployment's status when it first arrives and each time it changes,
// and returns the deployment once it has ended.
func followDeployment(
	ctx context.Context, t cmdutil.Target, out io.Writer, id string, asJSON bool,
) (*deploymentv1.Deployment, error) {
	last := deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_UNSPECIFIED
	return deploywatch.Follow(
		ctx,
		t.Clients.Deployment,
		id,
		func(event *deploymentv1.WatchDeploymentResponse) error {
			if status := event.GetDeployment().GetStatus(); status != last {
				last = status
				return writeStatusChange(out, event, asJSON)
			}
			return nil
		},
	)
}

func writeStatusChange(out io.Writer, event *deploymentv1.WatchDeploymentResponse, asJSON bool) error {
	if asJSON {
		return cmdutil.WriteJSON(out, event)
	}
	label := deploymentStatusLabel(event.GetDeployment().GetStatus())
	_, err := fmt.Fprintf(out, "%s  %s\n", rfc3339(timestamppb.Now()), label)
	return err
}
