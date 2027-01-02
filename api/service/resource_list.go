package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	apiDb "github.com/team-loco/loco/api/db"
	genDb "github.com/team-loco/loco/api/gen/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// resourceListSQL defines the resources ListWorkspaceResources matches as the CTE matched, with
// the values its filters and facets read, scoped to $3's environment when it is set, and the
// per-environment sort values, scoped to $10's.
// $1 workspace, $2 cluster silence in seconds, $3 environment or NULL, $4 ILIKE pattern or ”,
// $5 status name or ”, $6 not deployed, $7 region or ”, $8 type or ”, $9 environment scoped,
// $10 sort environment or NULL, $11 the resources to list, or NULL for every resource,
// $12 the environment that decides which volumes are attached, or NULL, $13 leave those out.
// matching ignores $13; matched applies it.
const resourceListSQL = `WITH ws AS MATERIALIZED (
  SELECT r.id, r.name, r.slug, r.description, r.type::text AS type, r.created_at
  FROM resources r WHERE r.workspace_id = $1 AND ($11::uuid[] IS NULL OR r.id = ANY($11::uuid[]))
),
regions AS MATERIALIZED (
  SELECT g.resource_id, g.environment_id, g.region, g.desired_replicas, g.placement_status,
    NULLIF(concat_ws('@', concat_ws(':', d.image_repository, NULLIF(d.image_tag, '')),
                   NULLIF(d.image_digest, '')), '') AS image,
    g.status
  FROM (` + regionStatusesSQL + `
    WHERE i.resource_id = ANY(ARRAY(SELECT id FROM ws))
      AND ($3::uuid IS NULL OR $10::uuid IS NULL OR i.environment_id IN ($3::uuid, $10::uuid))) g
  JOIN deployments d ON d.id = g.deployment_id
),
cells AS (
  SELECT resource_id, environment_id, environment_status(array_agg(status)) AS status
  FROM regions GROUP BY resource_id, environment_id
),
counted_environments AS (
  -- The environments that decide whether a volume is attached: $12 when it is in it, else all it is in.
  SELECT v.resource_id, v.environment_id FROM resource_environments v
  WHERE $12::uuid IS NOT NULL
    AND v.resource_id = ANY(ARRAY(SELECT id FROM ws WHERE type = 'volume'))
    AND (v.environment_id = $12::uuid OR NOT EXISTS (
      SELECT 1 FROM resource_environments h WHERE h.resource_id = v.resource_id AND h.environment_id = $12::uuid))
),
volumes_in_use AS (
  SELECT c.resource_id AS id FROM counted_environments c
  GROUP BY c.resource_id
  HAVING bool_and(EXISTS (SELECT 1 FROM volume_mounts vm
    WHERE vm.volume_id = c.resource_id AND vm.environment_id = c.environment_id))
),
facts AS (
  SELECT ws.id, ws.name, ws.slug, ws.description, ws.type, ws.created_at, lower(ws.name) AS name_key,
    ARRAY(SELECT c.status FROM cells c WHERE c.resource_id = ws.id
      AND ($3::uuid IS NULL OR c.environment_id = $3::uuid)) AS statuses,
    ARRAY(SELECT c.status FROM cells c WHERE c.resource_id = ws.id
      AND ($10::uuid IS NULL OR c.environment_id = $10::uuid)) AS sort_statuses,
    ARRAY(SELECT g.region FROM regions g
      WHERE g.resource_id = ws.id AND ($3::uuid IS NULL OR g.environment_id = $3::uuid)
      UNION SELECT t.key FROM resource_environments cfg CROSS JOIN LATERAL jsonb_each(cfg.spec->'regions') t
        WHERE cfg.resource_id = ws.id AND ($3::uuid IS NULL OR cfg.environment_id = $3::uuid)
          AND t.value->>'enabled' = 'true'
      ORDER BY 1) AS regions,
    ARRAY(SELECT DISTINCT g.image FROM regions g
      WHERE g.resource_id = ws.id AND g.image <> '' AND ($3::uuid IS NULL OR g.environment_id = $3::uuid)) AS images,
    (SELECT COALESCE(sum(g.desired_replicas), 0) FROM regions g
      WHERE g.resource_id = ws.id AND ($3::uuid IS NULL OR g.environment_id = $3::uuid))::bigint AS replicas,
    (SELECT max(n.at) FROM (
      SELECT DISTINCT ON (d.environment_id) COALESCE(d.started_at, d.created_at) AS at FROM deployments d
      WHERE d.resource_id = ws.id AND ($10::uuid IS NULL OR d.environment_id = $10::uuid)
      ORDER BY d.environment_id, d.created_at DESC, d.id DESC) n) AS deployed_at,
    ws.id IN (SELECT u.id FROM volumes_in_use u) AS attached
  FROM ws
),
matching AS NOT MATERIALIZED (
  SELECT * FROM facts f
  WHERE ($4 = '' OR f.name ILIKE $4 OR f.slug ILIKE $4 OR f.description ILIKE $4
      OR EXISTS (SELECT 1 FROM resource_domains rd
        WHERE rd.resource_id = f.id AND ($3::uuid IS NULL OR rd.environment_id = $3::uuid)
          AND rd.domain ILIKE $4)
      OR EXISTS (SELECT 1 FROM unnest(f.regions || f.images) v WHERE v ILIKE $4)
      OR EXISTS (SELECT 1 FROM volume_mounts vm JOIN resources v ON v.id = vm.volume_id
        WHERE vm.resource_id = f.id AND COALESCE(vm.environment_id = COALESCE($3::uuid, $12::uuid), true)
          AND (v.name ILIKE $4 OR v.slug ILIKE $4)))
    AND ($5 = '' OR $5 = ANY(f.statuses))
    AND (NOT $6 OR cardinality(f.statuses) = 0)
    AND ($7 = '' OR $7 = ANY(f.regions))
    AND ($8 = '' OR f.type = $8)
    AND (NOT $9
      OR EXISTS (SELECT 1 FROM resource_environments re
        WHERE re.resource_id = f.id AND re.environment_id = $3::uuid)
      OR NOT EXISTS (SELECT 1 FROM resource_environments re WHERE re.resource_id = f.id))
),
matched AS (
  SELECT * FROM matching WHERE NOT ($13 AND attached)
)`

