package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiDb "github.com/team-loco/loco/api/db"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	regionMessageClusterSilent     = "the cluster running this region has stopped reporting"
	regionMessageClusterUnhealthy  = "the cluster running this region reports that it is unhealthy"
	regionMessageClusterNeverHeard = "the cluster running this region has never reported"
	regionMessageDomainsUnserved   = "the cluster running this region does not serve "
)

// The causes region_status_cause in the migrations returns.
const (
	statusCauseClusterNeverReported = "cluster_never_reported"
	statusCauseClusterSilent        = "cluster_silent"
	statusCauseClusterUnhealthy     = "cluster_unhealthy"
	statusCauseDomainsUnserved      = "domains_unserved"
)

// regionStatusesSQL selects each region of resource_region_inputs i with its status_cause, status,
// status_since and problem_severity, derived by region_status_cause, region_status,
// region_status_since and region_problem, for clusters silent after $2 seconds. A volume that is being
// deleted reads so since its delete, whatever its cluster or disk is like, and has no problem. A caller
// adds its WHERE on i.
const regionStatusesSQL = `SELECT i.*, c.cause AS status_cause, s.status,
    region_status_since(CASE WHEN c.deleting THEN '' ELSE c.cause END, s.status,
      i.region_transition_to, i.region_transition_at, i.status_updated_at, i.last_heartbeat) AS status_since,
    p.severity AS problem_severity
  FROM resource_region_inputs i
  LEFT JOIN resource_environments re ON re.resource_id = i.resource_id AND re.environment_id = i.environment_id
  CROSS JOIN LATERAL (
    SELECT region_status_cause(
      i.last_heartbeat, i.health_status, make_interval(secs => $2::float8),
      i.ready_replicas, i.desired_replicas, i.placement_status, cardinality(i.unserved_domains)
    ) AS cause, re.volume_delete_after IS NOT NULL AS deleting
    -- OFFSET 0 derives the cause and status once per region, not once per reference.
    OFFSET 0
  ) c
  CROSS JOIN LATERAL (
    SELECT CASE WHEN c.deleting THEN 'RESOURCE_STATUS_DELETING'
      ELSE region_status(c.cause, i.ready_replicas, i.desired_replicas, i.placement_status, i.job_state) END AS status
    OFFSET 0
  ) s
  CROSS JOIN LATERAL (
    SELECT CASE WHEN NOT c.deleting THEN region_problem(s.status, i.placement_status) END AS severity
    OFFSET 0
  ) p`

// regionStatusesForResourcesSQL lists the regions of the resources $1 by regionStatusesSQL, each with
// the newest earlier deployment that ran there and the status of its environment.
const regionStatusesForResourcesSQL = `SELECT s.*,
  COALESCE((SELECT d.id::text FROM deployments d
    WHERE d.resource_id = s.resource_id AND d.environment_id = s.environment_id AND d.id <> s.deployment_id
      -- OFFSET 0 prevents EXISTS from becoming a history-wide join, keeping the lookup per ordered candidate.
      AND EXISTS (SELECT 1 FROM deployment_regions dp WHERE dp.deployment_id = d.id AND dp.region = s.region OFFSET 0)
      AND d.status IN ('running', 'superseded')
    ORDER BY d.created_at DESC, d.id DESC
    LIMIT 1), '') AS last_good_deployment_id,
  environment_status(array_agg(s.status) OVER (PARTITION BY s.resource_id, s.environment_id)) AS environment_status
FROM (` + regionStatusesSQL + `
  WHERE i.resource_id = ANY($1::uuid[])) s
ORDER BY s.resource_id, s.environment_slug, s.region`

// regionStatusRow is one row of regionStatusesForResourcesSQL.
type regionStatusRow struct {
	ResourceID           uuid.UUID             `db:"resource_id"`
	EnvironmentID        uuid.UUID             `db:"environment_id"`
	EnvironmentSlug      string                `db:"environment_slug"`
	Region               string                `db:"region"`
	ClusterID            uuid.UUID             `db:"cluster_id"`
	DeploymentID         uuid.UUID             `db:"deployment_id"`
	PlacementStatus      genDb.PlacementStatus `db:"placement_status"`
	DesiredReplicas      int32                 `db:"desired_replicas"`
	Problem              []byte                `db:"problem"`
	Placed               bool                  `db:"placed"`
	PlacedDeploymentID   *uuid.UUID            `db:"placed_deployment_id"`
	ReadyReplicas        int32                 `db:"ready_replicas"`
	StatusUpdatedAt      *time.Time            `db:"status_updated_at"`
	RegionTransitionTo   string                `db:"region_transition_to"`
	RegionTransitionAt   *time.Time            `db:"region_transition_at"`
	Replicas             []byte                `db:"replicas"`
	LastHeartbeat        *time.Time            `db:"last_heartbeat"`
	HealthStatus         *string               `db:"health_status"`
	JobState             string                `db:"job_state"`
	JobNextRunAt         *time.Time            `db:"job_next_run_at"`
	UnservedDomains      []string              `db:"unserved_domains"`
	StatusCause          string                `db:"status_cause"`
	Status               string                `db:"status"`
	StatusSince          *time.Time            `db:"status_since"`
	ProblemSeverity      *int32                `db:"problem_severity"`
	LastGoodDeploymentID string                `db:"last_good_deployment_id"`
	EnvironmentStatus    string                `db:"environment_status"`
}

