package infra

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// BuildRegionCmd creates the "region" command for choosing a region before writing loco.yaml.
func BuildRegionCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "region", Short: "List the regions services can run in"}
	list := &cobra.Command{
		Use:   "list",
		Short: "List each region's code, availability and volume support for the environment",
		Long: `List each region's code and availability for the environment, whether it can hold volumes, and whether
it backs them up every day. A volume stays in the region it is created in.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			t, err := resolveTarget(cmd.Context(), cmd)
			if err != nil {
				return err
			}
			if cmdutil.JSONOutput(cmd) {
				regions, listErr := listRegions(cmd.Context(), t)
				if listErr != nil {
					return listErr
				}
				return cmdutil.WriteJSON(cmd.OutOrStdout(), &resourcev1.ListRegionsResponse{Regions: regions})
			}
			config, err := t.Clients.Config.GetConfig(cmd.Context(), &configv1.GetConfigRequest{})
			if err != nil {
				return fmt.Errorf("could not fetch the default region from the API: %w", err)
			}
			regions, err := listRegions(cmd.Context(), t)
			if err != nil {
				return err
			}
			return writeRegions(cmd.OutOrStdout(), regions, config.GetDefaultRegion())
		},
	}
	addTargetFlags(list)
	cmdutil.AddOutputFlag(list)
	cmd.AddCommand(list)
	return cmd
}

func listRegions(ctx context.Context, t cmdutil.Target) ([]*resourcev1.RegionInfo, error) {
	resp, err := t.Clients.Resource.ListRegions(
		ctx,
		&resourcev1.ListRegionsRequest{EnvironmentId: t.Environment.GetId()},
	)
	if err != nil {
		return nil, fmt.Errorf("could not list regions from the API: %w", err)
	}
	return resp.GetRegions(), nil
}

// regionStatus names each availability; a region the API reports neither available nor full is offline.
var regionStatus = map[resourcev1.RegionAvailability]string{
	resourcev1.RegionAvailability_REGION_AVAILABILITY_UNSPECIFIED: "offline",
	resourcev1.RegionAvailability_REGION_AVAILABILITY_OFFLINE:     "offline",
	resourcev1.RegionAvailability_REGION_AVAILABILITY_AVAILABLE:   "available",
	resourcev1.RegionAvailability_REGION_AVAILABILITY_FULL:        "full",
}

func writeRegions(w io.Writer, regions []*resourcev1.RegionInfo, defaultRegion string) error {
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "CODE\tSTATUS\tVOLUMES")
	for _, region := range regions {
		status := regionStatus[region.GetAvailability()]
		if region.GetRegion() == defaultRegion {
			status += ", default"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\n", region.GetRegion(), status, volumesLabel(region))
	}
	return table.Flush()
}

// volumesLabel says whether a region can hold volumes and whether it backs them up.
func volumesLabel(region *resourcev1.RegionInfo) string {
	switch {
	case !region.GetVolumes():
		return "not available"
	case region.GetVolumeBackups():
		return "daily backups"
	default:
		return "no backups"
	}
}