const resourceSizeSQL = `
  LEFT JOIN LATERAL (
    SELECT cpu_millicores(sized.target->>'cpu') AS cpu,
           memory_bytes(sized.target->>'memory') AS memory
    FROM resource_environments config
    LEFT JOIN LATERAL (
      SELECT t.key AS region, t.value AS target FROM jsonb_each(config.spec->'regions') t
      WHERE t.value->>'enabled' = 'true' ORDER BY t.key LIMIT 1
    ) desired ON true
    LEFT JOIN LATERAL (
      SELECT d.spec->'regions'->l.region AS target
      FROM live_regions l JOIN deployments d ON d.id = l.deployment_id
      WHERE l.resource_id = config.resource_id AND l.environment_id = config.environment_id
        AND d.spec->'regions' ? l.region
      ORDER BY COALESCE(l.region = desired.region, false) DESC, l.region, d.created_at DESC, d.id DESC LIMIT 1
    ) live ON true
    CROSS JOIN LATERAL (SELECT COALESCE(live.target, desired.target) AS target) sized
    WHERE config.resource_id = m.id AND ($10::uuid IS NULL OR config.environment_id = $10::uuid)
    ORDER BY cpu DESC, memory DESC, config.environment_id LIMIT 1
  ) size ON true`

// The sort keys of each order as k1, k2 and kt; every order then sorts by name_key and id.
var resourceOrderKeys = map[resourcev1.ResourceOrder]string{
	resourcev1.ResourceOrder_RESOURCE_ORDER_NAME: `0::bigint, 0::bigint, name_key`,
	resourcev1.ResourceOrder_RESOURCE_ORDER_STATUS: `COALESCE((SELECT min(CASE
	    WHEN s IN ('RESOURCE_STATUS_DEGRADED', 'RESOURCE_STATUS_UNAVAILABLE') THEN 0
	    WHEN s IN ('RESOURCE_STATUS_UNKNOWN', 'RESOURCE_STATUS_DEPLOYING') THEN 1
	    WHEN s = 'RESOURCE_STATUS_HEALTHY' THEN 3
	    ELSE 2 END) FROM unnest(sort_statuses) s), 4)::bigint, 0::bigint, ''::text`,
	resourcev1.ResourceOrder_RESOURCE_ORDER_CREATED: `(EXTRACT(EPOCH FROM created_at) * 1000000)::bigint,
	    0::bigint, ''::text`,
	resourcev1.ResourceOrder_RESOURCE_ORDER_SIZE:     `COALESCE(size.cpu, 0), COALESCE(size.memory, 0), ''::text`,
	resourcev1.ResourceOrder_RESOURCE_ORDER_REGION:   `0::bigint, 0::bigint, COALESCE(regions[1], '')`,
	resourcev1.ResourceOrder_RESOURCE_ORDER_REPLICAS: `replicas, 0::bigint, ''::text`,
	resourcev1.ResourceOrder_RESOURCE_ORDER_DEPLOYED: `COALESCE((EXTRACT(EPOCH FROM deployed_at) * 1000000)::bigint, 0),
	    0::bigint, ''::text`,
}

