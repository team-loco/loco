package resource

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/paginate"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	resourceTypePrefix   = "RESOURCE_TYPE_"
	resourceStatusPrefix = "RESOURCE_STATUS_"
	deployLookups        = 8
)

func newListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the workspace's resources",
		Long: `List every resource in the workspace with its status, regions and last deploy time in one
environment. --env or LOCO_ENV names the environment; a workspace with a single environment uses it.

--type is one of service, database, cache, queue, bucket, job. --status is one of healthy,
deploying, degraded, unavailable, unknown, paused.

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
	asJSON, err := cmdutil.JSONOutput(cmd)
	if err != nil {
		return err
	}
	query, err := cmd.Flags().GetString("query")
	if err != nil {
		return fmt.Errorf("error reading query flag: %w", err)
	}
	resourceType, err := readEnum[resourcev1.ResourceType](
		cmd, "type", resourceTypePrefix, resourcev1.ResourceType_value,
	)
	if err != nil {
		return err
	}
	status, err := readEnum[resourcev1.ResourceStatus](
		cmd, "status", resourceStatusPrefix, resourcev1.ResourceStatus_value,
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
	deployed, err := lastDeployTimes(ctx, t, resources)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tTYPE\tSTATUS\tREGIONS\tLAST DEPLOY")
	for i, res := range resources {
		envStatus := environmentStatus(res, t.Environment.GetId())
		regions := make([]string, 0, len(envStatus.GetRegions()))
		for _, region := range envStatus.GetRegions() {
			regions = append(regions, region.GetRegion())
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
			res.GetSlug(),
			knownLabel(res.GetType().String(), resourceTypePrefix),
			dashIfEmpty(knownLabel(envStatus.GetStatus().String(), resourceStatusPrefix)),
			dashIfEmpty(strings.Join(regions, ",")),
			dashIfEmpty(deployed[i]),
		)
	}
	return w.Flush()
}

// readEnum reads a flag naming a value of a protobuf enum without its prefix, such as "service".
func readEnum[T ~int32](cmd *cobra.Command, flag, prefix string, values map[string]int32) (T, error) {
	name, err := cmd.Flags().GetString(flag)
	if err != nil {
		return 0, fmt.Errorf("error reading %s flag: %w", flag, err)
	}
	if name == "" {
		return 0, nil
	}
	value, ok := values[prefix+strings.ToUpper(name)]
	if !ok || value == 0 {
		return 0, fmt.Errorf("invalid --%s %q", flag, name)
	}
	return T(value), nil
}

// knownLabel is enumLabel, or empty for an unspecified value.
func knownLabel(name, prefix string) string {
	if strings.HasSuffix(name, "_UNSPECIFIED") {
		return ""
	}
	return enumLabel(name, prefix)
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func environmentStatus(res *resourcev1.Resource, environmentID string) *resourcev1.EnvironmentStatus {
	for _, envStatus := range res.GetEnvironmentStatuses() {
		if envStatus.GetEnvironmentId() == environmentID {
			return envStatus
		}
	}
	return nil
}

// lastDeployTimes returns, for each resource, when its newest deployment in the environment started,
// or was created if it has not started; empty when it has none.
func lastDeployTimes(ctx context.Context, t cmdutil.Target, resources []*resourcev1.Resource) ([]string, error) {
	times := make([]string, len(resources))
	errs := make([]error, len(resources))
	slots := make(chan struct{}, deployLookups)
	var wg sync.WaitGroup
	for i, res := range resources {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			resp, err := t.Clients.Deployment.ListDeployments(ctx, &deploymentv1.ListDeploymentsRequest{
				ResourceId:    res.GetId(),
				EnvironmentId: t.Environment.GetId(),
				PageSize:      1,
			})
			if err != nil {
				errs[i] = fmt.Errorf("list deployments of %s: %w", res.GetSlug(), err)
				return
			}
			if latest := resp.GetDeployments(); len(latest) > 0 {
				at := latest[0].GetStartedAt()
				if at == nil {
					at = latest[0].GetCreatedAt()
				}
				times[i] = at.AsTime().UTC().Format(time.RFC3339)
			}
		}()
	}
	wg.Wait()
	return times, errors.Join(errs...)
}
