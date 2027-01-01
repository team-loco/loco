package resource

import (
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/paginate"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	resourceTypePrefix   = "RESOURCE_TYPE_"
	resourceStatusPrefix = "RESOURCE_STATUS_"
)

// listableTypes are the types --type takes.
var listableTypes = []resourcev1.ResourceType{
	resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
	resourcev1.ResourceType_RESOURCE_TYPE_JOB,
	resourcev1.ResourceType_RESOURCE_TYPE_BUCKET,
	resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
}

func newListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the workspace's resources",
		Long: `List every resource in the workspace with its status, the time it entered
that status and its regions in one environment. --env or LOCO_ENV names the environment; a workspace
with a single environment uses it.

--type is service, job, bucket or volume. --status is one of healthy,
deploying, degraded, unavailable, unknown, paused, deleting.

Examples:
  loco resource list
  loco r list --type service --status degraded
  loco resource list -q api -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runList(cmd)
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmd.Flags().StringP("query", "q", "", "Only resources whose name, domain, region or image contains this text")
	cmd.Flags().String("type", "", "Only resources of this type")
	cmd.Flags().String("status", "", "Only resources with this status")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func runList(cmd *cobra.Command) error {
	asJSON := cmdutil.JSONOutput(cmd)
	query, err := cmd.Flags().GetString("query")
	if err != nil {
		return fmt.Errorf("error reading query flag: %w", err)
	}
	typeName, err := cmd.Flags().GetString("type")
	if err != nil {
		return fmt.Errorf("error reading type flag: %w", err)
	}
	statusName, err := cmd.Flags().GetString("status")
	if err != nil {
		return fmt.Errorf("error reading status flag: %w", err)
	}
	resourceType, err := parseEnum[resourcev1.ResourceType](
		typeName, "type", resourceTypePrefix, resourcev1.ResourceType_value,
	)
	if err != nil {
		return err
	}
	if typeName != "" && !slices.Contains(listableTypes, resourceType) {
		return fmt.Errorf("invalid --type %q", typeName)
	}
	status, err := parseEnum[resourcev1.ResourceStatus](
		statusName, "status", resourceStatusPrefix, resourcev1.ResourceStatus_value,
	)
	if err != nil {
		return err
	}

	ctx := cmd.Context()
	t, err := cmdutil.ResolveTarget(ctx, cmd)
	if err != nil {
		return err
	}
	t, err = t.WithEnvironment(ctx, cmd, false)
	if err != nil {
		return err
	}
	resources, err := paginate.All(func(token string) ([]*resourcev1.Resource, string, error) {
		resp, listErr := t.Clients.Resource.ListWorkspaceResources(ctx, &resourcev1.ListWorkspaceResourcesRequest{
			WorkspaceId:   t.WorkspaceID,
			EnvironmentId: t.Environment.GetId(),
			Query:         query,
			Type:          resourceType,
			Status:        status,
			PageToken:     token,
		})
		if listErr != nil {
			return nil, "", listErr
		}
		return resp.GetResources(), resp.GetNextPageToken(), nil
	})
	if err != nil {
		return fmt.Errorf("list resources: %w", err)
	}

	if asJSON {
		return cmdutil.WriteJSON(cmd.OutOrStdout(), &resourcev1.ListWorkspaceResourcesResponse{Resources: resources})
	}
	if len(resources) == 0 {
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "No resources match.")
		return err
	}
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tTYPE\tSTATUS\tSINCE\tREGIONS")
	for _, res := range resources {
		envStatus := environmentStatus(res, t.Environment.GetId())
		regions := make([]string, 0, len(envStatus.GetRegions()))
		for _, region := range envStatus.GetRegions() {
			regions = append(regions, region.GetRegion())
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
			res.GetSlug(),
			knownLabel(res.GetType().String(), resourceTypePrefix),
			dashIfEmpty(knownLabel(envStatus.GetStatus().String(), resourceStatusPrefix)),
			dashIfEmpty(rfc3339(envStatus.GetStatusSince())),
			dashIfEmpty(strings.Join(regions, ",")),
		)
	}
	return w.Flush()
}

func environmentStatus(res *resourcev1.Resource, environmentID string) *resourcev1.EnvironmentStatus {
	for _, envStatus := range res.GetEnvironmentStatuses() {
		if envStatus.GetEnvironmentId() == environmentID {
			return envStatus
		}
	}
	return nil
}
