package service

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	clusterAttentionLimit = 50
	// clusterRecordLimit caps the events and audit records the operations page lists.
	clusterRecordLimit = 20
)

func (s *ClusterAdminServer) GetClusterOperations(
	ctx context.Context,
	req *clusterv1.GetClusterOperationsRequest,
) (*clusterv1.GetClusterOperationsResponse, error) {
	if err := authorizeSystem(ctx, s.authz, actions.ListClusters); err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.GetClusterId())
	if err != nil {
		return nil, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	if _, err = s.queries.GetClusterByID(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return nil, rpcerr.New(connect.CodeNotFound, ErrClusterNotFound)
	} else if err != nil {
		return nil, fmt.Errorf("read cluster: %w", err)
	}
	rows, err := s.queries.ListClusterAttention(
		ctx,
		genDb.ListClusterAttentionParams{ClusterID: id, RowLimit: clusterAttentionLimit + 1},
	)
	if err != nil {
		return nil, fmt.Errorf("list cluster work needing attention: %w", err)
	}
	out := &clusterv1.GetClusterOperationsResponse{HasMoreWorkloads: len(rows) > clusterAttentionLimit}
	if out.GetHasMoreWorkloads() {
		rows = rows[:clusterAttentionLimit]
	}
	for _, row := range rows {
		environment := row.EnvironmentID.String()
		if row.EnvironmentID == uuid.Nil {
			environment = ""
		}
		message, detail := row.Message, ""
		if row.ProblemReason != "" {
			message, detail = problemSentence(&agentv1.ProblemReport{Reason: row.ProblemReason}), row.Message
		}
		facts, factsErr := decodeProblemFacts(row.ProblemFacts)
		if factsErr != nil {
			return nil, fmt.Errorf("decode problem facts of %s: %w", row.ID, factsErr)
		}
		out.Workloads = append(out.Workloads, &clusterv1.ClusterWorkloadAttention{
			Id:              row.ID.String(),
			Kind:            row.Kind,
			ResourceId:      row.ResourceID.String(),
			ResourceName:    row.ResourceName,
			OrgId:           row.OrgID.String(),
			WorkspaceId:     row.WorkspaceID.String(),
			EnvironmentId:   environment,
			EnvironmentSlug: row.EnvironmentSlug,
			Status:          row.Status,
			Message:         message,
			UpdatedAt: timestamppb.New(
				row.UpdatedAt,
			),
			Detail:          detail,
			Facts:           facts,
			UnservedDomains: row.UnservedDomains,
		})
	}
	entries, err := s.queries.ListClusterEvents(
		ctx,
		genDb.ListClusterEventsParams{ClusterID: &id, RowLimit: clusterRecordLimit},
	)
	if err != nil {
		return nil, fmt.Errorf("list cluster events: %w", err)
	}
	for _, row := range entries {
		entry := eventToProto(row.Event)
		entry.Title, entry.Severity = events.Title(row.Event.Type, row.Region), row.Severity
		out.Events = append(out.Events, entry)
	}
	// The cluster's audit records belong to the installation audit, which only its admins read.
	if denied := authorizeSystem(ctx, s.authz, actions.ListInstallationAudit); denied != nil {
		if accessDenied(denied) {
			return out, nil
		}
		return nil, denied
	}
	records, err := s.queries.ListClusterAuditRecords(ctx, genDb.ListClusterAuditRecordsParams{
		ClusterID: &id, RowLimit: clusterRecordLimit,
	})
	if err != nil {
		return nil, fmt.Errorf("list cluster audit records: %w", err)
	}
	for _, record := range records {
		out.Records = append(out.Records, auditRecordProto(audit.Entry(record)))
	}
	return out, nil
}

// decodeProblemFacts reads the facts a stored problem carries; nil when it has none.
func decodeProblemFacts(stored []byte) (*deploymentv1.ProblemFacts, error) {
	facts := &deploymentv1.ProblemFacts{}
	if err := protojson.Unmarshal(stored, facts); err != nil {
		return nil, err
	}
	if proto.Size(facts) == 0 {
		return nil, nil //nolint:nilnil // no facts is not an error
	}
	return facts, nil
}
