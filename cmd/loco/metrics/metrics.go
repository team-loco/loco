// Package metrics implements `loco metrics`.
package metrics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/paginate"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	defaultWindow = 15 * time.Minute
	// bucket is the aggregation window of each query; the table shows the newest bucket.
	bucket = time.Minute

	milliPerCore = 1000
	bytesPerMi   = 1 << 20
	miPerGi      = 1 << 10
)

// column is one table column and the metric query behind it.
type column struct {
	header      string
	metric      string
	aggregation string
	attributes  map[string]string
	// sumPods adds up the pods of a resource in each bucket.
	sumPods bool
	format  func(float64) string
}

// columns are queried in this order, and `-o json` prints one response per column in it.
var columns = []column{
	{header: "CPU", metric: "k8s.pod.cpu.usage", aggregation: "avg", sumPods: true, format: formatCPU},
	{header: "MEMORY", metric: "k8s.pod.memory.working_set", aggregation: "avg", sumPods: true, format: formatMemory},
	{header: "REQUESTS/S", metric: "cluster.upstream_rq_completed", aggregation: "rate", format: formatRate},
	{
		header:      "ERRORS/S",
		metric:      "cluster.upstream_rq_xx",
		aggregation: "rate",
		attributes:  map[string]string{"envoy.response_code_class": "5"},
		format:      formatRate,
	},
}

const (
	requestsColumn = 2
	errorsColumn   = 3
)

// BuildMetricsCmd returns `loco metrics`.
func BuildMetricsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "metrics [name...]",
		Short: "Show CPU, memory and request rates",
		Long: `Show the latest CPU, memory, request rate and 5xx error rate of every service and job in the
workspace, or of the named ones, in one environment. A value is the newest one-minute reading
within --since, summed over the resource's replicas and regions; "-" means none arrived in that time.

With --output json, prints the API's response to each query on its own line, in the order of the
CPU, memory, requests and errors columns.

Examples:
  loco metrics
  loco metrics api worker --env staging
  loco metrics api --since 1h --output json`,
		Args: cobra.ArbitraryArgs,
		RunE: run,
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().Duration("since", defaultWindow, "How far back to look for the newest reading")
	return cmd
}

func run(cmd *cobra.Command, names []string) error {
	since, err := cmd.Flags().GetDuration("since")
	if err != nil {
		return fmt.Errorf("error reading since flag: %w", err)
	}
	if since < bucket {
		return errors.New("--since must be at least 1m")
	}
	ctx := cmd.Context()
	s, err := cmdutil.ResolveTelemetryScope(ctx, cmd, names)
	if err != nil {
		return err
	}

	end := time.Now()
	latest := make([]map[string]float64, len(columns))
	out := cmd.OutOrStdout()
	for i, col := range columns {
		resp, queryErr := s.Clients.Observability.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
			Scope:             s.Scope,
			ReadableResources: len(names) == 0,
			Params: &observabilityv1.QueryMetricsParams{
				StartTime:       timestamppb.New(end.Add(-since)),
				EndTime:         timestamppb.New(end),
				MetricName:      col.metric,
				IntervalSeconds: int32(bucket / time.Second),
				Aggregation:     col.aggregation,
				Attributes:      col.attributes,
				SumPods:         col.sumPods,
				ByRegion:        true,
			},
		})
		if queryErr != nil {
			return fmt.Errorf("query %s: %w", col.metric, queryErr)
		}
		if cmdutil.JSONOutput(cmd) {
			if writeErr := cmdutil.WriteJSON(out, resp); writeErr != nil {
				return writeErr
			}
			continue
		}
		latest[i] = latestByResource(resp.GetSeries())
	}
	if cmdutil.JSONOutput(cmd) {
		return nil
	}

	resources := s.Resources
	if len(names) == 0 {
		if resources, err = listResources(ctx, s); err != nil {
			return err
		}
	}
	if len(resources) == 0 {
		_, err = fmt.Fprintln(out, "No resources.")
		return err
	}
	return printTable(out, resources, latest)
}

// listResources lists the environment's resources by slug.
func listResources(ctx context.Context, s cmdutil.TelemetryScope) ([]*resourcev1.Resource, error) {
	resources, err := paginate.All(func(token string) ([]*resourcev1.Resource, string, error) {
		resp, listErr := s.Clients.Resource.ListWorkspaceResources(ctx, &resourcev1.ListWorkspaceResourcesRequest{
			WorkspaceId:   s.WorkspaceID,
			EnvironmentId: s.Environment.GetId(),
			PageToken:     token,
		})
		if listErr != nil {
			return nil, "", listErr
		}
		return resp.GetResources(), resp.GetNextPageToken(), nil
	})
	if err != nil {
		return nil, fmt.Errorf("list resources: %w", err)
	}
	slices.SortFunc(resources, func(a, b *resourcev1.Resource) int { return strings.Compare(a.GetSlug(), b.GetSlug()) })
	return resources, nil
}

// printTable prints a row per resource; a column with no reading shows "-".
func printTable(out io.Writer, resources []*resourcev1.Resource, latest []map[string]float64) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	headers := make([]string, 1, 1+len(columns))
	headers[0] = "RESOURCE"
	for _, col := range columns {
		headers = append(headers, col.header)
	}
	fmt.Fprintln(w, strings.Join(headers, "\t"))
	for _, resource := range resources {
		cells := []string{resource.GetSlug()}
		for i, col := range columns {
			value, ok := latest[i][resource.GetId()]
			// A resource with requests and no 5xx series has no errors.
			if _, served := latest[requestsColumn][resource.GetId()]; i == errorsColumn && !ok && served {
				value, ok = 0, true
			}
			if ok {
				cells = append(cells, col.format(value))
			} else {
				cells = append(cells, "-")
			}
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	return w.Flush()
}

// latestByResource returns each resource's newest reading: the sum of its series, one per region,
// that reach its newest timestamp, so a series that stopped reporting earlier does not count.
func latestByResource(series []*observabilityv1.MetricSeries) map[string]float64 {
	newest := map[string]time.Time{}
	latest := map[string]float64{}
	for _, s := range series {
		points := s.GetPoints()
		if len(points) == 0 {
			continue
		}
		last := points[len(points)-1]
		id, at := s.GetResourceId(), last.GetTimestamp().AsTime()
		switch {
		case at.After(newest[id]):
			newest[id], latest[id] = at, last.GetValue()
		case at.Equal(newest[id]):
			latest[id] += last.GetValue()
		}
	}
	return latest
}

func formatCPU(cores float64) string {
	return fmt.Sprintf("%.0fm", cores*milliPerCore)
}

func formatMemory(bytes float64) string {
	mi := bytes / bytesPerMi
	if mi >= miPerGi {
		return fmt.Sprintf("%.2fGi", mi/miPerGi)
	}
	return fmt.Sprintf("%.0fMi", mi)
}

func formatRate(perSecond float64) string {
	return fmt.Sprintf("%.2f", perSecond)
}
