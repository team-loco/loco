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
	genDb "github.com/team-loco/loco/api/gen/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// environmentProblemsSQL counts the resources with a problem in environment $1 and lists one page
// of the problems after the key $4-$9 ($4 NULL for the first page), with clusters silent after
// $2 seconds, limited to the resources $3 unless it is NULL and to the resource $11 unless it is
// NULL. A problem with no since sorts after every one with a time.
const environmentProblemsSQL = `WITH problems AS MATERIALIZED (
  SELECT s.resource_id, s.cluster_id, s.region, s.status, s.status_cause, s.placement_status,
    -- A warning leaves the status as it was, so it started when its cluster reported it.
    COALESCE(CASE WHEN s.problem_level = 'PROBLEM_SEVERITY_WARNING' THEN s.problem_since END, s.status_since) AS since,
    s.problem_severity AS severity, s.problem_level
  FROM (` + regionStatusesSQL + `
    WHERE i.environment_id = $1 AND ($3::uuid[] IS NULL OR i.resource_id = ANY($3::uuid[]))
      AND ($11::uuid IS NULL OR i.resource_id = $11::uuid)) s
  WHERE s.problem_severity IS NOT NULL
),
page AS (
  SELECT p.*, r.name, lower(r.name) AS name_key, r.slug, r.description
  FROM problems p JOIN resources r ON r.id = p.resource_id
  WHERE $4::int IS NULL
    OR (p.severity, COALESCE(p.since, 'infinity'), lower(r.name), p.region, p.resource_id, p.cluster_id)
      > ($4::int, COALESCE($5::timestamptz, 'infinity'), $6::text, $7::text, $8::uuid, $9::uuid)
  ORDER BY p.severity, COALESCE(p.since, 'infinity'), lower(r.name), p.region, p.resource_id, p.cluster_id
  LIMIT $10
)
SELECT (SELECT count(DISTINCT resource_id) FROM problems)::int,
  COALESCE((
    SELECT json_agg(x ORDER BY x.severity, COALESCE(x.since, 'infinity'), x.name_key, x.region,
      x.resource_id, x.cluster_id)
    FROM (
      -- Only the page's rows read the inputs of their messages.
      SELECT page.*, i.problem, i.unserved_domains FROM page
      JOIN resource_region_inputs i ON i.resource_id = page.resource_id AND i.environment_id = $1
        AND i.cluster_id = page.cluster_id
    ) x
  ), '[]')`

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

// problemRow is one row of environmentProblemsSQL's page.
type problemRow struct {
	ResourceID      uuid.UUID             `json:"resource_id"`
	ClusterID       uuid.UUID             `json:"cluster_id"`
	Name            string                `json:"name"`
	NameKey         string                `json:"name_key"`
	Slug            string                `json:"slug"`
	Description     string                `json:"description"`
	Region          string                `json:"region"`
	Status          string                `json:"status"`
	StatusCause     string                `json:"status_cause"`
	PlacementStatus genDb.PlacementStatus `json:"placement_status"`
	UnservedDomains []string              `json:"unserved_domains"`
	Problem         json.RawMessage       `json:"problem"`
	Severity        int32                 `json:"severity"`
	ProblemLevel    *string               `json:"problem_level"`
	Since           *time.Time            `json:"since"`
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
	var resourceID *uuid.UUID
	if req.GetResourceId() != "" {
		id, parseErr := parseID("resource_id", req.GetResourceId())
		if parseErr != nil {
			return nil, parseErr
		}
		resourceID = &id
	}
	after, err := decodeProblemKey(req.GetPageToken())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(err)
	}
	pageSize := normalizePageSize(req.GetPageSize())
	args := append([]any{*environmentID, s.clusterSilentAfter.Seconds(), readable}, after.args()...)
	response := &resourcev1.ListEnvironmentProblemsResponse{}
	var page []byte
	query := apiDb.Named("ListEnvironmentProblems", environmentProblemsSQL)
	err = s.db.QueryRow(ctx, query, append(args, pageSize+1, resourceID)...).Scan(&response.ResourceCount, &page)
	if err != nil {
		return nil, fmt.Errorf("list environment problems: %w", err)
	}
	var rows []problemRow
	if err = json.Unmarshal(page, &rows); err != nil {
		return nil, fmt.Errorf("decode environment problems: %w", err)
	}
	if len(rows) > int(pageSize) {
		rows = rows[:pageSize]
		last := rows[pageSize-1]
		token, encodeErr := json.Marshal(problemKey{
			Severity: last.Severity, Since: last.Since, Name: last.NameKey, Region: last.Region,
			ResourceID: last.ResourceID, ClusterID: last.ClusterID,
		})
		if encodeErr != nil {
			return nil, fmt.Errorf("encode problems page token: %w", encodeErr)
		}
		response.NextPageToken = base64.RawURLEncoding.EncodeToString(token)
	}
	for _, row := range rows {
		problem, problemErr := resourceProblem(row)
		if problemErr != nil {
			return nil, problemErr
		}
		response.Problems = append(response.Problems, problem)
	}
	return response, nil
}

func resourceProblem(row problemRow) (*resourcev1.ResourceProblem, error) {
	status, err := parseResourceStatus(row.Status)
	if err != nil {
		return nil, err
	}
	level, err := parseProblemLevel(row.ProblemLevel)
	if err != nil {
		return nil, err
	}
	explanation, err := regionMessage(regionCause{
		cause: row.StatusCause, unservedDomains: row.UnservedDomains, problem: row.Problem,
		status: status, placement: row.PlacementStatus,
	})
	if err != nil {
		return nil, err
	}
	problem := &resourcev1.ResourceProblem{
		ResourceId:      row.ResourceID.String(),
		Name:            row.Name,
		Slug:            row.Slug,
		Description:     row.Description,
		Region:          row.Region,
		Status:          status,
		PlacementStatus: placementStatuses[row.PlacementStatus],
		Since:           optionalTimestamp(row.Since),
		Severity:        level,
	}
	if explanation != nil {
		problem.Message, problem.Detail, problem.Facts = explanation.message, explanation.detail, explanation.facts
	}
	return problem, nil
}

// args are the query's key parameters; a zero key starts at the first problem.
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