var (
	errResourcesToken      = errors.New("invalid resources page token")
	errUnknownResourceType = errors.New("unknown resource type")
)

// resourceFilter holds the parameters of resourceListSQL.
type resourceFilter struct {
	workspaceID       uuid.UUID
	silentSeconds     float64
	environmentID     *uuid.UUID
	pattern           string
	status            string
	notDeployed       bool
	region            string
	resourceType      string
	environmentScoped bool
	sortEnvironmentID *uuid.UUID
	// ids limits the list to these resources; nil lists every resource of the workspace.
	ids []uuid.UUID
	// attachedEnvironmentID decides which volumes are attached; nil attaches none.
	attachedEnvironmentID *uuid.UUID
	hideAttached          bool
}

func (f resourceFilter) args() []any {
	return []any{
		f.workspaceID, f.silentSeconds, f.environmentID, f.pattern, f.status, f.notDeployed,
		f.region, f.resourceType, f.environmentScoped, f.sortEnvironmentID, f.ids,
		f.attachedEnvironmentID, f.hideAttached,
	}
}

// resourceKey is a row's position in an order; a page token is the last row's key.
type resourceKey struct {
	Order      resourcev1.ResourceOrder `json:"o"`
	Descending bool                     `json:"d"`
	SortEnv    string                   `json:"e,omitempty"`
	K1         int64                    `json:"k1"`
	K2         int64                    `json:"k2"`
	Text       string                   `json:"t"`
	Name       string                   `json:"n"`
	ID         uuid.UUID                `json:"id"`
}

