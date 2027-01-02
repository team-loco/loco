package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/capacity"
	"github.com/team-loco/loco/api/pkg/pgnotify"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	errInvalidClusterKey      = errors.New("invalid cluster key")
	errEnrollmentRejected     = errors.New("join token is invalid, expired or used, or belongs to another cluster")
	errClusterKeyEnrolled     = errors.New("this Kubernetes cluster is already enrolled as another cluster")
	errClusterKeyMismatch     = errors.New("agent runs in a different Kubernetes cluster than the one enrolled")
	errInvalidRegisterRequest = errors.New("invalid registration request")
	errRegionMismatch         = errors.New("the worker chart's global.region is not the cluster's region")
)

type AgentConfig struct {
	ServiceDefaults      servicedefaults.Defaults
	AssertionMaxLifetime time.Duration
	JoinTokenTTL         time.Duration
	JoinTokenMaxTTL      time.Duration
	// WorkspaceNamespaceGrace keeps an environment namespace after its last placement leaves a cluster.
	WorkspaceNamespaceGrace time.Duration
	// ApplyAttempts and ApplyRetryDelay (seconds) bound how often the API resends a placement a cluster fails to apply.
	ApplyAttempts     int32
	ApplyRetryDelay   int32
	RegistryTokenMode bool
	// CountLimits are the install's count limits, which prune the job run history a cluster reports.
	CountLimits *configv1.CountLimits
}

// AgentServer implements the AgentService for agent communication.
type AgentServer struct {
	db                *pgxpool.Pool
	queries           genDb.Querier
	notifier          *pgnotify.Notifier
	sources           SourceBucket
	provider          secretkeys.Provider
	config            AgentConfig
	clusters          *ClusterAuthenticator
	heartbeatInterval time.Duration
}

// NewAgentServer creates a new AgentServer instance.
func NewAgentServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	notifier *pgnotify.Notifier,
	sources SourceBucket,
	provider secretkeys.Provider,
	heartbeatInterval time.Duration,
	config AgentConfig,
) *AgentServer {
	return &AgentServer{
		db:                db,
		queries:           queries,
		notifier:          notifier,
		sources:           sources,
		provider:          provider,
		config:            config,
		clusters:          NewClusterAuthenticator(queries, config.AssertionMaxLifetime),
		heartbeatInterval: heartbeatInterval,
	}
}

func agentAuthError(err error) error {
	if errors.Is(err, ErrInvalidAgentToken) {
		return connect.NewError(connect.CodeUnauthenticated, publicUnauthorized).WithCause(err)
	}
	return connect.NewError(connect.CodeUnavailable, publicRequestFailed).WithCause(err)
}

// How an agent proved it is the cluster's, recorded as FieldFlow on cluster.registered.
const (
	registerFlowJoinToken = "join_token"
	registerFlowAssertion = "cluster_assertion"
)

type registeredCluster struct {
	id     uuid.UUID
	name   string
	region string
}