// listRegionStatuses lists the regions of resourceIDs, with clusters silent after silentAfter.
func listRegionStatuses(
	ctx context.Context,
	db genDb.DBTX,
	resourceIDs []uuid.UUID,
	silentAfter time.Duration,
) ([]regionStatusRow, error) {
	rows, err := db.Query(ctx, apiDb.Named("ListRegionStatusesForResources", regionStatusesForResourcesSQL),
		resourceIDs, silentAfter.Seconds())
	if err != nil {
		return nil, fmt.Errorf("list region statuses: %w", err)
	}
	regions, err := pgx.CollectRows(rows, pgx.RowToStructByName[regionStatusRow])
	if err != nil {
		return nil, fmt.Errorf("list region statuses: %w", err)
	}
	return regions, nil
}

var clusterCauseMessages = map[string]string{
	statusCauseClusterNeverReported: regionMessageClusterNeverHeard,
	statusCauseClusterSilent:        regionMessageClusterSilent,
	statusCauseClusterUnhealthy:     regionMessageClusterUnhealthy,
}

var (
	errFinishedDeploymentActive = errors.New("finished deployment is still active")
	errUnknownDeploymentStatus  = errors.New("unknown deployment status")
	errNoDesiredReplicas        = errors.New("active deployment wants no replicas")
	errActiveDeploymentUnplaced = errors.New("active deployment has no placement")
	errUnknownResourceStatus    = errors.New("unknown resource status")
)

func (s *ResourceServer) environmentStatuses(
	ctx context.Context,
	resourceIDs []uuid.UUID,
) (map[uuid.UUID][]*resourcev1.EnvironmentStatus, error) {
	rows, err := listRegionStatuses(ctx, s.db, resourceIDs, s.clusterSilentAfter)
	if err != nil {
		return nil, err
	}
	statuses := make(map[uuid.UUID][]*resourcev1.EnvironmentStatus, len(resourceIDs))
	jobRegions := map[jobRegionKey]*resourcev1.JobRegionStatus{}
	var current *resourcev1.EnvironmentStatus
	var currentResource uuid.UUID
	for _, row := range rows {
		region, regionErr := regionStatus(row)
		if regionErr != nil {
			return nil, fmt.Errorf("resource %s region %s: %w", row.ResourceID, row.Region, regionErr)
		}
		if row.JobState != "" {
			job := &resourcev1.JobRegionStatus{NextRunAt: optionalTimestamp(row.JobNextRunAt)}
			region.Job = job
			jobRegions[jobRegionKey{row.ResourceID, row.EnvironmentID, row.ClusterID}] = job
		}
		environmentID := row.EnvironmentID.String()
		if current == nil || currentResource != row.ResourceID || current.GetEnvironmentId() != environmentID {
			environment, statusErr := parseResourceStatus(row.EnvironmentStatus)
			if statusErr != nil {
				return nil, fmt.Errorf("resource %s environment %s: %w", row.ResourceID, row.EnvironmentSlug, statusErr)
			}
			current = &resourcev1.EnvironmentStatus{
				EnvironmentId:   environmentID,
				EnvironmentSlug: row.EnvironmentSlug,
				Status:          environment,
			}
			currentResource = row.ResourceID
			statuses[row.ResourceID] = append(statuses[row.ResourceID], current)
		}
		current.Regions = append(current.Regions, region)
	}
	for _, environments := range statuses {
		for _, environment := range environments {
			environment.StatusSince = environmentSince(environment.GetRegions(), environment.GetStatus())
		}
	}
	if err := s.addJobRegionRuns(ctx, jobRegions); err != nil {
		return nil, err
	}
	return statuses, nil
}

// jobRegionKey names one region of a job by the cluster that runs it.
type jobRegionKey struct {
	resourceID, environmentID, clusterID uuid.UUID
}

