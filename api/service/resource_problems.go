package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	apiDb "github.com/team-loco/loco/api/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// environmentProblemsSQL defines the CTE problems: the regions of environment $1 that
// region_problem finds a problem in, with cluster silence $2 in seconds, limited to the
// resources $3 unless it is NULL.
const environmentProblemsSQL = `WITH problems AS (
  SELECT s.resource_id, s.cluster_id, s.region, s.status, s.status_cause, s.placement_status,
    s.unserved_domains, s.problem, region_problem(s.status, s.placement_status) AS severity, since.at AS since
  FROM (
    SELECT i.*, c.cause AS status_cause,
      region_status(c.cause, i.ready_replicas, i.desired_replicas, i.placement_status, i.job_state) AS status
    FROM resource_region_inputs i
    CROSS JOIN LATERAL (
      SELECT region_status_cause(
        i.last_heartbeat, i.health_status, make_interval(secs => $2::float8),
        i.ready_replicas, i.desired_replicas, i.placement_status, cardinality(i.unserved_domains)
      ) AS cause
    ) c
    WHERE i.environment_id = $1 AND ($3::uuid[] IS NULL OR i.resource_id = ANY($3::uuid[]))
  ) s
  CROSS JOIN LATERAL region_status_since(s.status_cause, s.status, s.region_transition_to,
    s.region_transition_at, s.status_updated_at, s.last_heartbeat) since (at)
  WHERE region_problem(s.status, s.placement_status) IS NOT NULL
)`

// environmentProblemsPageSQL orders the problems after the key $4-$9, $4 NULL for the first page;
// a problem with no since sorts after every one with a time.
const environmentProblemsPageSQL = environmentProblemsSQL + `
SELECT p.resource_id, p.cluster_id, r.name, lower(r.name), r.slug, r.description, p.region, p.status,
  p.status_cause, p.placement_status, p.unserved_domains, p.problem, p.severity, p.since
FROM problems p JOIN resources r ON r.id = p.resource_id
WHERE $4::int IS NULL
  OR (p.severity, COALESCE(p.since, 'infinity'), lower(r.name), p.region, p.resource_id, p.cluster_id)
    > ($4::int, COALESCE($5::timestamptz, 'infinity'), $6::text, $7::text, $8::uuid, $9::uuid)
ORDER BY p.severity, COALESCE(p.since, 'infinity'), lower(r.name), p.region, p.resource_id, p.cluster_id
LIMIT $10`

var errProblemsToken = errors.New("invalid problems page token")

// problemKey is a problem's position in the problems order; a page token is the last problem's key.
type problemKey struct {
	Severity   int32      `json:"s"`
	Since      *time.Time `json:"t,omitempty"`
	Name       string     `json:"n"`
	Region     string     `json:"r"`
	ResourceID uuid.UUID  `json:"id"`
	ClusterID  uuid.UUID  `json:"c"`
}

// ListEnvironmentProblems lists the problems of the environment's resources the caller can read,
// worst first, with the number of resources that have one.
func (s *ResourceServer) ListEnvironmentProblems(
	ctx context.Context,
	req *resourcev1.ListEnvironmentProblemsRequest,
) (*resourcev1.ListEnvironmentProblemsResponse, error) {
	wsID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	readable, err := readableWorkspaceResources(ctx, s.authz, s.queries, wsID)
	if err != nil {
		return nil, err
	}
	environmentID, err := s.workspaceEnvironment(ctx, wsID, "environment_id", req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if environmentID == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "environment_id is required")
	}
	after, err := decodeProblemKey(req.GetPageToken())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(err)
	}
	args := []any{*environmentID, s.clusterSilentAfter.Seconds(), readable}
	response := &resourcev1.ListEnvironmentProblemsResponse{}
	count := apiDb.Named("CountEnvironmentProblemResources",
		environmentProblemsSQL+" SELECT count(DISTINCT resource_id) FROM problems")
	if err = s.db.QueryRow(ctx, count, args...).Scan(&response.ResourceCount); err != nil {
		return nil, fmt.Errorf("count environment problems: %w", err)
	}
	pageSize := normalizePageSize(req.GetPageSize())
	problems, keys, err := s.problemPage(ctx, append(args, after.args()...), pageSize+1)
	if err != nil {
		return nil, err
	}
	if len(problems) > int(pageSize) {
		problems = problems[:pageSize]
		last, encodeErr := json.Marshal(keys[pageSize-1])
		if encodeErr != nil {
			return nil, fmt.Errorf("encode problems page token: %w", encodeErr)
		}
		response.NextPageToken = base64.RawURLEncoding.EncodeToString(last)
	}
	response.Problems = problems
	return response, nil
}

// problemPage reads up to limit problems with their keys.
func (s *ResourceServer) problemPage(
	ctx context.Context,
	args []any,
	limit int32,
) ([]*resourcev1.ResourceProblem, []problemKey, error) {
	rows, err := s.db.Query(ctx, apiDb.Named("ListEnvironmentProblems", environmentProblemsPageSQL),
		append(args, limit)...)
	if err != nil {
		return nil, nil, fmt.Errorf("list environment problems: %w", err)
	}
	defer rows.Close()
	var problems []*resourcev1.ResourceProblem
	var keys []problemKey
	for rows.Next() {
		var key problemKey
		var cause regionCause
		var status string
		problem := &resourcev1.ResourceProblem{}
		if err = rows.Scan(&key.ResourceID, &key.ClusterID, &problem.Name, &key.Name, &problem.Slug,
			&problem.Description, &key.Region, &status, &cause.cause, &cause.placement,
			&cause.unservedDomains, &cause.problem, &key.Severity, &key.Since); err != nil {
			return nil, nil, fmt.Errorf("scan environment problem: %w", err)
		}
		if cause.status, err = parseResourceStatus(status); err != nil {
			return nil, nil, err
		}
		message, messageErr := regionMessage(cause)
		if messageErr != nil {
			return nil, nil, messageErr
		}
		problem.ResourceId, problem.Region, problem.Status = key.ResourceID.String(), key.Region, cause.status
		problem.PlacementStatus = placementStatuses[cause.placement]
		problem.Message = derefString(message)
		problem.Since = optionalTimestamp(key.Since)
		problems = append(problems, problem)
		keys = append(keys, key)
	}
	if err = rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("list environment problems: %w", err)
	}
	return problems, keys, nil
}

// args are the page query's key parameters; a zero key starts at the first problem.
func (k problemKey) args() []any {
	if k.ResourceID == uuid.Nil {
		return []any{nil, nil, nil, nil, nil, nil}
	}
	return []any{k.Severity, k.Since, k.Name, k.Region, k.ResourceID, k.ClusterID}
}

func decodeProblemKey(token string) (problemKey, error) {
	if token == "" {
		return problemKey{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return problemKey{}, errProblemsToken
	}
	var key problemKey
	if err = json.Unmarshal(raw, &key); err != nil || key.ResourceID == uuid.Nil {
		return problemKey{}, errProblemsToken
	}
	return key, nil
}
