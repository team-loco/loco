package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
)

// ListServiceMapBoxes lists what is saved about the boxes of an environment's service map.
func (s *EnvironmentServer) ListServiceMapBoxes(
	ctx context.Context,
	req *environmentv1.ListServiceMapBoxesRequest,
) (*environmentv1.ListServiceMapBoxesResponse, error) {
	envID := uuid.MustParse(req.GetEnvironmentId())
	env, err := s.queries.GetEnvironmentByID(ctx, envID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrEnvironmentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get environment %s: %w", envID, err)
	}
	readable, err := readableWorkspaceResources(ctx, s.authz, s.queries, env.WorkspaceID)
	if errors.Is(err, authz.ErrElevationRequired) {
		return nil, err
	}
	if connect.CodeOf(err) == connect.CodePermissionDenied {
		return nil, connect.NewError(connect.CodeNotFound, ErrEnvironmentNotFound.Error()).WithCause(err)
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.queries.ListServiceMapBoxes(ctx, genDb.ListServiceMapBoxesParams{
		EnvironmentID: envID, ResourceIds: readable,
	})
	if err != nil {
		return nil, fmt.Errorf("list service map boxes: %w", err)
	}
	boxes := make([]*environmentv1.ServiceMapBox, len(rows))
	for i, row := range rows {
		boxes[i] = &environmentv1.ServiceMapBox{ResourceId: row.ResourceID.String()}
		if row.X != nil && row.Y != nil {
			boxes[i].Position = &environmentv1.ServiceMapPosition{X: *row.X, Y: *row.Y}
		}
		if row.Icon != nil {
			name := serviceMapIconPrefix + strings.ToUpper(string(*row.Icon))
			boxes[i].Icon = environmentv1.ServiceMapIcon(environmentv1.ServiceMapIcon_value[name])
		}
	}
	res := &environmentv1.ListServiceMapBoxesResponse{Boxes: boxes}
	internet, err := s.queries.GetServiceMapInternet(ctx, envID)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get the Internet's place on the service map: %w", err)
	}
	res.Internet = &environmentv1.ServiceMapPosition{X: internet.X, Y: internet.Y}
	return res, nil
}

// SaveServiceMapBoxes stores the changed boxes of an environment's service map, all of them or none.
func (s *EnvironmentServer) SaveServiceMapBoxes(
	ctx context.Context,
	req *environmentv1.SaveServiceMapBoxesRequest,
) (*environmentv1.SaveServiceMapBoxesResponse, error) {
	envID := uuid.MustParse(req.GetEnvironmentId())
	env, err := visibleEnvironment(ctx, s.queries, s.authz, envID, actions.ArrangeServiceMap)
	if err != nil {
		return nil, err
	}
	readable, err := readableWorkspaceResources(ctx, s.authz, s.queries, env.WorkspaceID)
	if err != nil {
		return nil, err
	}
	params := genDb.SaveServiceMapBoxesParams{
		EnvironmentID: envID, WorkspaceID: env.WorkspaceID, ReadableIds: readable, UnplacedIds: []uuid.UUID{},
	}
	for _, id := range req.GetUnplacedIds() {
		params.UnplacedIds = append(params.UnplacedIds, uuid.MustParse(id))
	}
	for _, box := range req.GetBoxes() {
		params.ResourceIds = append(params.ResourceIds, uuid.MustParse(box.GetResourceId()))
		params.Placed = append(params.Placed, box.GetPosition() != nil)
		params.Xs = append(params.Xs, box.GetPosition().GetX())
		params.Ys = append(params.Ys, box.GetPosition().GetY())
		params.Icons = append(params.Icons, storedServiceMapIcon(box.GetIcon()))
	}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		saved, saveErr := qtx.SaveServiceMapBoxes(ctx, params)
		switch pgForeignKeyConstraint(saveErr) {
		case "service_map_boxes_environment_id_fkey":
			return ErrEnvironmentNotFound
		case "service_map_boxes_resource_id_fkey":
			return ErrResourceNotFound
		}
		if saveErr != nil {
			return fmt.Errorf("save service map boxes: %w", saveErr)
		}
		// The statement skips a resource that is missing, in another workspace or hidden from the caller.
		if saved != int64(len(req.GetBoxes())) {
			return ErrResourceNotFound
		}
		if req.GetInternet() == nil {
			return nil
		}
		saveErr = qtx.SaveServiceMapInternet(ctx, genDb.SaveServiceMapInternetParams{
			EnvironmentID: envID, X: req.GetInternet().GetX(), Y: req.GetInternet().GetY(),
			Unplaced: req.GetInternetUnplaced(),
		})
		if pgForeignKeyConstraint(saveErr) != "" {
			return ErrEnvironmentNotFound
		}
		if saveErr != nil {
			return fmt.Errorf("save the Internet's place on the service map: %w", saveErr)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &environmentv1.SaveServiceMapBoxesResponse{}, nil
}

// ClearServiceMapPositions returns every box of an environment's service map to its automatic place.
func (s *EnvironmentServer) ClearServiceMapPositions(
	ctx context.Context,
	req *environmentv1.ClearServiceMapPositionsRequest,
) (*environmentv1.ClearServiceMapPositionsResponse, error) {
	envID := uuid.MustParse(req.GetEnvironmentId())
	if _, err := visibleEnvironment(ctx, s.queries, s.authz, envID, actions.ArrangeServiceMap); err != nil {
		return nil, err
	}
	if err := s.queries.ClearServiceMapPositions(ctx, envID); err != nil {
		return nil, fmt.Errorf("clear service map positions: %w", err)
	}
	return &environmentv1.ClearServiceMapPositionsResponse{}, nil
}

// serviceMapIconPrefix is what an icon's name in environment.proto has before its name in the
// service_map_icon type.
const serviceMapIconPrefix = "SERVICE_MAP_ICON_"

// storedServiceMapIcon is empty for an unspecified icon.
func storedServiceMapIcon(icon environmentv1.ServiceMapIcon) string {
	if icon == environmentv1.ServiceMapIcon_SERVICE_MAP_ICON_UNSPECIFIED {
		return ""
	}
	return strings.ToLower(strings.TrimPrefix(icon.String(), serviceMapIconPrefix))
}
