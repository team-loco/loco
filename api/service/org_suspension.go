package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/internal/rpcerr"
)

const suspendedBuildMessage = "canceled: the organization was suspended"

var ErrOrgSuspended = rpcerr.NewCoded(
	connect.CodeFailedPrecondition,
	"the organization is suspended and cannot start workloads",
)

func (s *OrgServer) SuspendOrg(
	ctx context.Context,
	req *adminv1.SuspendOrgRequest,
) (*adminv1.SuspendOrgResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	if err = authorizeSystem(ctx, s.authz, actions.SuspendOrg); err != nil {
		return nil, err
	}
	var org genDb.Organization
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		current, lockErr := lockOrgForSuspension(ctx, qtx, orgID)
		if lockErr != nil {
			return lockErr
		}
		if current.SuspendedAt != nil {
			org = current
			return nil
		}
		if lockErr = lockOrgResources(ctx, qtx, orgID); lockErr != nil {
			return lockErr
		}
		suspended, suspendErr := qtx.SuspendOrg(ctx, genDb.SuspendOrgParams{ID: orgID, Reason: new(req.GetReason())})
		if suspendErr != nil {
			return fmt.Errorf("suspend organization: %w", suspendErr)
		}
		org = suspended
		placements, stopErr := qtx.SuspendOrgPlacements(ctx, orgID)
		if stopErr != nil {
			return fmt.Errorf("stop placements: %w", stopErr)
		}
		clusters := make([]uuid.UUID, 0, len(placements))
		for _, placement := range placements {
			clusters = append(clusters, placement.ClusterID)
		}
		suspendedBy := uuid.Must(uuid.NewV7())
		builds, cancelErr := qtx.CancelOrgActiveBuilds(ctx, genDb.CancelOrgActiveBuildsParams{
			Message:           suspendedBuildMessage,
			OrgID:             orgID,
			CanceledByAuditID: suspendedBy,
		})
		if cancelErr != nil {
			return fmt.Errorf("cancel builds: %w", cancelErr)
		}
		for _, build := range builds {
			if observeErr := FinishBuildDeployments(ctx, qtx, build.ID); observeErr != nil {
				return observeErr
			}
			if build.ClusterID != nil {
				clusters = append(clusters, *build.ClusterID)
			}
		}
		if notifyErr := notifyClusters(ctx, qtx, clusters); notifyErr != nil {
			return notifyErr
		}
		slog.InfoContext(ctx, "organization suspended",
			"org_id", orgID,
			"placements", len(placements),
			"builds", len(builds),
		)
		return audit.Record(ctx, qtx, audit.Action{
			ID:     suspendedBy,
			Name:   audit.OrgSuspended,
			OrgID:  new(orgID),
			Target: audit.Target{Type: events.SubjectOrg, ID: new(orgID)},
			Data:   map[string]any{events.FieldName: org.Name, events.FieldReason: req.GetReason()},
		})
	})
	if err != nil {
		return nil, err
	}
	return &adminv1.SuspendOrgResponse{Organization: orgToProto(org)}, nil
}

func (s *OrgServer) ResumeOrg(
	ctx context.Context,
	req *adminv1.ResumeOrgRequest,
) (*adminv1.ResumeOrgResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	if err = authorizeSystem(ctx, s.authz, actions.ResumeOrg); err != nil {
		return nil, err
	}
	var org genDb.Organization
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		current, lockErr := lockOrgForSuspension(ctx, qtx, orgID)
		if lockErr != nil {
			return lockErr
		}
		if current.SuspendedAt == nil {
			org = current
			return nil
		}
		if lockErr = lockOrgResources(ctx, qtx, orgID); lockErr != nil {
			return lockErr
		}
		resumed, resumeErr := qtx.ResumeOrg(ctx, orgID)
		if resumeErr != nil {
			return fmt.Errorf("resume organization: %w", resumeErr)
		}
		org = resumed
		placements, restoreErr := qtx.ResumeOrgPlacements(ctx, orgID)
		if restoreErr != nil {
			return fmt.Errorf("restore placements: %w", restoreErr)
		}
		clusters := make([]uuid.UUID, 0, len(placements))
		for _, placement := range placements {
			clusters = append(clusters, placement.ClusterID)
		}
		if notifyErr := notifyClusters(ctx, qtx, clusters); notifyErr != nil {
			return notifyErr
		}
		slog.InfoContext(ctx, "organization resumed", "org_id", orgID, "placements", len(placements))
		return audit.Record(ctx, qtx, audit.Action{
			Name:   audit.OrgResumed,
			OrgID:  new(orgID),
			Target: audit.Target{Type: events.SubjectOrg, ID: new(orgID)},
		})
	})
	if err != nil {
		return nil, err
	}
	return &adminv1.ResumeOrgResponse{Organization: orgToProto(org)}, nil
}

func lockOrgForSuspension(ctx context.Context, qtx *genDb.Queries, orgID uuid.UUID) (genDb.Organization, error) {
	org, err := qtx.LockOrgForSuspension(ctx, orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Organization{}, ErrOrgNotFound
	}
	if err != nil {
		return genDb.Organization{}, fmt.Errorf("lock organization: %w", err)
	}
	return org, nil
}

func notifyClusters(ctx context.Context, qtx *genDb.Queries, clusters []uuid.UUID) error {
	notified := make(map[uuid.UUID]struct{}, len(clusters))
	for _, clusterID := range clusters {
		if _, done := notified[clusterID]; done {
			continue
		}
		notified[clusterID] = struct{}{}
		if err := notifyCluster(ctx, qtx, clusterID); err != nil {
			return err
		}
	}
	return nil
}

func ensureOrganizationActive(ctx context.Context, qtx *genDb.Queries, resourceID uuid.UUID) error {
	reason, err := qtx.LockResourceOrganization(ctx, resourceID)
	return organizationActive(reason, err)
}

// checkOrganizationActive is ensureOrganizationActive for a resource the caller holds, which SuspendOrg waits on.
func checkOrganizationActive(ctx context.Context, qtx *genDb.Queries, resourceID uuid.UUID) error {
	reason, err := qtx.GetResourceOrganizationSuspension(ctx, resourceID)
	return organizationActive(reason, err)
}

func organizationActive(reason *string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrResourceNotFound
	}
	if err != nil {
		return fmt.Errorf("read organization: %w", err)
	}
	if reason != nil {
		return ErrOrgSuspended.Detail("%s", *reason)
	}
	return nil
}