// addJobRegionRuns fills each job region with its newest finished run and its running run.
func (s *ResourceServer) addJobRegionRuns(
	ctx context.Context,
	regions map[jobRegionKey]*resourcev1.JobRegionStatus,
) error {
	if len(regions) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(regions))
	for key := range regions {
		ids = append(ids, key.resourceID)
	}
	rows, err := s.queries.ListJobRegionRuns(ctx, ids)
	if err != nil {
		return fmt.Errorf("list job region runs: %w", err)
	}
	runs, err := jobRunsProto(ctx, s.queries, rows, false)
	if err != nil {
		return err
	}
	for i, row := range rows {
		region, ok := regions[jobRegionKey{row.ResourceID, row.EnvironmentID, row.ClusterID}]
		if !ok {
			continue
		}
		if row.Outcome == genDb.JobRunOutcomeRunning {
			region.ActiveRun = runs[i]
		} else {
			region.LastFinishedRun = runs[i]
		}
	}
	return nil
}

func regionStatus(row regionStatusRow) (*resourcev1.RegionStatus, error) {
	if row.DesiredReplicas < 1 {
		return nil, fmt.Errorf("%w: deployment %s", errNoDesiredReplicas, row.DeploymentID)
	}
	if !row.Placed && row.PlacementStatus != genDb.PlacementStatusPending {
		return nil, fmt.Errorf("%w: deployment %s", errActiveDeploymentUnplaced, row.DeploymentID)
	}
	if err := checkPlacementActive(row.PlacementStatus); err != nil {
		return nil, err
	}
	status, err := parseResourceStatus(row.Status)
	if err != nil {
		return nil, err
	}
	region := &resourcev1.RegionStatus{
		Region:               row.Region,
		DesiredReplicas:      row.DesiredReplicas,
		DeploymentId:         row.DeploymentID.String(),
		LastGoodDeploymentId: row.LastGoodDeploymentID,
		PlacementStatus:      placementStatuses[row.PlacementStatus],
		Status:               status,
		ProblemSeverity:      problemLevel(row.ProblemSeverity),
	}
	if row.PlacedDeploymentID != nil {
		region.PlacedDeploymentId = row.PlacedDeploymentID.String()
	}
	if row.StatusUpdatedAt != nil {
		region.ReportedAt = optionalTimestamp(lastHeard(row.StatusUpdatedAt, row.LastHeartbeat))
	}
	if decodeErr := json.Unmarshal(row.Replicas, &region.Replicas); decodeErr != nil {
		return nil, fmt.Errorf("decode observed replicas: %w", decodeErr)
	}
	region.ReadyReplicas = min(row.ReadyReplicas, row.DesiredReplicas)
	region.ServingDeploymentId = servingDeployment(region.GetReplicas(), region.GetDeploymentId())
	if region.GetServingDeploymentId() == "" && row.ReadyReplicas > 0 && row.PlacedDeploymentID != nil {
		// A ready count without the replicas behind it counts as the placed deployment's.
		region.ServingDeploymentId = row.PlacedDeploymentID.String()
	}

	explanation, err := regionMessage(regionCause{
		cause: row.StatusCause, unservedDomains: row.UnservedDomains, problem: row.Problem,
		status: status, placement: row.PlacementStatus,
	})
	if err != nil {
		return nil, err
	}
	if explanation != nil {
		region.Message, region.Detail, region.Facts = &explanation.message, explanation.detail, explanation.facts
	}
	region.StatusSince = optionalTimestamp(row.StatusSince)
	return region, nil
}

// lastHeard is when a region last confirmed what it reported: the later of the report and its cluster's last
// heartbeat, as a cluster sends only what changed. A cluster that is gone has no heartbeat.
func lastHeard(reported, heartbeat *time.Time) *time.Time {
	if reported == nil || heartbeat != nil && heartbeat.After(*reported) {
		return heartbeat
	}
	return reported
}

// problemLevel is the public severity of region_problem's severity; UNSPECIFIED for none.
func problemLevel(severity *int32) resourcev1.ProblemSeverity {
	if severity == nil {
		return resourcev1.ProblemSeverity_PROBLEM_SEVERITY_UNSPECIFIED
	}
	return resourcev1.ProblemSeverity_PROBLEM_SEVERITY_ERROR
}

// regionCause is what a region's message explains its status from.
type regionCause struct {
	cause           string
	unservedDomains []string
	problem         []byte
	status          resourcev1.ResourceStatus
	placement       genDb.PlacementStatus
}