// ListWorkspaceResources lists the resources of a workspace that the request's query and filters
// match, in the request's order.
func (s *ResourceServer) ListWorkspaceResources(
	ctx context.Context,
	req *resourcev1.ListWorkspaceResourcesRequest,
) (*resourcev1.ListWorkspaceResourcesResponse, error) {
	wsID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	readable, err := readableWorkspaceResources(ctx, s.authz, s.queries, wsID)
	if err != nil {
		return nil, err
	}
	filter, err := s.resourceFilter(ctx, wsID, req)
	if err != nil {
		return nil, err
	}
	if filter.ids, err = requestedResources(readable, req.GetResourceIds()); err != nil {
		return nil, err
	}
	order, descending := req.GetOrderBy(), req.GetDescending()
	if order == resourcev1.ResourceOrder_RESOURCE_ORDER_UNSPECIFIED {
		order, descending = resourcev1.ResourceOrder_RESOURCE_ORDER_CREATED, true
	}
	after, err := decodeResourceKey(req.GetPageToken(), resourceKey{
		Order: order, Descending: descending, SortEnv: req.GetSortEnvironmentId(),
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(err)
	}
	pageSize := normalizePageSize(req.GetPageSize())
	keys, err := s.resourcePage(ctx, filter, after, pageSize+1)
	if err != nil {
		return nil, fmt.Errorf("list resources: %w", err)
	}
	response := &resourcev1.ListWorkspaceResourcesResponse{}
	if len(keys) > int(pageSize) {
		keys = keys[:pageSize]
		last, encodeErr := json.Marshal(keys[len(keys)-1])
		if encodeErr != nil {
			return nil, fmt.Errorf("encode resources page token: %w", encodeErr)
		}
		response.NextPageToken = base64.RawURLEncoding.EncodeToString(last)
	}
	if response.Resources, err = s.listedResources(ctx, keys); err != nil {
		return nil, err
	}
	count := func(ctx context.Context, limit int32) (int64, error) {
		var n int64
		sql := apiDb.Named("CountMatchedWorkspaceResources",
			fmt.Sprintf("%s SELECT count(*) FROM (SELECT 1 FROM matched LIMIT $%d) capped",
				resourceListSQL, len(filter.args())+1))
		scanErr := s.db.QueryRow(ctx, sql, append(filter.args(), limit)...).Scan(&n)
		return n, scanErr
	}
	response.TotalCount, err = totalCount(ctx, req.GetIncludeTotalCount(), count)
	if err != nil {
		return nil, fmt.Errorf("count resources: %w", err)
	}
	if req.GetIncludeFacets() {
		if response.Facets, err = s.resourceFacets(ctx, filter); err != nil {
			return nil, err
		}
	}
	return response, nil
}

// requestedResources narrows readable, nil for every resource, to the requested IDs when there are
// any; a non-nil empty result matches no resource.
func requestedResources(readable []uuid.UUID, requested []string) ([]uuid.UUID, error) {
	ids, err := parseIDs("resource_ids", requested)
	if err != nil {
		return nil, err
	}
	if ids == nil {
		return readable, nil
	}
	if readable == nil {
		return ids, nil
	}
	narrowed := []uuid.UUID{}
	for _, id := range ids {
		if slices.Contains(readable, id) {
			narrowed = append(narrowed, id)
		}
	}
	return narrowed, nil
}

// resourceFilter reads the request's filters; environment_id and sort_environment_id must name
// environments of the workspace.
func (s *ResourceServer) resourceFilter(
	ctx context.Context,
	wsID uuid.UUID,
	req *resourcev1.ListWorkspaceResourcesRequest,
) (resourceFilter, error) {
	filter := resourceFilter{
		workspaceID:       wsID,
		silentSeconds:     s.clusterSilentAfter.Seconds(),
		pattern:           likePattern(req.GetQuery()),
		notDeployed:       req.GetNotDeployed(),
		region:            req.GetRegion(),
		environmentScoped: req.GetEnvironmentScoped(),
		hideAttached:      req.GetHideAttachedVolumes(),
	}
	if req.GetStatus() != resourcev1.ResourceStatus_RESOURCE_STATUS_UNSPECIFIED {
		filter.status = req.GetStatus().String()
	}
	if req.GetType() != resourcev1.ResourceType_RESOURCE_TYPE_UNSPECIFIED {
		filter.resourceType = strings.ToLower(strings.TrimPrefix(req.GetType().String(), "RESOURCE_TYPE_"))
	}
	var err error
	if filter.environmentID, err = s.workspaceEnvironment(
		ctx,
		wsID,
		"environment_id",
		req.GetEnvironmentId(),
	); err != nil {
		return resourceFilter{}, err
	}
	if filter.attachedEnvironmentID, err = s.workspaceEnvironment(
		ctx,
		wsID,
		"attached_volumes_environment_id",
		req.GetAttachedVolumesEnvironmentId(),
	); err != nil {
		return resourceFilter{}, err
	}
	filter.sortEnvironmentID = filter.environmentID
	if req.GetSortEnvironmentId() != "" {
		filter.sortEnvironmentID, err = s.workspaceEnvironment(
			ctx,
			wsID,
			"sort_environment_id",
			req.GetSortEnvironmentId(),
		)
		if err != nil {
			return resourceFilter{}, err
		}
	}
	return filter, nil
}

// workspaceEnvironment parses an optional environment ID of the workspace; nil when raw is empty.
func (s *ResourceServer) workspaceEnvironment(
	ctx context.Context,
	wsID uuid.UUID,
	field, raw string,
) (*uuid.UUID, error) {
	if raw == "" {
		return nil, nil
	}
	environmentID, err := parseID(field, raw)
	if err != nil {
		return nil, err
	}
	environment, err := s.queries.GetEnvironmentByID(ctx, environmentID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && environment.WorkspaceID != wsID {
		return nil, ErrEnvironmentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get environment: %w", err)
	}
	return &environmentID, nil
}

func (s *ResourceServer) resourcePage(
	ctx context.Context,
	filter resourceFilter,
	after resourceKey,
	limit int32,
) ([]resourceKey, error) {
	args := filter.args()
	sql := resourceListSQL + " SELECT id, name_key, k1, k2, kt FROM (SELECT m.id, m.name_key, x.k1, x.k2, x.kt" +
		" FROM matched m"
	if after.Order == resourcev1.ResourceOrder_RESOURCE_ORDER_SIZE {
		sql += resourceSizeSQL
	}
	sql += " CROSS JOIN LATERAL (SELECT " + resourceOrderKeys[after.Order] + ") x (k1, k2, kt)) k"
	direction, beyond := "ASC", ">"
	if after.Descending {
		direction, beyond = "DESC", "<"
	}
	if after.ID != uuid.Nil {
		n := len(args)
		sql += fmt.Sprintf(" WHERE (k1, k2, kt) %[1]s ($%[2]d, $%[3]d, $%[4]d)"+
			" OR ((k1, k2, kt) = ($%[2]d, $%[3]d, $%[4]d) AND (name_key, id) > ($%[5]d, $%[6]d))",
			beyond, n+1, n+2, n+3, n+4, n+5)
		args = append(args, after.K1, after.K2, after.Text, after.Name, after.ID)
	}
	sql += fmt.Sprintf(" ORDER BY k1 %[1]s, k2 %[1]s, kt %[1]s, name_key, id LIMIT $%[2]d", direction, len(args)+1)
	rows, err := s.db.Query(ctx, apiDb.Named("ListWorkspaceResourcesPage", sql), append(args, limit)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (resourceKey, error) {
		key := resourceKey{Order: after.Order, Descending: after.Descending, SortEnv: after.SortEnv}
		err := row.Scan(&key.ID, &key.Name, &key.K1, &key.K2, &key.Text)
		return key, err
	})
}

// listedResources loads the resources of keys, in keys' order, with their domains and statuses.
func (s *ResourceServer) listedResources(ctx context.Context, keys []resourceKey) ([]*resourcev1.Resource, error) {
	ids := make([]uuid.UUID, len(keys))
	for i, key := range keys {
		ids[i] = key.ID
	}
	dbResources, err := s.queries.ListResourcesByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list resources by ID: %w", err)
	}
	allDomains, err := s.queries.ListResourceDomainsForResources(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list resource domains: %w", err)
	}
	configs, err := s.queries.ListResourceEnvironments(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list resource environments: %w", err)
	}
	configsByResource := make(map[uuid.UUID][]genDb.ResourceEnvironment, len(ids))
	for _, config := range configs {
		configsByResource[config.ResourceID] = append(configsByResource[config.ResourceID],
			genDb.ResourceEnvironment(config))
	}
	statuses, err := s.environmentStatuses(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("derive resource statuses: %w", err)
	}
	for _, environments := range statuses {
		for _, environment := range environments {
			for _, region := range environment.GetRegions() {
				region.Replicas = nil
			}
		}
	}
	domainsByResource := make(map[uuid.UUID][]genDb.ListResourceDomainsForResourcesRow, len(ids))
	for _, domain := range allDomains {
		resourceID := domain.ResourceDomain.ResourceID
		domainsByResource[resourceID] = append(domainsByResource[resourceID], domain)
	}
	volumes, err := readVolumeStates(ctx, s.queries, dbResources)
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]*resourcev1.Resource, len(dbResources))
	for _, dbResource := range dbResources {
		resource, protoErr := s.dbResourceToProto(
			dbResource,
			configsByResource[dbResource.ID],
			statuses[dbResource.ID],
			domainsByResource[dbResource.ID],
			volumes,
		)
		if protoErr != nil {
			return nil, protoErr
		}
		byID[dbResource.ID] = resource
	}
	resources := make([]*resourcev1.Resource, 0, len(ids))
	for _, id := range ids {
		// A resource deleted between the two reads drops off this page.
		if resource, ok := byID[id]; ok {
			resources = append(resources, resource)
		}
	}
	return resources, nil
}

