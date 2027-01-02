package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/alerts"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	apiDb "github.com/team-loco/loco/api/db"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/capacity"
	"github.com/team-loco/loco/api/storagecount"
	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/contextcause"
)

// storageProblemTypes maps each problem of the storage_problems view to its type and sentence.
var storageProblemTypes = map[string]struct {
	kind    adminv1.StorageProblemType
	message string
}{
	"volume_lost": {
		adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_LOST, "The volume's disk is gone from the cluster.",
	},
	"volume_not_created": {
		adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_NOT_CREATED,
		"The cluster could not create the volume's disk.",
	},
	"volume_not_updated": {
		adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_NOT_UPDATED,
		"The cluster could not change the volume's disk.",
	},
	"volume_unreachable": {
		adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_UNREACHABLE,
		"No server can run the service that uses the volume.",
	},
	"restore_failed": {
		adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_RESTORE_FAILED,
		"The volume could not be filled from its backup.",
	},
	"backup_failed": {
		adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_BACKUP_FAILED,
		"The volume's last backup failed or left temporary disks behind.",
	},
	"backup_overdue": {
		adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_BACKUP_OVERDUE,
		"The volume has had no daily backup for two days.",
	},
	"bucket_not_ready": {
		adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_BUCKET_NOT_READY,
		"The cluster could not set up the bucket or its keys.",
	},
}

var errStorageProblemToken = errors.New("invalid storage problem page token")

// StorageAdminServer shows operators the state of volumes, backups and buckets.
type StorageAdminServer struct {
	pool       *pgxpool.Pool
	queries    genDb.Querier
	authz      *authz.Authorizer
	clickhouse *chClient.Client
	thresholds alerts.Config
}

func NewStorageAdminServer(
	pool *pgxpool.Pool,
	queries genDb.Querier,
	clickhouse *chClient.Client,
	thresholds alerts.Config,
) *StorageAdminServer {
	return &StorageAdminServer{
		pool: pool, queries: queries, authz: authz.New(queries), clickhouse: clickhouse, thresholds: thresholds,
	}
}

// storageProblemCursor is the last row of a page: the order, its sort key and what identifies the row.
type storageProblemCursor struct {
	Order       adminv1.StorageProblemOrder `json:"o,omitempty"`
	Descending  bool                        `json:"d,omitempty"`
	Name        string                      `json:"n,omitempty"`
	Since       time.Time                   `json:"t,omitzero"`
	PlacementID uuid.UUID                   `json:"p"`
	ResourceID  uuid.UUID                   `json:"r"`
	Problem     string                      `json:"q"`
}

func (c storageProblemCursor) key() any {
	if c.Order == adminv1.StorageProblemOrder_STORAGE_PROBLEM_ORDER_UNSPECIFIED {
		return c.Since
	}
	return c.Name
}

// storageProblemSortKeys is the column each order sorts by.
var storageProblemSortKeys = map[adminv1.StorageProblemOrder]string{
	adminv1.StorageProblemOrder_STORAGE_PROBLEM_ORDER_UNSPECIFIED:  "s.since",
	adminv1.StorageProblemOrder_STORAGE_PROBLEM_ORDER_NAME:         "lower(s.name)",
	adminv1.StorageProblemOrder_STORAGE_PROBLEM_ORDER_ORGANIZATION: "lower(s.org_name)",
}

// storageProblemFromSQL is the problems a request matches: $1 is a cluster or null, $2 a resource type or empty,
// $3 the problems or empty, $4 an ILIKE pattern or empty.
const storageProblemFromSQL = `
FROM storage_problems s
WHERE ($1::uuid IS NULL OR s.cluster_id = $1)
  AND ($2::text = '' OR s.kind::text = $2)
  AND (cardinality($3::text[]) = 0 OR s.problem = ANY($3))
  AND ($4::text = '' OR s.name ILIKE $4 OR s.org_name ILIKE $4 OR s.workspace_name ILIKE $4)`

