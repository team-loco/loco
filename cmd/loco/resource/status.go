package resource

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/problemfacts"
	"github.com/team-loco/loco/cmd/internal/ui"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	notDeployedMessage   = "Not deployed to any environment."
	placementPhasePrefix = "PLACEMENT_STATUS_"
	headerRegion         = "REGION"
)

var (
	sectionStyle = lipgloss.NewStyle().MarginLeft(2)
	tableMargin  = lipgloss.NewStyle().Margin(0, 2, 1, 2)
)

func newStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status <name>",
		Short: "Show service, job, bucket or volume status",
		Long: `Display the current status of a service, job, bucket or volume. For a job it shows the schedule,
the next scheduled time, the last and active run in each region, recent runs and scheduled
times that started no run. For a bucket it shows, per environment, its state, region,
address and expiry rules. For a volume it shows, per environment, its state, region, size,
used space, and the service or job it is attached to.

Examples:
  loco resource status myapp
  loco resource status myapp --output json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name := args[0]

			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			resource, err := t.Service(ctx, name)
			if err != nil {
				return err
			}

			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), &resourcev1.GetResourceResponse{Resource: resource})
			}

			if cmdutil.IsBucket(resource) {
				return renderBucketStatus(cmd.OutOrStdout(), name, resource)
			}
			if cmdutil.IsVolume(resource) {
				return renderVolumeStatus(ctx, t, cmd.OutOrStdout(), cmd.ErrOrStderr(), resource)
			}
			if cmdutil.IsJob(resource) {
				return renderJobStatus(ctx, t, cmd.OutOrStdout(), cmd.ErrOrStderr(), resource)
			}
			return renderStatusView(cmd.OutOrStdout(), name, resource)
		},
	}

	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddOutputFlag(cmd)

	return cmd
}

func renderStatusView(stdout io.Writer, name string, resource *resourcev1.Resource) error {
	if err := renderStatusHeader(stdout, "Service", name); err != nil {
		return err
	}

	statuses := resource.GetEnvironmentStatuses()
	if len(statuses) == 0 {
		_, err := lipgloss.Fprintln(stdout, sectionStyle.Render(notDeployedMessage))
		return err
	}
	now := time.Now()
	for _, environment := range statuses {
		url := publicURLLabel(resource, environment.GetEnvironmentId())
		if err := renderEnvironmentStatus(stdout, environment, url, now); err != nil {
			return err
		}
	}
	return nil
}

// renderStatusHeader prints the "<kind> Status" title and the box that names the resource.
func renderStatusHeader(stdout io.Writer, kind, name string) error {
	title := lipgloss.NewStyle().Foreground(ui.Accent).Bold(true).MarginBottom(1).Render(kind + " Status")
	if _, err := lipgloss.Fprintln(stdout, title); err != nil {
		return err
	}
	label := lipgloss.NewStyle().Foreground(ui.Fg3).Width(18).Render(kind + ":")
	value := lipgloss.NewStyle().Foreground(ui.Fg).Bold(true).Render(name)
	block := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(ui.Line2).
		Padding(1, 2).Margin(1, 2).Render(label + " " + value)
	_, err := lipgloss.Fprintln(stdout, block)
	return err
}

func renderEnvironmentStatus(
	stdout io.Writer,
	environment *resourcev1.EnvironmentStatus,
	url string,
	now time.Time,
) error {
	if err := renderEnvironmentHeading(stdout, environment, now); err != nil {
		return err
	}
	if _, err := lipgloss.Fprintln(stdout, sectionStyle.Render("URL: "+url)); err != nil {
		return err
	}

	rows := make([][]string, 0, len(environment.GetRegions()))
	for _, region := range environment.GetRegions() {
		ready := strconv.Itoa(int(region.GetReadyReplicas())) + "/" + strconv.Itoa(int(region.GetDesiredReplicas()))
		rows = append(rows, []string{
			region.GetRegion(),
			statusLabel(region.GetStatus()),
			ready,
			placementLabel(region.GetPlacementStatus()),
			regionMessage(region),
		})
	}
	if err := printTable(stdout, []string{headerRegion, "STATUS", "READY", "DEPLOYMENT", "MESSAGE"}, rows); err != nil {
		return err
	}
	for _, region := range environment.GetRegions() {
		if err := renderReplicas(stdout, region, now); err != nil {
			return err
		}
	}
	return nil
}

// regionMessage is the message of the region's problem with its cause and numbers, empty without a problem.
func regionMessage(region *resourcev1.RegionStatus) string {
	return problemfacts.Line(region.GetMessage(), region.GetDetail(), problemfacts.Of(region.GetFacts()))
}

func renderEnvironmentHeading(stdout io.Writer, environment *resourcev1.EnvironmentStatus, now time.Time) error {
	nameStyle := lipgloss.NewStyle().Foreground(ui.Fg).Bold(true)
	status := environment.GetStatus()
	statusStyle := lipgloss.NewStyle().Foreground(statusColor(status))
	heading := nameStyle.Render(environment.GetEnvironmentSlug()) + "  " + statusStyle.Render(statusLabel(status))
	if since := environment.GetStatusSince(); since != nil {
		heading += "  " + lipgloss.NewStyle().Foreground(ui.Fg3).Render("since "+age(now.Sub(since.AsTime()))+" ago")
	}
	_, err := lipgloss.Fprintln(stdout, sectionStyle.Render(heading))
	return err
}

// replicaStateLabel is the replica's state, or Restarting with the restarts its restart policy
// counts, against the on-failure budget, while a replica that restarted has not stopped.
func replicaStateLabel(replica *deploymentv1.Replica) string {
	policy := replica.GetFailurePolicy()
	restarts := len(replica.GetRestartsAt())
	// Replica states are owned by k8sapi/v1alpha1/replicas.go.
	switch state := replica.GetState(); {
	case restarts == 0, state == "Serving", state == "Stopped", state == "Killed":
		return state
	case policy.GetRestartPolicy() == deploymentv1.RestartPolicy_RESTART_POLICY_ON_FAILURE:
		return fmt.Sprintf("Restarting (%d/%d)", restarts, policy.GetMaxRestarts())
	default:
		return fmt.Sprintf("Restarting (%d)", restarts)
	}
}

// renderReplicas prints the replicas the cluster last reported for a region.
func renderReplicas(
	stdout io.Writer,
	region *resourcev1.RegionStatus,
	now time.Time,
) error {
	if len(region.GetReplicas()) == 0 {
		return nil
	}
	heading := lipgloss.NewStyle().Foreground(ui.Fg3).Render(region.GetRegion() + " replicas")
	if _, err := lipgloss.Fprintln(stdout, sectionStyle.Render(heading)); err != nil {
		return err
	}
	rows := make([][]string, 0, len(region.GetReplicas()))
	for _, replica := range region.GetReplicas() {
		lastExit := "—"
		if exit := replica.GetLastExit(); exit != nil {
			lastExit = fmt.Sprintf("%s (%d)", exit.GetReason(), exit.GetExitCode())
			if exit.GetFinishedAt() != nil {
				lastExit += " " + age(now.Sub(exit.GetFinishedAt().AsTime())) + " ago"
			}
		}
		started := "—"
		if replica.GetStartedAt() != nil {
			started = age(now.Sub(replica.GetStartedAt().AsTime()))
		}
		rows = append(rows, []string{
			replica.GetName(),
			replicaStateLabel(replica),
			strconv.Itoa(int(replica.GetRestarts())),
			lastExit,
			started,
			replica.GetNode(),
		})
	}
	if err := printTable(
		stdout,
		[]string{"REPLICA", "STATE", "RESTARTS", "LAST EXIT", "AGE", "NODE"},
		rows,
	); err != nil {
		return err
	}
	if region.GetStatus() != resourcev1.ResourceStatus_RESOURCE_STATUS_UNKNOWN || region.GetReportedAt() == nil {
		return nil
	}
	stale := "last reported " + age(now.Sub(region.GetReportedAt().AsTime())) + " ago"
	_, err := lipgloss.Fprintln(stdout, tableMargin.Render(lipgloss.NewStyle().Foreground(ui.Fg3).Render(stale)))
	return err
}

func printTable(stdout io.Writer, headers []string, rows [][]string) error {
	cellStyle := lipgloss.NewStyle().Padding(0, 1)
	headerStyle := cellStyle.Foreground(ui.Fg3)
	t := table.New().
		Border(lipgloss.NormalBorder()).
		BorderStyle(lipgloss.NewStyle().Foreground(ui.Line2)).
		BorderTop(false).
		BorderBottom(false).
		BorderLeft(false).
		BorderRight(false).
		BorderColumn(false).
		Headers(headers...).
		Rows(rows...).
		StyleFunc(func(row, _ int) lipgloss.Style {
			if row == table.HeaderRow {
				return headerStyle
			}
			return cellStyle
		})
	if width := ui.TerminalWidth(stdout); width > 0 {
		t.Width(max(1, width-tableMargin.GetHorizontalFrameSize())).FitContent()
	}
	_, err := lipgloss.Fprintln(stdout, tableMargin.Render(t.String()))
	return err
}

// factIndent is the left margin of a resource's facts.
const factIndent = "  "

// printFacts prints one fact per line. The terminal wraps a long one, which can still be copied whole.
func printFacts(stdout io.Writer, facts []string) error {
	lines := strings.ReplaceAll(strings.Join(facts, "\n"), "\n", "\n"+factIndent)
	_, err := lipgloss.Fprintln(stdout, factIndent+lines+"\n")
	return err
}

// wrapFact is label and text, wrapped between words at the terminal's width and indented below the text.
func wrapFact(stdout io.Writer, label, text string) string {
	if width := ui.TerminalWidth(stdout); width > 0 {
		text = lipgloss.Wrap(text, max(1, width-len(factIndent)-len(label)), "")
	}
	return label + strings.ReplaceAll(text, "\n", "\n"+strings.Repeat(" ", len(label)))
}

// age is a duration in its largest whole unit, such as 45s, 12m, 3h or 2d.
func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(max(d, 0).Seconds())) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	default:
		return strconv.Itoa(int(d.Hours()/24)) + "d"
	}
}

func statusLabel(status resourcev1.ResourceStatus) string {
	switch status {
	case resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY:
		return "Healthy"
	case resourcev1.ResourceStatus_RESOURCE_STATUS_DEPLOYING:
		return "Deploying"
	case resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED:
		return "Degraded"
	case resourcev1.ResourceStatus_RESOURCE_STATUS_UNAVAILABLE:
		return "Unavailable"
	case resourcev1.ResourceStatus_RESOURCE_STATUS_UNKNOWN:
		return "Unknown"
	case resourcev1.ResourceStatus_RESOURCE_STATUS_PAUSED:
		return "Paused"
	case resourcev1.ResourceStatus_RESOURCE_STATUS_DELETING:
		return "Being deleted"
	case resourcev1.ResourceStatus_RESOURCE_STATUS_UNSPECIFIED:
		return "Not deployed"
	default:
		return status.String()
	}
}

func statusColor(status resourcev1.ResourceStatus) ui.Color {
	switch status {
	case resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY:
		return ui.Ok
	case resourcev1.ResourceStatus_RESOURCE_STATUS_DEPLOYING:
		return ui.Info
	case resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED:
		return ui.Warn
	case resourcev1.ResourceStatus_RESOURCE_STATUS_UNAVAILABLE:
		return ui.Bad
	case resourcev1.ResourceStatus_RESOURCE_STATUS_UNKNOWN:
		return ui.Fg3
	case resourcev1.ResourceStatus_RESOURCE_STATUS_PAUSED:
		return ui.Fg3
	case resourcev1.ResourceStatus_RESOURCE_STATUS_DELETING:
		return ui.Warn
	case resourcev1.ResourceStatus_RESOURCE_STATUS_UNSPECIFIED:
		return ui.Fg3
	default:
		return ui.Fg3
	}
}

func placementLabel(phase deploymentv1.PlacementStatus) string {
	name := strings.TrimPrefix(phase.String(), placementPhasePrefix)
	return strings.ToLower(name)
}

func publicURLLabel(resource *resourcev1.Resource, environmentID string) string {
	if url := publicURL(resource, environmentID); url != "" {
		return url
	}
	return "none"
}
