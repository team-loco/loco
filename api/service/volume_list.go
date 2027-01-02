package service

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

var errVolumesToken = errors.New("the page token is of another order")

// volumePosition is a volume's place in an order; a page token is that of the page's last volume.
type volumePosition struct {
	Order      resourcev1.VolumeOrder `json:"o"`
	Descending bool                   `json:"d"`
	// Missing is set for a volume without the value the order reads.
	Missing bool      `json:"m,omitempty"`
	Number  float64   `json:"k,omitempty"`
	Text    string    `json:"t,omitempty"`
	Name    string    `json:"n"`
	ID      uuid.UUID `json:"id"`
}

type orderedVolume struct {
	position volumePosition
	volume   *resourcev1.ListedVolume
}

// ListVolumes lists the volumes of one environment that the caller can read, sorted and paged. The order can read
// the last measurement, which the database does not hold, so every volume is read and sorted for each page.
func (s *ResourceServer) ListVolumes(
	ctx context.Context,
	req *resourcev1.ListVolumesRequest,
) (*resourcev1.ListVolumesResponse, error) {
	order, descending := req.GetOrderBy(), req.GetDescending()
	if order == resourcev1.VolumeOrder_VOLUME_ORDER_UNSPECIFIED {
		order, descending = resourcev1.VolumeOrder_VOLUME_ORDER_USAGE, true
	}
	after, err := decodeVolumePosition(req.GetPageToken(), order, descending)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(err)
	}
	volumes, err := s.environmentVolumes(ctx, uuid.MustParse(req.GetEnvironmentId()))
	if err != nil {
		return nil, err
	}
	ordered := make([]orderedVolume, 0, len(volumes))
	for _, volume := range volumes {
		ordered = append(ordered, orderedVolume{position: positionOf(volume, order, descending), volume: volume})
	}
	slices.SortFunc(ordered, func(a, b orderedVolume) int { return compareVolumes(a.position, b.position) })
	if after != nil {
		start, found := slices.BinarySearchFunc(ordered, *after, func(v orderedVolume, p volumePosition) int {
			return compareVolumes(v.position, p)
		})
		if found {
			start++
		}
		ordered = ordered[start:]
	}
	response := &resourcev1.ListVolumesResponse{}
	if pageSize := int(normalizePageSize(req.GetPageSize())); len(ordered) > pageSize {
		ordered = ordered[:pageSize]
		last, encodeErr := json.Marshal(ordered[pageSize-1].position)
		if encodeErr != nil {
			return nil, fmt.Errorf("encode volumes page token: %w", encodeErr)
		}
		response.NextPageToken = base64.RawURLEncoding.EncodeToString(last)
	}
	for _, v := range ordered {
		response.Volumes = append(response.Volumes, v.volume)
	}
	return response, nil
}

// environmentVolumes returns the readable volumes of the environment with their holder and last measurement.
func (s *ResourceServer) environmentVolumes(
	ctx context.Context,
	environmentID uuid.UUID,
) ([]*resourcev1.ListedVolume, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	systemRead, err := s.systemReadsEnvironment(ctx, p, environmentID)
	if err != nil {
		return nil, err
	}
	readable := s.authz.ReadableEntities(p.Scopes)
	rows, err := s.queries.ListReadableEnvironmentVolumes(ctx, genDb.ListReadableEnvironmentVolumesParams{
		EnvironmentID:   environmentID,
		SystemRead:      systemRead,
		OrganizationIds: readable.Organizations,
		WorkspaceIds:    readable.Workspaces,
		ResourceIds:     readable.Resources,
	})
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		ids, names = append(ids, row.ID), append(names, row.ID.String())
	}
	users, err := volumeUsers(ctx, s.queries, ids)
	if err != nil {
		return nil, err
	}
	// An environment belongs to one workspace, so every volume in it does.
	usage, err := s.lastVolumeUsage(ctx, rows[0].WorkspaceID, environmentID, names)
	if err != nil {
		return nil, err
	}
	measured := make(map[string]*resourcev1.VolumeUsage, len(usage))
	for _, volume := range usage {
		measured[volume.GetResourceId()] = volume
	}
	volumes := make([]*resourcev1.ListedVolume, 0, len(rows))
	for _, row := range rows {
		volume := &resourcev1.ListedVolume{
			ResourceId: row.ID.String(),
			Name:       row.Name,
			SizeGib:    row.SizeGib,
			UsedBy:     users[resourceEnvironmentKey{row.ID, environmentID}],
			Usage:      measured[row.ID.String()],
		}
		if row.VolumeDeleteAfter != nil {
			volume.DeleteAfter = timestamppb.New(*row.VolumeDeleteAfter)
		}
		volumes = append(volumes, volume)
	}
	return volumes, nil
}

func positionOf(volume *resourcev1.ListedVolume, order resourcev1.VolumeOrder, descending bool) volumePosition {
	position := volumePosition{
		Order: order, Descending: descending,
		Name: strings.ToLower(volume.GetName()), ID: uuid.MustParse(volume.GetResourceId()),
	}
	usage := volume.GetUsage()
	switch order {
	case resourcev1.VolumeOrder_VOLUME_ORDER_NAME:
		position.Text = position.Name
	case resourcev1.VolumeOrder_VOLUME_ORDER_ATTACHED_TO:
		position.Text = strings.ToLower(volume.GetUsedBy().GetResourceName())
		position.Missing = volume.GetUsedBy() == nil
	case resourcev1.VolumeOrder_VOLUME_ORDER_USED:
		position.Number = float64(usage.GetUsedBytes())
		position.Missing = usage == nil
	case resourcev1.VolumeOrder_VOLUME_ORDER_SIZE:
		position.Number = float64(volume.GetSizeGib())
	case resourcev1.VolumeOrder_VOLUME_ORDER_USAGE:
		if usage.GetCapacityBytes() > 0 {
			position.Number = float64(usage.GetUsedBytes()) / float64(usage.GetCapacityBytes())
		}
		position.Missing = usage == nil
	case resourcev1.VolumeOrder_VOLUME_ORDER_UNSPECIFIED:
	}
	return position
}

// compareVolumes orders two positions of one order: by its value, then by name and ID, with the volumes that
// have no value last in both directions.
func compareVolumes(a, b volumePosition) int {
	if a.Missing != b.Missing {
		if a.Missing {
			return 1
		}
		return -1
	}
	value := cmp.Or(cmp.Compare(a.Number, b.Number), cmp.Compare(a.Text, b.Text))
	if a.Descending {
		value = -value
	}
	return cmp.Or(value, cmp.Compare(a.Name, b.Name), slices.Compare(a.ID[:], b.ID[:]))
}

// decodeVolumePosition returns where the page named by token starts, nil for the first page.
func decodeVolumePosition(
	token string,
	order resourcev1.VolumeOrder,
	descending bool,
) (*volumePosition, error) {
	if token == "" {
		return nil, nil //nolint:nilnil // The first page has no position.
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, fmt.Errorf("decode volumes page token: %w", err)
	}
	var position volumePosition
	if err = json.Unmarshal(raw, &position); err != nil {
		return nil, fmt.Errorf("decode volumes page token: %w", err)
	}
	if position.Order != order || position.Descending != descending {
		return nil, errVolumesToken
	}
	return &position, nil
}
