package resource

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/team-loco/loco/cmd/internal/ui"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const recentRunsShown = 5

// renderCronStatus prints a cron job's schedule and runs in each environment it is deployed to.
func renderCronStatus(
	ctx context.Context,
	t cmdutil.Target,
	stdout, stderr io.Writer,
	resource *resourcev1.Resource,
) error {
	title := lipgloss.NewStyle().Foreground(ui.Accent).Bold(true).Render("Cron Job Status")
	label := lipgloss.NewStyle().Foreground(ui.Fg3).Render("Cron job:")
	if _, err := lipgloss.Fprintln(
		stdout,
		title+"\n\n"+sectionStyle.Render(label+" "+resource.GetSlug())+"\n",
	); err != nil {
		return err
	}
	statuses := resource.GetEnvironmentStatuses()
	if len(statuses) == 0 {
		_, err := lipgloss.Fprintln(stdout, sectionStyle.Render(notDeployedMessage))
		return err
	}
	specs := map[string]*resourcev1.CronSpec{}
	for _, environment := range resource.GetEnvironments() {
		specs[environment.GetEnvironmentId()] = environment.GetSpec().GetCron()
	}
	now := time.Now()
	for _, environment := range statuses {
		if err := renderEnvironmentHeading(stdout, environment, now); err != nil {
			return err
		}
		spec := specs[environment.GetEnvironmentId()]
		if _, err := lipgloss.Fprintln(stdout, tableMargin.Render(scheduleLine(spec))); err != nil {
			return err
		}
		if regions := enabledRegions(spec); len(regions) > 1 {
			if err := cmdutil.WarnMultiRegionCron(stderr, resource.GetSlug(), regions); err != nil {
				return err
			}
		}
		if err := printTable(stdout, []string{headerRegion, "STATUS", "NEXT RUN", "LAST RUN", "ACTIVE RUN", "MESSAGE"},
			cronRegionRows(environment.GetRegions(), now)); err != nil {
			return err
		}
		if err := renderRecentRuns(ctx, t, stdout, resource.GetId(), environment.GetEnvironmentId(), now); err != nil {
			return err
		}
	}
	return nil
}

func scheduleLine(spec *resourcev1.CronSpec) string {
	line := "Schedule: " + spec.GetSchedule()
	if zone := spec.GetTimeZone(); zone != "" {
		line += " (" + zone + ")"
	}
	if spec.TimeoutSeconds != nil {
		line += " · timeout " + (time.Duration(spec.GetTimeoutSeconds()) * time.Second).String()
	}
	if spec.Retries != nil {
		line += " · retries " + strconv.Itoa(int(spec.GetRetries()))
	}
	if spec.GetPaused() {
		line += " · paused"
	}
	return line
}

func enabledRegions(spec *resourcev1.CronSpec) []string {
	var regions []string
	for _, region := range slices.Sorted(maps.Keys(spec.GetRegions())) {
		if spec.GetRegions()[region].GetEnabled() {
			regions = append(regions, region)
		}
	}
	return regions
}

func cronRegionRows(regions []*resourcev1.RegionStatus, now time.Time) [][]string {
	rows := make([][]string, 0, len(regions))
	for _, region := range regions {
		cron := region.GetCron()
		next := noValue
		if at := cron.GetNextRunAt(); at != nil {
			next = formatTime(at) + " (in " + age(at.AsTime().Sub(now)) + ")"
		}
		last := noValue
		if run := cron.GetLastFinishedRun(); run != nil {
			last = outcomeLabel(run)
			if run.GetFinishedAt() != nil {
				last += " " + age(now.Sub(run.GetFinishedAt().AsTime())) + " ago"
			}
		}
		active := noValue
		if run := cron.GetActiveRun(); run != nil {
			active = run.GetId() + " (" + runDuration(run.GetStartedAt(), nil, now) + ")"
		}
		rows = append(rows, []string{
			region.GetRegion(), statusLabel(region.GetStatus()), next, last, active, region.GetMessage(),
		})
	}
	return rows
}

func renderRecentRuns(
	ctx context.Context,
	t cmdutil.Target,
	stdout io.Writer,
	resourceID, environmentID string,
	now time.Time,
) error {
	runs, err := t.Clients.Resource.ListCronRuns(ctx, &resourcev1.ListCronRunsRequest{
		ResourceId: resourceID, EnvironmentId: environmentID, PageSize: recentRunsShown,
	})
	if err != nil {
		return fmt.Errorf("list runs: %w", err)
	}
	if len(runs.GetRuns()) == 0 {
		return nil
	}
	if err = printHeading(stdout, "Recent runs"); err != nil {
		return err
	}
	return printTable(stdout, runHeaders, runRows(runs.GetRuns(), now))
}

func printHeading(stdout io.Writer, text string) error {
	_, err := lipgloss.Fprintln(stdout, sectionStyle.Render(lipgloss.NewStyle().Foreground(ui.Fg3).Render(text)))
	return err
}
