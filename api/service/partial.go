package service

import (
	"context"
	"fmt"

	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var errPartialUnchanged = rpcerr.NewCoded(connect.CodeFailedPrecondition, "resource already belongs to this partial")

// TransferPartial moves a resource to another partial.
func (s *ResourceServer) TransferPartial(
	ctx context.Context,
	req *resourcev1.TransferPartialRequest,
) (*resourcev1.TransferPartialResponse, error) {
	resourceID, err := parseID("resource_id", req.GetResourceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.TransferPartial, resourceID); err != nil {
		return nil, err
	}

	partial := req.GetPartial()

	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if lockErr := lockResourceEnvironments(ctx, qtx, resourceID); lockErr != nil {
			return lockErr
		}
		if lockErr := lockResource(ctx, qtx, resourceID); lockErr != nil {
			return lockErr
		}
		res, getErr := qtx.GetResourceByID(ctx, resourceID)
		if getErr != nil {
			return fmt.Errorf("get resource: %w", getErr)
		}
		if res.Type == genDb.ResourceTypeVolume {
			return errVolumePartial
		}
		if volumeErr := checkTakeover(ctx, qtx, resourceID); volumeErr != nil {
			return volumeErr
		}
		previous := derefString(res.Partial)
		if previous == partial {
			return errPartialUnchanged
		}
		if setErr := qtx.SetResourcePartial(ctx, genDb.SetResourcePartialParams{
			ID:      resourceID,
			Partial: &partial,
		}); setErr != nil {
			return fmt.Errorf("set resource partial: %w", setErr)
		}
		if bumpErr := bumpResourceEnvironmentRevisions(ctx, qtx, resourceID); bumpErr != nil {
			return bumpErr
		}
		return recordPartialTransfer(ctx, qtx, res, partial, previous)
	})
	if err != nil {
		return nil, err
	}

	return &resourcev1.TransferPartialResponse{}, nil
}

// recordPartialTransfer records the transfer of the resource to the partial and its
// resource.partial_transferred event.
func recordPartialTransfer(ctx context.Context, qtx *genDb.Queries, res genDb.Resource, partial, from string) error {
	data := map[string]any{events.FieldPartial: partial, events.FieldFrom: from}
	if err := audit.Record(ctx, qtx, audit.Action{
		Name:        audit.ResourceTransferred,
		WorkspaceID: new(res.WorkspaceID),
		Target:      audit.Target{Type: events.SubjectResource, ID: new(res.ID), Name: res.Name},
		Changes:     map[string]audit.Change{events.FieldPartial: {Before: from, After: partial}},
		Data:        data,
	}); err != nil {
		return err
	}
	return events.Observe(ctx, qtx, events.Observation{
		Type:        events.ResourcePartial,
		WorkspaceID: new(res.WorkspaceID),
		SubjectType: events.SubjectResource,
		SubjectID:   new(res.ID),
		Data:        data,
	})
}