// resourceFacets counts the matched resources per status, region and type, each without its own
// filter; the region facet also ignores the status filters and lists every region of the workspace.
func (s *ResourceServer) resourceFacets(
	ctx context.Context,
	filter resourceFilter,
) (*resourcev1.ResourceFacets, error) {
	facets := &resourcev1.ResourceFacets{}
	byStatus := filter
	byStatus.status, byStatus.notDeployed = "", false
	statuses, err := s.facetCounts(ctx, "CountWorkspaceResourcesByStatus", byStatus,
		` SELECT s, count(*) FROM matched m CROSS JOIN LATERAL (
	    SELECT DISTINCT s FROM unnest(m.statuses) s WHERE s IS NOT NULL
	    UNION ALL SELECT '' WHERE cardinality(m.statuses) = 0) x (s)
	  GROUP BY s ORDER BY s`)
	if err != nil {
		return nil, fmt.Errorf("count resources by status: %w", err)
	}
	for _, c := range statuses {
		if c.value == "" {
			facets.NotDeployed = c.count
			continue
		}
		status, parseErr := parseResourceStatus(c.value)
		if parseErr != nil {
			return nil, parseErr
		}
		facets.Statuses = append(facets.Statuses, &resourcev1.ResourceStatusCount{Status: status, Count: c.count})
	}
	byRegion := byStatus
	byRegion.region = ""
	regions, err := s.facetCounts(
		ctx,
		"CountWorkspaceResourcesByRegion",
		byRegion,
		` SELECT g, count(m.id) FROM (SELECT DISTINCT unnest(regions) g FROM facts) a
	  LEFT JOIN matched m ON g = ANY(m.regions) GROUP BY g ORDER BY g`,
	)
	if err != nil {
		return nil, fmt.Errorf("count resources by region: %w", err)
	}
	for _, c := range regions {
		facets.Regions = append(facets.Regions, &resourcev1.ResourceRegionCount{Region: c.value, Count: c.count})
	}
	byType := filter
	byType.resourceType = ""
	types, err := s.facetCounts(ctx, "CountWorkspaceResourcesByType", byType,
		// The attached volumes come back as the type ''.
		` SELECT x.t, x.n FROM (
	    SELECT type, count(*) AS n, count(*) FILTER (WHERE attached) AS in_use FROM matching GROUP BY type) g
	  CROSS JOIN LATERAL (VALUES (g.type, g.n), ('', g.in_use)) x (t, n)
	  WHERE x.n > 0 ORDER BY x.t`)
	if err != nil {
		return nil, fmt.Errorf("count resources by type: %w", err)
	}
	for _, c := range types {
		if c.value == "" {
			facets.AttachedVolumes = c.count
			continue
		}
		resourceType, typeErr := resourceTypeProto(c.value)
		if typeErr != nil {
			return nil, typeErr
		}
		facets.Types = append(facets.Types, &resourcev1.ResourceTypeCount{Type: resourceType, Count: c.count})
	}
	return facets, nil
}