const storageProblemPageSQL = `
SELECT page.key, page.problem, page.kind, page.resource_id, page.name, page.org_id, page.org_name, page.workspace_id,
  page.workspace_name, page.environment_id, e.name, page.cluster_id, c.name, page.region, page.since, page.placement_id,
  h.silent_since,
  COALESCE(CASE WHEN page.problem = 'backup_failed' THEN b.report->'failure'->>'reason'
    WHEN page.problem <> 'backup_overdue' THEN COALESCE(NULLIF(p.rollout->'problem'->>'detail', ''), p.applied_error)
  END, '')
FROM page
JOIN environments e ON e.id = page.environment_id
JOIN clusters c ON c.id = page.cluster_id
LEFT JOIN cluster_heartbeats h ON h.cluster_id = page.cluster_id
JOIN placements p ON p.id = page.placement_id
LEFT JOIN volume_backups b ON b.resource_id = page.resource_id AND b.environment_id = page.environment_id`

// ListStorageProblems lists what is wrong with volumes and buckets. It requires system read.
func (s *StorageAdminServer) ListStorageProblems(
	ctx context.Context,
	req *adminv1.ListStorageProblemsRequest,
) (*adminv1.ListStorageProblemsResponse, error) {
	if err := authorizeSystem(ctx, s.authz, actions.ListClusters); err != nil {
		return nil, err
	}
	after, err := decodeStorageProblemCursor(req)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(err)
	}
	filter, err := storageProblemFilter(req)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "cluster_id is not an ID").WithCause(err)
	}
	pageSize := normalizePageSize(req.GetPageSize())
	problems, last, err := s.storageProblemPage(ctx, filter, after, pageSize)
	if err != nil {
		return nil, fmt.Errorf("list storage problems: %w", err)
	}
	response := &adminv1.ListStorageProblemsResponse{Problems: problems}
	if last != nil {
		token, encodeErr := json.Marshal(last)
		if encodeErr != nil {
			return nil, fmt.Errorf("encode storage problem page token: %w", encodeErr)
		}
		response.NextPageToken = base64.RawURLEncoding.EncodeToString(token)
	}
	count := func(ctx context.Context, limit int32) (n int64, err error) {
		sql := "SELECT count(*) FROM (SELECT 1 " + storageProblemFromSQL + " LIMIT $5) capped"
		err = s.pool.QueryRow(ctx, apiDb.Named("CountStorageProblemRows", sql), append(filter, limit)...).Scan(&n)
		return n, err
	}
	if response.TotalCount, err = totalCount(ctx, req.GetIncludeTotalCount(), count); err != nil {
		return nil, fmt.Errorf("count storage problems: %w", err)
	}
	return response, nil
}

func storageProblemFilter(req *adminv1.ListStorageProblemsRequest) ([]any, error) {
	var cluster *uuid.UUID
	if req.GetClusterId() != "" {
		id, err := uuid.Parse(req.GetClusterId())
		if err != nil {
			return nil, err
		}
		cluster = &id
	}
	kind := map[adminv1.StorageKind]string{
		adminv1.StorageKind_STORAGE_KIND_VOLUME: string(genDb.ResourceTypeVolume),
		adminv1.StorageKind_STORAGE_KIND_BUCKET: string(genDb.ResourceTypeBucket),
	}[req.GetKind()]
	problems := []string{}
	for problem, described := range storageProblemTypes {
		if slices.Contains(req.GetTypes(), described.kind) {
			problems = append(problems, problem)
		}
	}
	return []any{cluster, kind, problems, likePattern(req.GetQuery())}, nil
}