// Register announces an agent to the control plane.
func (s *AgentServer) Register(
	ctx context.Context,
	req *agentv1.RegisterRequest,
) (*agentv1.RegisterResponse, error) {
	var enrolled *genDb.GetEnrolledClusterRow
	if req.GetEnrollment() == nil {
		info, _ := connect.CallInfoForServerContext(ctx)
		header := info.RequestHeader().Get("Authorization")
		var row genDb.GetEnrolledClusterRow
		var authErr error
		if req.GetRecoverClusterId() {
			row, authErr = s.clusters.AuthenticateKey(ctx, header, req.GetClusterKey())
		} else {
			row, authErr = s.clusters.Authenticate(ctx, header)
		}
		if authErr != nil {
			return nil, agentAuthError(authErr)
		}
		enrolled = &row
	}
	if validationErr := protovalidate.Validate(req); validationErr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errInvalidRegisterRequest.Error()).
			WithCause(validationErr)
	}
	key, parseErr := uuid.Parse(req.GetClusterKey())
	if parseErr != nil || key == uuid.Nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, errInvalidClusterKey)
	}
	var cluster registeredCluster
	err := withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		var authErr error
		if enrolled != nil {
			cluster, authErr = registeredAs(*enrolled, key)
		} else {
			cluster, authErr = enroll(ctx, qtx, key, req.GetEnrollment())
		}
		if authErr != nil {
			return authErr
		}
		if req.GetRegion() != "" && req.GetRegion() != cluster.region {
			return rpcerr.New(connect.CodeFailedPrecondition, fmt.Errorf(
				"%w: the chart names %s, the cluster is in %s", errRegionMismatch, req.GetRegion(), cluster.region,
			))
		}
		agentVersion := req.GetAgentVersion()
		if updateErr := qtx.UpdateClusterAgentInfo(ctx, genDb.UpdateClusterAgentInfoParams{
			ID:                     cluster.id,
			AgentVersion:           &agentVersion,
			HasCapacity:            req.GetCapacity() != nil,
			Role:                   clusterRoleFromProto(req.GetRole()),
			Domains:                sortedReportedValues(req.GetDomains()),
			ObjectStore:            req.GetObjectStore(),
			ObjectStoreHostname:    req.GetObjectStoreHostname(),
			Volumes:                req.GetVolumes(),
			VolumeBackups:          req.GetVolumeBackups(),
			VolumeLargestFreeBytes: req.VolumeLargestFreeBytes,
			VolumeRoomUnread:       req.GetVolumeRoomUnread(),
			Platforms:              sortedReportedValues(req.GetCapacity().GetPlatforms()),
			GatewayAddresses:       sortedReportedValues(req.GetGatewayAddresses()),
			GatewayUnread:          req.GetGatewayUnread(),
		}); updateErr != nil {
			return fmt.Errorf("update cluster %s agent info: %w", cluster.id, updateErr)
		}
		// A join token has no ID or name of its own; the flow says which credential the agent used.
		flow := registerFlowAssertion
		if enrolled == nil {
			flow = registerFlowJoinToken
		}
		return audit.RecordSystem(ctx, qtx, audit.Action{
			Name:   audit.ClusterRegistered,
			Target: audit.Target{Type: events.SubjectCluster, ID: new(cluster.id), Name: cluster.name},
			Data:   map[string]any{events.FieldName: cluster.name, events.FieldFlow: flow},
		})
	})
	if err != nil {
		return nil, err
	}

	slog.InfoContext(ctx, "agent registered",
		"cluster_id", cluster.id,
		"cluster_name", cluster.name,
		"region", cluster.region,
		"enrolled", req.GetEnrollment() != nil,
		"agent_version", req.GetAgentVersion(),
		"role", req.GetRole(),
		"domains", req.GetDomains(),
		"object_store", req.GetObjectStore(),
		"object_store_hostname", req.GetObjectStoreHostname(),
		"volumes", req.GetVolumes(),
		"gateway_addresses", req.GetGatewayAddresses(),
	)

	heartbeatInterval := durationpb.New(s.heartbeatInterval)
	return &agentv1.RegisterResponse{
		ClusterId:         cluster.id.String(),
		HeartbeatInterval: heartbeatInterval,
	}, nil
}

