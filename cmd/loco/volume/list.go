package volume

import (
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/paginate"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func newListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the volumes in one environment",
		Long: `List the volumes in one environment with their state, region, size, used space and the service or job
each is attached to. A volume that is being deleted shows when its files are deleted.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco volume list
  loco volume list --env staging -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runList(cmd) },
	}
	addTargetFlags(cmd)
	return cmd
}

func runList(cmd *cobra.Command) error {
	ctx := cmd.Context()
	t, err := resolveEnvironment(cmd)
	if err != nil {
		return err
	}
	environmentID := t.Environment.GetId()
	volumes, err := paginate.All(func(token string) ([]*resourcev1.Resource, string, error) {
		resp, listErr := t.Clients.Resource.ListWorkspaceResources(ctx, &resourcev1.ListWorkspaceResourcesRequest{
			WorkspaceId: t.WorkspaceID, EnvironmentId: environmentID,
			Type: resourcev1.ResourceType_RESOURCE_TYPE_VOLUME, PageToken: token,
		})
		return resp.GetResources(), resp.GetNextPageToken(), listErr
	})
	if err != nil {
		return fmt.Errorf("list volumes: %w", err)
	}
	volumes = slices.DeleteFunc(volumes, func(volume *resourcev1.Resource) bool {
		return cmdutil.EnvironmentVolume(volume, environmentID) == nil
	})
	if cmdutil.JSONOutput(cmd) {
		return cmdutil.WriteJSON(cmd.OutOrStdout(), &resourcev1.ListWorkspaceResourcesResponse{Resources: volumes})
	}
	if len(volumes) == 0 {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "No volumes in %s.\n", t.Environment.GetSlug())
		return err
	}
	ids := make([]string, 0, len(volumes))
	for _, volume := range volumes {
		ids = append(ids, volume.GetId())
	}
	usage, usageErr := t.VolumeUsage(ctx, environmentID, ids)
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATUS\tREGION\tSIZE\tUSED\tUSED BY\tDELETED ON")
	for _, volume := range volumes {
		settings := cmdutil.EnvironmentVolume(volume, environmentID)
		deleted := "-"
		if deleteAfter := settings.GetVolume().GetDeleteAfter(); deleteAfter != nil {
			deleted = deleteAfter.AsTime().UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			volume.GetSlug(),
			statusLabel(volume, environmentID),
			settings.GetSpec().GetVolume().GetRegion(),
			cmdutil.VolumeSizeLabel(settings.GetSpec().GetVolume()),
			cmdutil.VolumeUsedLabel(usage[volume.GetId()], usageErr),
			cmdutil.VolumeUserLabel(settings.GetVolume().GetUsedBy()),
			deleted,
		)
	}
	if err = w.Flush(); err != nil {
		return err
	}
	return cmdutil.WarnVolumeUsage(cmd.ErrOrStderr(), usageErr)
}

func statusLabel(volume *resourcev1.Resource, environmentID string) string {
	for _, environment := range volume.GetEnvironmentStatuses() {
		if environment.GetEnvironmentId() == environmentID {
			return strings.ToLower(strings.TrimPrefix(environment.GetStatus().String(), "RESOURCE_STATUS_"))
		}
	}
	return "-"
}