// regionMessage explains a region's status: its cluster, its unserved domains or its rollout's
// problem; nil when nothing does. A healthy region shows only a failed placement's problem.
func regionMessage(c regionCause) (*regionExplanation, error) {
	if message, ok := clusterCauseMessages[c.cause]; ok {
		return &regionExplanation{message: message}, nil
	}
	if c.cause == statusCauseDomainsUnserved {
		return &regionExplanation{message: regionMessageDomainsUnserved + strings.Join(c.unservedDomains, ", ")}, nil
	}
	var problem *agentv1.ProblemReport
	if err := json.Unmarshal(c.problem, &problem); err != nil {
		return nil, fmt.Errorf("decode stored rollout: %w", err)
	}
	servingWell := c.status == resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY &&
		c.placement != genDb.PlacementStatusFailed
	if problem == nil || servingWell {
		return nil, nil
	}
	return &regionExplanation{
		message: problemSentence(problem), detail: problem.GetDetail(), facts: problem.GetFacts(),
	}, nil
}

// regionExplanation is why a region has its status: a sentence, and for a rollout problem its cause and numbers.
type regionExplanation struct {
	message string
	detail  string
	facts   *deploymentv1.ProblemFacts
}

// parseResourceStatus reads a status name the status SQL functions return.
func parseResourceStatus(name string) (resourcev1.ResourceStatus, error) {
	value, ok := resourcev1.ResourceStatus_value[name]
	if !ok || value == int32(resourcev1.ResourceStatus_RESOURCE_STATUS_UNSPECIFIED) {
		return 0, fmt.Errorf("%w: %q", errUnknownResourceStatus, name)
	}
	return resourcev1.ResourceStatus(value), nil
}

// servingDeployment is the deployment with the most ready replicas. A tie goes to the live
// deployment, then to the greater UUIDv7, the newer.
func servingDeployment(replicas []*deploymentv1.Replica, live string) string {
	ready := make(map[string]int)
	for _, replica := range replicas {
		if replica.GetReady() && replica.GetDeploymentId() != "" {
			ready[replica.GetDeploymentId()]++
		}
	}
	serving := ""
	for id, count := range ready {
		best := ready[serving]
		if count > best || count == best && serving != live && (id == live || id > serving) {
			serving = id
		}
	}
	return serving
}

// recordRegionStatuses stamps the time each region of a resource entered its current status.
func recordRegionStatuses(
	ctx context.Context,
	tx pgx.Tx,
	resourceID uuid.UUID,
	silentAfter time.Duration,
) error {
	rows, err := listRegionStatuses(ctx, tx, []uuid.UUID{resourceID}, silentAfter)
	if err != nil {
		return err
	}
	q := genDb.New(tx)
	for _, row := range rows {
		region, regionErr := regionStatus(row)
		if regionErr != nil {
			return fmt.Errorf("resource %s region %s: %w", row.ResourceID, row.Region, regionErr)
		}
		status := region.GetStatus().String()
		if status == row.RegionTransitionTo {
			continue
		}
		if setErr := q.SetRegionStatusTime(ctx, genDb.SetRegionStatusTimeParams{
			ResourceID:    row.ResourceID,
			EnvironmentID: row.EnvironmentID,
			ClusterID:     row.ClusterID,
			RegionStatus:  status,
		}); setErr != nil {
			return fmt.Errorf("set region status: %w", setErr)
		}
	}
	return nil
}

func checkPlacementActive(status genDb.PlacementStatus) error {
	switch status {
	case genDb.PlacementStatusPending, genDb.PlacementStatusDeploying, genDb.PlacementStatusRunning,
		genDb.PlacementStatusDegraded, genDb.PlacementStatusFailed:
		return nil
	case genDb.PlacementStatusSuperseded, genDb.PlacementStatusCanceled:
		return fmt.Errorf("%w: %s", errFinishedDeploymentActive, status)
	default:
		return fmt.Errorf("%w: %s", errUnknownDeploymentStatus, status)
	}
}

// environmentSince is when the environment entered status: the earliest time a region entered a
// failing status, or the latest time a region entered a healthy or deploying one.
func environmentSince(regions []*resourcev1.RegionStatus, status resourcev1.ResourceStatus) *timestamppb.Timestamp {
	failing := status == resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED ||
		status == resourcev1.ResourceStatus_RESOURCE_STATUS_UNAVAILABLE ||
		status == resourcev1.ResourceStatus_RESOURCE_STATUS_UNKNOWN
	var since *timestamppb.Timestamp
	for _, region := range regions {
		contributes := region.GetStatus() == status ||
			status == resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED &&
				region.GetStatus() == resourcev1.ResourceStatus_RESOURCE_STATUS_UNAVAILABLE
		at := region.GetStatusSince()
		if !contributes || at == nil {
			continue
		}
		if since == nil || failing && at.AsTime().Before(since.AsTime()) ||
			!failing && at.AsTime().After(since.AsTime()) {
			since = at
		}
	}
	return since
}