func enroll(
	ctx context.Context,
	qtx *genDb.Queries,
	key uuid.UUID,
	enrollment *agentv1.Enrollment,
) (registeredCluster, error) {
	tokenHash := bearer.Hash(enrollment.GetJoinToken())
	row, err := qtx.EnrollCluster(ctx, genDb.EnrollClusterParams{
		PublicKey:     enrollment.GetPublicKey(),
		ClusterKey:    &key,
		JoinTokenHash: &tokenHash,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return registeredCluster{}, rpcerr.New(connect.CodeUnauthenticated, errEnrollmentRejected)
	}
	if isUniqueViolation(err, pgClusterKeyUnique) {
		return registeredCluster{}, rpcerr.New(connect.CodeFailedPrecondition, errClusterKeyEnrolled)
	}
	if err != nil {
		return registeredCluster{}, fmt.Errorf("enroll cluster: %w", err)
	}
	if err := qtx.DeleteClusterRegistryCredentials(ctx, row.ID); err != nil {
		return registeredCluster{}, fmt.Errorf("delete registry credentials of the previous enrollment: %w", err)
	}
	if err := notifyCluster(ctx, qtx, row.ID); err != nil {
		return registeredCluster{}, err
	}
	return registeredCluster{id: row.ID, name: row.Name, region: row.Region}, nil
}

func registeredAs(row genDb.GetEnrolledClusterRow, key uuid.UUID) (registeredCluster, error) {
	if row.ClusterKey == nil || *row.ClusterKey != key {
		return registeredCluster{}, rpcerr.New(connect.CodeFailedPrecondition, errClusterKeyMismatch)
	}
	return registeredCluster{id: row.ID, name: row.Name, region: row.Region}, nil
}

// recordHeartbeat records that the cluster is alive and how healthy it is. A change of health records
// cluster.health_changed. A heartbeat that ends a silence records cluster.recovered, after the cluster.silent
// the sweeper has not recorded yet when the gap since the previous heartbeat exceeded the silence threshold.
// All of it happens in the heartbeat's transaction. A heartbeat from a superseded stream records nothing.
func (s *AgentServer) recordHeartbeat(
	ctx context.Context,
	clusterID uuid.UUID,
	generation int64,
	heartbeat *agentv1.Heartbeat,
) {
	status := healthStatusFromProto(heartbeat.GetHealth())
	err := withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		cluster, err := qtx.CreateClusterHeartbeat(ctx, genDb.CreateClusterHeartbeatParams{
			ID: clusterID, Generation: generation, HealthStatus: status,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		report := heartbeat.GetCapacity()
		nodes, err := reportedNodes(report)
		if err != nil {
			return err
		}
		pools, placed, err := reportedVolumePools(heartbeat.GetVolumePools())
		if err != nil {
			return err
		}
		if err = qtx.RecordClusterCapacity(ctx, genDb.RecordClusterCapacityParams{
			ID:                clusterID,
			HasCapacity:       report != nil,
			CpuAllocatable:    report.GetCpuMillicoresTotal(),
			CpuRequested:      report.GetCpuMillicoresRequested(),
			MemoryAllocatable: report.GetMemoryBytesTotal(),
			MemoryRequested:   report.GetMemoryBytesRequested(),
			PodsAllocatable:   report.GetPodsTotal(),
			PodsAssigned:      report.GetPodsAssigned(),
			PodsRunning:       report.GetPodsRunning(),
			Nodes:             nodes,
			HealthMessage:     heartbeat.GetHealth().GetMessage(),
			VolumeRoomUnread:  heartbeat.GetVolumeRoomUnread(),
			VolumePools:       pools,
			VolumePlacedBytes: placed,
		}); err != nil {
			return err
		}
		if cluster.Created {
			return nil
		}
		previous, err := qtx.LockClusterHeartbeat(ctx, clusterID)
		if err != nil {
			return err
		}
		at, err := qtx.RecordClusterHeartbeat(ctx, genDb.RecordClusterHeartbeatParams{
			ID: clusterID, HealthStatus: status,
		})
		if err != nil {
			return err
		}
		event := func(eventType string, data map[string]any) error {
			data[events.FieldName], data[events.FieldRegion] = cluster.Name, cluster.Region
			return events.Observe(ctx, qtx, events.Observation{
				Type:        eventType,
				Producer:    &events.Producer{Type: genDb.ProducerTypeAgent, ID: new(clusterID)},
				SubjectType: events.SubjectCluster,
				SubjectID:   new(clusterID),
				Data:        data,
			})
		}
		silentSince := previous.SilentSince
		// A row without a silence holds a last heartbeat.
		missedSilence := silentSince == nil && cluster.IsActive &&
			at.Sub(*previous.LastHeartbeat) > ClusterSilentAfter(s.heartbeatInterval)
		if missedSilence {
			silentSince = previous.LastHeartbeat
			if err = event(events.ClusterSilent, map[string]any{}); err != nil {
				return err
			}
		}
		if silentSince != nil {
			silent := int64(at.Sub(*silentSince) / time.Second)
			if err = event(events.ClusterRecovered, map[string]any{events.FieldSilentSeconds: silent}); err != nil {
				return err
			}
		}
		if previous.HealthStatus == nil || *previous.HealthStatus == status {
			return nil
		}
		return event(events.ClusterHealthChanged, map[string]any{
			events.FieldOld: *previous.HealthStatus,
			events.FieldNew: status,
		})
	})
	if err != nil {
		slog.ErrorContext(ctx, "failed to record heartbeat", "error", err, "cluster_id", clusterID)
	}
}

// recordClusterReport stores what the heartbeat says the cluster runs; a change waits for writes that checked it.
func (s *AgentServer) recordClusterReport(
	ctx context.Context,
	clusterID uuid.UUID,
	generation int64,
	heartbeat *agentv1.Heartbeat,
) {
	err := s.queries.UpdateClusterReport(ctx, genDb.UpdateClusterReportParams{
		ID:                     clusterID,
		Generation:             generation,
		HasCapacity:            heartbeat.GetCapacity() != nil,
		Role:                   clusterRoleFromProto(heartbeat.GetRole()),
		Domains:                sortedReportedValues(heartbeat.GetDomains()),
		ObjectStore:            heartbeat.GetObjectStore(),
		ObjectStoreHostname:    heartbeat.GetObjectStoreHostname(),
		Volumes:                heartbeat.GetVolumes(),
		VolumeBackups:          heartbeat.GetVolumeBackups(),
		VolumeLargestFreeBytes: heartbeat.VolumeLargestFreeBytes,
		VolumeRoomUnread:       heartbeat.GetVolumeRoomUnread(),
		GatewayAddresses:       sortedReportedValues(heartbeat.GetGatewayAddresses()),
		GatewayUnread:          heartbeat.GetGatewayUnread(),
		Platforms:              sortedReportedValues(heartbeat.GetCapacity().GetPlatforms()),
	})
	if err != nil {
		slog.ErrorContext(ctx, "failed to update the cluster's report", "error", err, "cluster_id", clusterID)
	}
}

func sortedReportedValues(domains []string) []string {
	reported := append([]string{}, domains...)
	slices.Sort(reported)
	return slices.Compact(reported)
}

const (
	clusterHealthHealthy   = "healthy"
	clusterHealthDegraded  = "degraded"
	clusterHealthUnhealthy = "unhealthy"
)

// healthStatusFromProto converts agent health to a status string.
func healthStatusFromProto(h *agentv1.AgentHealth) string {
	if h == nil {
		return clusterHealthDegraded
	}
	if h.GetKubernetesHealthy() && h.GetControllerHealthy() {
		return clusterHealthHealthy
	}
	if !h.GetKubernetesHealthy() && !h.GetControllerHealthy() {
		return clusterHealthUnhealthy
	}
	return clusterHealthDegraded
}

// reportedNodes is the stored form of the free room the report lists for each node.
func reportedNodes(report *agentv1.AgentCapacity) ([]byte, error) {
	nodes := make([]capacity.Node, 0, len(report.GetNodes()))
	for _, node := range report.GetNodes() {
		nodes = append(nodes, capacity.Node{
			Name: node.GetName(), Platform: node.GetPlatform(), CPU: node.GetCpuMillicoresFree(),
			Memory: node.GetMemoryBytesFree(), Pods: int64(node.GetPodsFree()),
			ReadySince: node.GetReadySince().AsTime(),
		})
	}
	data, err := json.Marshal(nodes)
	if err != nil {
		return nil, fmt.Errorf("encode node capacity: %w", err)
	}
	return data, nil
}

// reportedVolumePools is the stored form of the cluster's pools and of the size of Loco's volumes that have a
// disk, both nil for a cluster that reports no pools.
func reportedVolumePools(report *agentv1.VolumePools) ([]byte, *int64, error) {
	if report == nil {
		return nil, nil, nil
	}
	pools := make([]capacity.VolumePool, 0, len(report.GetPools()))
	for _, pool := range report.GetPools() {
		pools = append(pools, capacity.VolumePool{
			Server: pool.GetServer(), Name: pool.GetName(), Size: pool.GetSizeBytes(),
			Promised: pool.GetPromisedBytes(), Used: pool.GetUsedBytes(), Room: pool.GetRoomBytes(),
			Reserve: pool.GetReserveBytes(),
		})
	}
	data, err := json.Marshal(pools)
	if err != nil {
		return nil, nil, fmt.Errorf("encode volume pools: %w", err)
	}
	return data, new(report.GetPlacedBytes()), nil
}