// resourceTypeProto converts a database resource type name.
func resourceTypeProto(name string) (resourcev1.ResourceType, error) {
	value, ok := resourcev1.ResourceType_value["RESOURCE_TYPE_"+strings.ToUpper(name)]
	if !ok {
		return 0, fmt.Errorf("%w: %q", errUnknownResourceType, name)
	}
	return resourcev1.ResourceType(value), nil
}

type facetCount struct {
	value string
	count int32
}

func (s *ResourceServer) facetCounts(
	ctx context.Context,
	name string,
	filter resourceFilter,
	query string,
) ([]facetCount, error) {
	rows, err := s.db.Query(ctx, apiDb.Named(name, resourceListSQL+query), filter.args()...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (facetCount, error) {
		var value string
		var n int64
		err := row.Scan(&value, &n)
		return facetCount{value: value, count: cappedCount(n)}, err
	})
}

// decodeResourceKey reads a page token of key's order, direction and sort environment; the first
// page's empty token is key itself.
func decodeResourceKey(token string, key resourceKey) (resourceKey, error) {
	if token == "" {
		return key, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return key, errResourcesToken
	}
	var decoded resourceKey
	if err = json.Unmarshal(raw, &decoded); err != nil || decoded.ID == uuid.Nil ||
		decoded.Order != key.Order || decoded.Descending != key.Descending || decoded.SortEnv != key.SortEnv {
		return key, errResourcesToken
	}
	return decoded, nil
}