// storageProblemPage reads the page after the cursor, and the cursor of the next one when there is one.
func (s *StorageAdminServer) storageProblemPage(
	ctx context.Context,
	filter []any,
	after storageProblemCursor,
	pageSize int32,
) ([]*adminv1.StorageProblem, *storageProblemCursor, error) {
	sort := storageProblemSortKeys[after.Order]
	direction, compare := sortDirection(after.Descending)
	args := filter
	sql := `WITH page AS (SELECT ` + sort + ` AS key, s.*` +
		storageProblemFromSQL
	if after.PlacementID != uuid.Nil {
		sql += fmt.Sprintf(" AND (%s, s.placement_id, s.resource_id, s.problem) %s ($5, $6, $7, $8)", sort, compare)
		args = append(args, after.key(), after.PlacementID, after.ResourceID, after.Problem)
	}
	order := fmt.Sprintf(" ORDER BY key %[1]s, placement_id %[1]s, resource_id %[1]s, problem %[1]s", direction)
	sql += order + fmt.Sprintf(" LIMIT $%d)", len(args)+1) + storageProblemPageSQL + order
	rows, err := s.pool.Query(ctx, apiDb.Named("ListStorageProblemsPage", sql), append(args, pageSize+1)...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	problems := make([]*adminv1.StorageProblem, 0, pageSize)
	last := after
	for rows.Next() {
		if len(problems) == int(pageSize) {
			return problems, &last, nil
		}
		problem, scanErr := scanStorageProblem(rows, &last)
		if scanErr != nil {
			return nil, nil, scanErr
		}
		problems = append(problems, problem)
	}
	return problems, nil, rows.Err()
}

// secretNames finds the Kubernetes Secret that an error of the cluster's API names.
var secretNames = regexp.MustCompile(`secrets? \\?"[^"]*"`)

// scanStorageProblem reads one row and moves the cursor to it.
func scanStorageProblem(row pgx.Row, cursor *storageProblemCursor) (*adminv1.StorageProblem, error) {
	var (
		key                                          any
		kind                                         string
		orgID, workspaceID, environmentID, clusterID uuid.UUID
		silentSince                                  *time.Time
		out                                          adminv1.StorageProblem
	)
	if err := row.Scan(&key, &cursor.Problem, &kind, &cursor.ResourceID, &out.Name, &orgID, &out.OrgName, &workspaceID,
		&out.WorkspaceName, &environmentID, &out.EnvironmentName, &clusterID, &out.ClusterName, &out.Region,
		&cursor.Since, &cursor.PlacementID, &silentSince, &out.Detail); err != nil {
		return nil, err
	}
	if name, ok := key.(string); ok {
		cursor.Name = name
	}
	described := storageProblemTypes[cursor.Problem]
	out.Type, out.Message = described.kind, described.message
	out.Kind = adminv1.StorageKind_STORAGE_KIND_VOLUME
	if kind == string(genDb.ResourceTypeBucket) {
		out.Kind = adminv1.StorageKind_STORAGE_KIND_BUCKET
	}
	out.ResourceId, out.OrgId = cursor.ResourceID.String(), orgID.String()
	out.WorkspaceId, out.EnvironmentId = workspaceID.String(), environmentID.String()
	out.ClusterId, out.Since = clusterID.String(), timestamppb.New(cursor.Since)
	out.ClusterSilentSince = optionalTimestamp(silentSince)
	out.Detail = secretNames.ReplaceAllString(out.GetDetail(), "a Secret")
	return &out, nil
}

// decodeStorageProblemCursor reads the page token of a request in the same order; the first page's empty token is
// the order alone.
func decodeStorageProblemCursor(req *adminv1.ListStorageProblemsRequest) (storageProblemCursor, error) {
	first := storageProblemCursor{Order: req.GetOrderBy(), Descending: req.GetDescending()}
	if req.GetPageToken() == "" {
		return first, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(req.GetPageToken())
	if err != nil {
		return first, errStorageProblemToken
	}
	var cursor storageProblemCursor
	if err = json.Unmarshal(raw, &cursor); err != nil {
		return first, errStorageProblemToken
	}
	sameOrder := cursor.Order == first.Order && cursor.Descending == first.Descending
	if cursor.PlacementID == uuid.Nil || !sameOrder {
		return first, errStorageProblemToken
	}
	return cursor, nil
}

// objectStoreTimeout bounds how long the totals wait for the object stores' metrics.
const objectStoreTimeout = 5 * time.Second

// ListClusterStorage returns the storage totals of every cluster as last counted. It requires system read.
func (s *StorageAdminServer) ListClusterStorage(
	ctx context.Context,
	_ *adminv1.ListClusterStorageRequest,
) (*adminv1.ListClusterStorageResponse, error) {
	if err := authorizeSystem(ctx, s.authz, actions.ListClusters); err != nil {
		return nil, err
	}
	rows, err := s.queries.ListClusterStorage(ctx)
	if err != nil {
		return nil, fmt.Errorf("list cluster storage: %w", err)
	}
	stores, err := s.objectStores(ctx)
	if err != nil && !errors.Is(err, errNoTelemetry) {
		slog.ErrorContext(ctx, "failed to read the object stores' metrics", "error", err)
	}
	response := &adminv1.ListClusterStorageResponse{
		ObjectStoreMetricsUnavailable: err != nil,
	}
	now := time.Now()
	for _, row := range rows {
		cluster := &adminv1.ClusterStorage{
			ClusterId: row.ID.String(), ClusterName: row.Name, Region: row.Region,
			SilentSince:    optionalTimestamp(row.SilentSince),
			VolumesEnabled: row.Volumes, BackupsEnabled: row.VolumeBackups,
			VolumeCount: row.VolumeCount, VolumeBytes: row.VolumeBytes, BucketCount: row.BucketCount,
			CountedAt: optionalTimestamp(row.CountedAt),
		}
		problems, problemsErr := storagecount.Problems(row.Problems)
		if problemsErr != nil {
			return nil, fmt.Errorf("cluster %s: %w", row.ID, problemsErr)
		}
		for _, found := range problems {
			cluster.ProblemCount += found.Count
			switch storageProblemTypes[found.Problem].kind {
			case adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_BACKUP_FAILED:
				cluster.FailingBackupCount = found.Count
			case adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_BACKUP_OVERDUE:
				cluster.OverdueBackupCount = found.Count
			default:
			}
		}
		pools, poolsErr := storedVolumePools(row.VolumePools)
		if poolsErr != nil {
			return nil, poolsErr
		}
		cluster.VolumePools, cluster.Warnings = s.clusterPools(pools)
		if _, stale := storagecount.Stale(row.CountedAt, row.CreatedAt, now); stale {
			cluster.Warnings = append(cluster.Warnings, storageWarning(warningCountStale, 1))
		}
		if row.BackupsOff {
			cluster.Warnings = append(cluster.Warnings, storageWarning(warningBackupsOff, 1))
		}
		if row.ObjectStore {
			store := stores[row.ID.String()]
			cluster.ObjectStore = s.objectStoreToProto(store)
			cluster.Warnings = append(cluster.Warnings, s.objectStoreWarnings(store)...)
		}
		response.Clusters = append(response.Clusters, cluster)
	}
	return response, nil
}

var errNoTelemetry = errors.New("the API has no ClickHouse")

func (s *StorageAdminServer) objectStores(ctx context.Context) (map[string]chClient.ObjectStore, error) {
	if s.clickhouse == nil {
		return nil, errNoTelemetry
	}
	ctx, cancel := contextcause.WithTimeout(ctx, objectStoreTimeout, "reading object stores")
	defer cancel()
	return s.clickhouse.ObjectStores(ctx, time.Now())
}

// The warnings of ClusterStorage, each under the condition of an alert.
const (
	warningPoolNearFull     = adminv1.ClusterStorageWarningType_CLUSTER_STORAGE_WARNING_TYPE_POOL_NEAR_FULL
	warningPoolOverpromised = adminv1.ClusterStorageWarningType_CLUSTER_STORAGE_WARNING_TYPE_POOL_OVERPROMISED
	warningPoolMissing      = adminv1.ClusterStorageWarningType_CLUSTER_STORAGE_WARNING_TYPE_POOL_MISSING
	warningBackupsOff       = adminv1.ClusterStorageWarningType_CLUSTER_STORAGE_WARNING_TYPE_BACKUPS_OFF
	warningStoreDown        = adminv1.ClusterStorageWarningType_CLUSTER_STORAGE_WARNING_TYPE_OBJECT_STORE_DOWN
	warningStoreDegraded    = adminv1.ClusterStorageWarningType_CLUSTER_STORAGE_WARNING_TYPE_OBJECT_STORE_DEGRADED
	warningStoreNearFull    = adminv1.ClusterStorageWarningType_CLUSTER_STORAGE_WARNING_TYPE_OBJECT_STORE_NEAR_FULL
	warningCountStale       = adminv1.ClusterStorageWarningType_CLUSTER_STORAGE_WARNING_TYPE_COUNT_STALE
)

func storageWarning(kind adminv1.ClusterStorageWarningType, count int) *adminv1.ClusterStorageWarning {
	return &adminv1.ClusterStorageWarning{Type: kind, Count: int32(count)}
}

// clusterPools returns a cluster's pools, those with a warning first, and its warnings about them.
func (s *StorageAdminServer) clusterPools(
	pools []capacity.VolumePool,
) ([]*adminv1.ClusterVolumePool, []*adminv1.ClusterStorageWarning) {
	var wrong, fine []*adminv1.ClusterVolumePool
	nearFull, overpromised := map[string]bool{}, map[string]bool{}
	for _, pool := range pools {
		shown := &adminv1.ClusterVolumePool{
			Pool:         volumePoolProto(pool),
			NearFull:     s.thresholds.VolumePoolNearFull(pool),
			Overpromised: pool.Overpromised(),
		}
		if shown.GetNearFull() {
			nearFull[pool.Server] = true
		}
		if shown.GetOverpromised() {
			overpromised[pool.Server] = true
		}
		missing := pool.Size == 0
		if shown.GetNearFull() || shown.GetOverpromised() || missing {
			wrong = append(wrong, shown)
		} else {
			fine = append(fine, shown)
		}
	}
	var warnings []*adminv1.ClusterStorageWarning
	if len(nearFull) > 0 {
		warnings = append(warnings, storageWarning(warningPoolNearFull, len(nearFull)))
	}
	if len(overpromised) > 0 {
		warnings = append(warnings, storageWarning(warningPoolOverpromised, len(overpromised)))
	}
	if servers, missing := capacity.MissingPools(pools); missing {
		warnings = append(warnings, storageWarning(warningPoolMissing, len(servers)))
	}
	return append(wrong, fine...), warnings
}

func (s *StorageAdminServer) objectStoreWarnings(store chClient.ObjectStore) []*adminv1.ClusterStorageWarning {
	var warnings []*adminv1.ClusterStorageWarning
	switch store.State() {
	case chClient.ObjectStoreDown:
		warnings = append(warnings, storageWarning(warningStoreDown, 1))
	case chClient.ObjectStoreDegraded:
		warnings = append(warnings, storageWarning(warningStoreDegraded, 1))
	case chClient.ObjectStoreOK, chClient.ObjectStoreUnknown:
	}
	if s.thresholds.ObjectStoreNearFull(store) {
		warnings = append(warnings, storageWarning(warningStoreNearFull, 1))
	}
	return warnings
}

var objectStoreStates = map[chClient.ObjectStoreState]adminv1.ObjectStoreState{
	chClient.ObjectStoreUnknown:  adminv1.ObjectStoreState_OBJECT_STORE_STATE_UNSPECIFIED,
	chClient.ObjectStoreOK:       adminv1.ObjectStoreState_OBJECT_STORE_STATE_OK,
	chClient.ObjectStoreDegraded: adminv1.ObjectStoreState_OBJECT_STORE_STATE_DEGRADED,
	chClient.ObjectStoreDown:     adminv1.ObjectStoreState_OBJECT_STORE_STATE_DOWN,
}

// objectStoreToProto leaves the size unset for a store that has not measured it.
func (s *StorageAdminServer) objectStoreToProto(store chClient.ObjectStore) *adminv1.ObjectStore {
	result := &adminv1.ObjectStore{
		State:         objectStoreStates[store.State()],
		ReadyPodCount: int32(store.ReadyPods), DesiredPodCount: int32(store.DesiredPods),
		NearFull: s.thresholds.ObjectStoreNearFull(store),
	}
	if store.SizeBytes > 0 {
		result.SizeBytes, result.UsedBytes = &store.SizeBytes, &store.UsedBytes
		result.OfflineDiskCount, result.MeasuredAt = new(int32(store.OfflineDisks)), timestamppb.New(store.MeasuredAt)
	}
	return result
}
