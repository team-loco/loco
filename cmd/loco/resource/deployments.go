package resource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"text/tabwriter"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

const (
	defaultDeploymentListLimit = 20
	deploymentStatusPrefix     = "DEPLOYMENT_STATUS_"
	deploymentTriggerPrefix    = "DEPLOYMENT_TRIGGER_"
	watchRetryDelay            = time.Second
)

// BuildDeploymentsCmd creates the "deployments" parent command.
func BuildDeploymentsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "deployments",
		Short: "Inspect deployments",
		Long:  "Commands for the rollouts `loco deploy` and the dashboard start.",
	}
	cmd.AddCommand(newDeploymentsListCmd(), newDeploymentsGetCmd())
	return cmd
}

func newDeploymentsListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list [name]",
		Short: "List deployments, newest first",
		Long: `List a resource's deployments in one environment, newest first. Without a name, list every
deployment in the workspace's environment. --env or LOCO_ENV names the environment; a workspace
with a single environment uses it.

--status is one of building, deploying, running, failed, canceled, superseded, degraded, crashed.

Examples:
  loco deployments list myapp
  loco deployments list --status failed --status crashed -n 50
  loco deployments list myapp -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			return runDeploymentsList(cmd, name)
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmd.Flags().IntP("limit", "n", defaultDeploymentListLimit, "Number of deployments to show")
	cmd.Flags().StringSlice("status", nil, "Only deployments with this status; repeat for several")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func runDeploymentsList(cmd *cobra.Command, name string) error {
	asJSON, err := cmdutil.JSONOutput(cmd)
	if err != nil {
		return err
	}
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

	var deployments []*deploymentv1.Deployment
	for len(deployments) < limit {
		resp, listErr := t.Clients.Deployment.ListDeployments(ctx, req)
		if listErr != nil {
			return fmt.Errorf("list deployments: %w", listErr)
		}
		deployments = append(deployments, resp.GetDeployments()...)
		req.PageToken = resp.GetNextPageToken()
		if req.GetPageToken() == "" {
			break
		}
	}
	deployments = deployments[:min(len(deployments), limit)]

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
			rfc3339(d.GetCreatedAt().AsTime()),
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
		status, ok := deploymentv1.DeploymentStatus_value[deploymentStatusPrefix+strings.ToUpper(name)]
		if !ok || status == 0 {
			return nil, fmt.Errorf("invalid --status %q", name)
		}
		statuses = append(statuses, deploymentv1.DeploymentStatus(status))
	}
	return statuses, nil
}

func deploymentStatusLabel(status deploymentv1.DeploymentStatus) string {
	return knownLabel(status.String(), deploymentStatusPrefix)
}

func deploymentSource(d *deploymentv1.Deployment) string {
	if image := d.GetBuild().GetImage(); image != "" {
		return image
	}
	if buildID := d.GetBuild().GetBuildId(); buildID != "" {
		return "build " + buildID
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

func rfc3339(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func newDeploymentsGetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "get <deployment-id>",
		Short: "Show one deployment",
		Long: `Show one deployment. With --follow, keep running until the deployment finishes and print each
status change; Ctrl-C stops following without canceling the deployment.

Examples:
  loco deployments get 0199b6c4-5d1e-7f00-8000-000000000001
  loco deployments get 0199b6c4-5d1e-7f00-8000-000000000001 --follow -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDeploymentsGet(cmd, args[0])
		},
	}
	cmd.Flags().String("host", "", "API host URL")
	cmd.Flags().BoolP("follow", "f", false, "Follow the deployment until it finishes")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func runDeploymentsGet(cmd *cobra.Command, id string) error {
	asJSON, err := cmdutil.JSONOutput(cmd)
	if err != nil {
		return err
	}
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
		err = followDeployment(ctx, t, cmd.OutOrStdout(), id, asJSON)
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
		{"Created", rfc3339(d.GetCreatedAt().AsTime())},
	}
	if d.GetStartedAt() != nil {
		rows = append(rows, [2]string{"Started", rfc3339(d.GetStartedAt().AsTime())})
	}
	if d.GetCompletedAt() != nil {
		rows = append(rows, [2]string{"Completed", rfc3339(d.GetCompletedAt().AsTime())})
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
// and returns once the deployment has finished. A dropped stream is reopened.
func followDeployment(ctx context.Context, t cmdutil.Target, out io.Writer, id string, asJSON bool) error {
	last := deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_UNSPECIFIED
	for {
		stream, err := t.Clients.Deployment.WatchDeployment(ctx, &deploymentv1.WatchDeploymentRequest{DeploymentId: id})
		if err == nil {
			for {
				event, receiveErr := stream.Receive()
				if receiveErr != nil {
					err = errors.Join(receiveErr, stream.Close())
					break
				}
				current := event.GetDeployment()
				if current.GetStatus() != last {
					last = current.GetStatus()
					if writeErr := writeStatusChange(out, event, asJSON); writeErr != nil {
						return errors.Join(writeErr, stream.Close())
					}
				}
				if deploymentFinished(current) {
					return stream.Close()
				}
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !errors.Is(err, io.EOF) && connect.CodeOf(err) != connect.CodeUnavailable &&
			connect.CodeOf(err) != connect.CodeDeadlineExceeded {
			return fmt.Errorf("watch deployment %s: %w", id, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(watchRetryDelay):
		}
	}
}

func writeStatusChange(out io.Writer, event *deploymentv1.WatchDeploymentResponse, asJSON bool) error {
	if asJSON {
		return cmdutil.WriteJSON(out, event)
	}
	label := deploymentStatusLabel(event.GetDeployment().GetStatus())
	_, err := fmt.Fprintf(out, "%s  %s\n", rfc3339(time.Now()), label)
	return err
}

// deploymentFinished is whether the deployment reached an end state: running and serving, replaced,
// or ended without serving. A running deployment that has not started is still rolling out.
func deploymentFinished(d *deploymentv1.Deployment) bool {
	switch d.GetStatus() {
	case deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING:
		return d.GetStartedAt() != nil
	case deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_SUPERSEDED,
		deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED,
		deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CRASHED,
		deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELED:
		return true
	default:
		return false
	}
}
