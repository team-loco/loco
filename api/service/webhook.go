package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/webhooksig"
	"github.com/team-loco/loco/api/webhooks"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	fieldWebhookName   = "name"
	fieldWebhookURL    = "url"
	fieldWebhookEvents = "eventTypes"
	fieldGracePeriod   = "gracePeriodSeconds"
)

var (
	ErrWebhookURL       = rpcerr.NewCoded(connect.CodeInvalidArgument, "use an https URL with a host name")
	ErrWebhookEventType = rpcerr.NewCoded(connect.CodeInvalidArgument, "unknown event type")
	ErrWebhookNotFound  = rpcerr.NewCoded(connect.CodeNotFound, "webhook not found in this scope")
	ErrDeliveryNotFound = rpcerr.NewCoded(connect.CodeNotFound, "delivery not found for this webhook")
	ErrDeliveryPending  = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the delivery is still pending; redeliver it once it succeeds or fails",
	)
)

type WebhookServer struct {
	db           *pgxpool.Pool
	queries      genDb.Querier
	authz        *authz.Authorizer
	provider     secretkeys.Provider
	allowPrivate bool
	counts       *configv1.CountLimits
}

func NewWebhookServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	provider secretkeys.Provider,
	allowPrivate bool,
	counts *configv1.CountLimits,
) *WebhookServer {
	return &WebhookServer{
		db:           db,
		queries:      queries,
		authz:        authz.New(queries),
		provider:     provider,
		allowPrivate: allowPrivate,
		counts:       counts,
	}
}

func (s *WebhookServer) validURL(raw string, installation bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	return u.Scheme == schemeHTTPS || ((s.allowPrivate || installation) && u.Scheme == schemeHTTP)
}

func webhookToProto(w genDb.Webhook) *webhookv1.Webhook {
	var previousExpires *timestamppb.Timestamp
	if w.PreviousSecretExpiresAt != nil && w.PreviousSecretExpiresAt.After(time.Now()) {
		previousExpires = timestamppb.New(*w.PreviousSecretExpiresAt)
	}
	return &webhookv1.Webhook{
		Id:                      w.ID.String(),
		Name:                    w.Name,
		Url:                     w.Url,
		EventTypes:              w.EventTypes,
		CreatedAt:               timestamppb.New(w.CreatedAt),
		PreviousSecretExpiresAt: previousExpires,
		Format:                  webhookFormats[webhooks.FormatFor(w.Url)],
	}
}

var webhookFormats = map[webhooks.Format]webhookv1.WebhookFormat{
	webhooks.FormatGeneric: webhookv1.WebhookFormat_WEBHOOK_FORMAT_GENERIC,
	webhooks.FormatSlack:   webhookv1.WebhookFormat_WEBHOOK_FORMAT_SLACK,
	webhooks.FormatDiscord: webhookv1.WebhookFormat_WEBHOOK_FORMAT_DISCORD,
}

func (s *WebhookServer) CreateWebhook(
	ctx context.Context,
	req *webhookv1.CreateWebhookRequest,
) (*webhookv1.CreateWebhookResponse, error) {
	owner, err := s.webhookOwner(ctx, req.GetWorkspaceId(), req.GetInstallation())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if !s.validURL(req.GetUrl(), req.GetInstallation()) {
		return nil, ErrWebhookURL
	}
	secret := webhooksig.NewSecret()
	id := uuid.Must(uuid.NewV7())
	key, sealed, err := webhooks.SealSecretWithNewKey(ctx, s.provider, id, secret)
	if err != nil {
		return nil, keyProviderUnavailable(err)
	}
	var createdBy *uuid.UUID
	if p.Entity.Type == genDb.EntityTypeUser {
		createdBy = new(p.Entity.ID)
	}
	types := req.GetEventTypes()
	if !knownRecordTypes(types) {
		return nil, ErrWebhookEventType
	}
	if types == nil {
		types = []string{}
	}
	var row genDb.Webhook
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if owner.workspaceID != nil {
			if limitErr := checkWorkspaceLimit(
				ctx,
				qtx,
				s.counts,
				limits.WebhooksPerWorkspace,
				*owner.workspaceID,
				qtx.CountWorkspaceWebhooks,
			); limitErr != nil {
				return limitErr
			}
		}
		created, createErr := qtx.CreateWebhook(ctx, genDb.CreateWebhookParams{
			ID:          id,
			WorkspaceID: owner.workspaceID, Kind: owner.kind,
			Name:       req.GetName(),
			Url:        req.GetUrl(),
			Provider:   key.Provider,
			KekID:      key.KeyID,
			WrappedDek: key.Bytes,
			Secret:     sealed,
			EventTypes: types,
			CreatedBy:  createdBy,
		})
		if createErr != nil {
			return webhookWriteError("insert", createErr)
		}
		row = created
		return audit.Record(ctx, qtx, audit.Action{
			Name:        audit.WebhookCreated,
			WorkspaceID: owner.workspaceID,
			Target:      audit.Target{Type: events.SubjectWebhook, ID: new(row.ID), Name: row.Name},
			Data: map[string]any{
				fieldWebhookName: row.Name, fieldWebhookURL: row.Url, fieldWebhookEvents: row.EventTypes,
			},
		})
	})
	if err != nil {
		return nil, err
	}
	return &webhookv1.CreateWebhookResponse{Webhook: webhookToProto(row), Secret: secret}, nil
}

func (s *WebhookServer) ListWebhooks(
	ctx context.Context,
	req *webhookv1.ListWebhooksRequest,
) (*webhookv1.ListWebhooksResponse, error) {
	owner, err := s.webhookOwner(ctx, req.GetWorkspaceId(), req.GetInstallation())
	if err != nil {
		return nil, err
	}
	var rows []genDb.Webhook
	if owner.workspaceID == nil {
		rows, err = s.queries.ListInstallWebhooks(ctx)
	} else {
		rows, err = s.queries.ListWorkspaceWebhooks(ctx, *owner.workspaceID)
	}
	if err != nil {
		return nil, fmt.Errorf("list webhooks: %w", err)
	}
	out := make([]*webhookv1.Webhook, len(rows))
	for i, row := range rows {
		out[i] = webhookToProto(row)
	}
	return &webhookv1.ListWebhooksResponse{Webhooks: out}, nil
}

func (s *WebhookServer) UpdateWebhook(
	ctx context.Context,
	req *webhookv1.UpdateWebhookRequest,
) (*webhookv1.UpdateWebhookResponse, error) {
	owner, err := s.webhookOwner(ctx, req.GetWorkspaceId(), req.GetInstallation())
	if err != nil {
		return nil, err
	}
	if !s.validURL(req.GetUrl(), req.GetInstallation()) {
		return nil, ErrWebhookURL
	}
	types := req.GetEventTypes()
	if !knownRecordTypes(types) {
		return nil, ErrWebhookEventType
	}
	if types == nil {
		types = []string{}
	}
	var row genDb.Webhook
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		before, getErr := qtx.LockWebhook(ctx, genDb.LockWebhookParams{
			ID: uuid.MustParse(req.GetWebhookId()), WorkspaceID: owner.workspaceID, Kind: owner.kind,
		})
		if errors.Is(getErr, pgx.ErrNoRows) {
			return ErrWebhookNotFound
		}
		if getErr != nil {
			return fmt.Errorf("get webhook: %w", getErr)
		}
		updated, updateErr := qtx.UpdateWebhook(ctx, genDb.UpdateWebhookParams{
			ID:          uuid.MustParse(req.GetWebhookId()),
			WorkspaceID: owner.workspaceID, Kind: owner.kind,
			Name:       req.GetName(),
			Url:        req.GetUrl(),
			EventTypes: types,
		})
		if errors.Is(updateErr, pgx.ErrNoRows) {
			return ErrWebhookNotFound
		}
		if updateErr != nil {
			return webhookWriteError("update", updateErr)
		}
		row = updated
		return audit.Record(ctx, qtx, audit.Action{
			Name:        audit.WebhookUpdated,
			WorkspaceID: owner.workspaceID,
			Target:      audit.Target{Type: events.SubjectWebhook, ID: new(row.ID), Name: before.Name},
			Changes: audit.Diff(
				map[string]any{
					fieldWebhookName:   before.Name,
					fieldWebhookURL:    before.Url,
					fieldWebhookEvents: before.EventTypes,
				},
				map[string]any{
					fieldWebhookName:   row.Name,
					fieldWebhookURL:    row.Url,
					fieldWebhookEvents: row.EventTypes,
				},
			),
			Data: map[string]any{
				fieldWebhookName: row.Name, fieldWebhookURL: row.Url, fieldWebhookEvents: row.EventTypes,
			},
		})
	})
	if err != nil {
		return nil, err
	}
	return &webhookv1.UpdateWebhookResponse{Webhook: webhookToProto(row)}, nil
}

func (s *WebhookServer) RotateWebhookSecret(
	ctx context.Context,
	req *webhookv1.RotateWebhookSecretRequest,
) (*webhookv1.RotateWebhookSecretResponse, error) {
	owner, err := s.webhookOwner(ctx, req.GetWorkspaceId(), req.GetInstallation())
	if err != nil {
		return nil, err
	}
	current, err := s.loadWebhook(ctx, owner, req.GetWebhookId())
	if err != nil {
		return nil, err
	}
	secret := webhooksig.NewSecret()
	// A webhook keeps its data key for life, so sealing outside the update cannot race another rotation.
	key := secretkeys.WrappedKey{Provider: current.Provider, KeyID: current.KekID, Bytes: current.WrappedDek}
	sealed, err := webhooks.SealSecret(ctx, s.provider, current.ID, key, secret)
	if err != nil {
		return nil, keyProviderUnavailable(err)
	}
	var row genDb.Webhook
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		rotated, rotateErr := qtx.RotateWebhookSecret(ctx, genDb.RotateWebhookSecretParams{
			ID:          current.ID,
			WorkspaceID: owner.workspaceID, Kind: owner.kind,
			Secret:       sealed,
			GraceSeconds: req.GetGracePeriodSeconds(),
		})
		if errors.Is(rotateErr, pgx.ErrNoRows) {
			return ErrWebhookNotFound
		}
		if rotateErr != nil {
			return fmt.Errorf("rotate webhook secret: %w", rotateErr)
		}
		row = rotated
		return audit.Record(ctx, qtx, audit.Action{
			Name:        audit.WebhookSecretRotated,
			WorkspaceID: owner.workspaceID,
			Target:      audit.Target{Type: events.SubjectWebhook, ID: new(row.ID), Name: row.Name},
			Data:        map[string]any{fieldGracePeriod: req.GetGracePeriodSeconds()},
		})
	})
	if err != nil {
		return nil, err
	}
	return &webhookv1.RotateWebhookSecretResponse{Webhook: webhookToProto(row), Secret: secret}, nil
}

func (s *WebhookServer) loadWebhook(
	ctx context.Context,
	owner webhookOwner,
	webhookID string,
) (genDb.Webhook, error) {
	row, err := s.queries.GetWebhook(ctx, genDb.GetWebhookParams{
		ID:          uuid.MustParse(webhookID),
		WorkspaceID: owner.workspaceID, Kind: owner.kind,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrWebhookNotFound
	}
	if err != nil {
		return row, fmt.Errorf("get webhook: %w", err)
	}
	return row, nil
}

func (s *WebhookServer) DeleteWebhook(
	ctx context.Context,
	req *webhookv1.DeleteWebhookRequest,
) (*webhookv1.DeleteWebhookResponse, error) {
	owner, err := s.webhookOwner(ctx, req.GetWorkspaceId(), req.GetInstallation())
	if err != nil {
		return nil, err
	}
	row, err := s.loadWebhook(ctx, owner, req.GetWebhookId())
	if err != nil {
		return nil, err
	}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		deleted, deleteErr := qtx.DeleteWebhook(
			ctx,
			genDb.DeleteWebhookParams{ID: row.ID, WorkspaceID: owner.workspaceID, Kind: owner.kind},
		)
		if deleteErr != nil {
			return fmt.Errorf("delete webhook: %w", deleteErr)
		}
		if deleted == 0 {
			return ErrWebhookNotFound
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name:        audit.WebhookDeleted,
			WorkspaceID: owner.workspaceID,
			Target:      audit.Target{Type: events.SubjectWebhook, ID: new(row.ID), Name: row.Name},
			Data:        map[string]any{fieldWebhookURL: row.Url},
		})
	})
	if err != nil {
		return nil, err
	}
	return &webhookv1.DeleteWebhookResponse{}, nil
}

func (s *WebhookServer) ListWebhookDeliveries(
	ctx context.Context,
	req *webhookv1.ListWebhookDeliveriesRequest,
) (*webhookv1.ListWebhookDeliveriesResponse, error) {
	owner, err := s.webhookOwner(ctx, req.GetWorkspaceId(), req.GetInstallation())
	if err != nil {
		return nil, err
	}
	row, err := s.loadWebhook(ctx, owner, req.GetWebhookId())
	if err != nil {
		return nil, err
	}
	cursor, err := decodePositionCursor(req.GetPageToken())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(err)
	}
	pageSize := normalizePageSize(req.GetPageSize())
	rows, err := s.queries.ListWebhookDeliveries(ctx, genDb.ListWebhookDeliveriesParams{
		WebhookID:     row.ID,
		Status:        req.GetStatus(),
		Failing:       req.GetFailing(),
		PageToken:     cursor.ID,
		PageCreatedAt: cursor.CreatedAt,
		MaxRows:       pageSize + 1,
	})
	if err != nil {
		return nil, fmt.Errorf("list webhook deliveries: %w", err)
	}
	rows, token := trimPage(rows, pageSize, func(d genDb.ListWebhookDeliveriesRow) (uuid.UUID, time.Time) {
		return d.ID, d.CreatedAt
	})
	out := make([]*webhookv1.WebhookDelivery, len(rows))
	for i, d := range rows {
		out[i] = &webhookv1.WebhookDelivery{
			Id:             d.ID.String(),
			EventId:        d.EventID.String(),
			EventType:      d.EventType,
			Status:         d.Status,
			Attempts:       d.Attempts,
			LastError:      derefString(d.LastError),
			LastStatusCode: d.LastStatusCode,
			CreatedAt:      timestamppb.New(d.CreatedAt),
			DeliveredAt:    optionalTimestamp(d.DeliveredAt),
			NextAttemptAt:  timestamppb.New(d.NextAttemptAt),
		}
	}
	var counts genDb.CountWebhookDeliveriesRow
	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		var countErr error
		counts, countErr = s.queries.CountWebhookDeliveries(ctx, genDb.CountWebhookDeliveriesParams{
			WebhookID: row.ID, Status: req.GetStatus(), Failing: req.GetFailing(), MaxRows: limit,
		})
		return counts.TotalCount, countErr
	})
	if err != nil {
		return nil, fmt.Errorf("count webhook deliveries: %w", err)
	}
	return &webhookv1.ListWebhookDeliveriesResponse{
		Deliveries: out, NextPageToken: token, TotalCount: total,
		AllCount: cappedCount(counts.AllCount), FailingCount: cappedCount(counts.FailingCount),
	}, nil
}

// fieldDeliveryID names the delivery webhook_delivery.redelivered queued again.
const fieldDeliveryID = "deliveryId"

func (s *WebhookServer) RedeliverWebhookDelivery(
	ctx context.Context,
	req *webhookv1.RedeliverWebhookDeliveryRequest,
) (*webhookv1.RedeliverWebhookDeliveryResponse, error) {
	owner, err := s.webhookOwner(ctx, req.GetWorkspaceId(), req.GetInstallation())
	if err != nil {
		return nil, err
	}
	row, err := s.loadWebhook(ctx, owner, req.GetWebhookId())
	if err != nil {
		return nil, err
	}
	deliveryID := uuid.MustParse(req.GetDeliveryId())
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		status, lockErr := qtx.LockWebhookDeliveryStatus(ctx, genDb.LockWebhookDeliveryStatusParams{
			ID:        deliveryID,
			WebhookID: row.ID,
		})
		if errors.Is(lockErr, pgx.ErrNoRows) {
			return ErrDeliveryNotFound
		}
		if lockErr != nil {
			return fmt.Errorf("lock delivery: %w", lockErr)
		}
		// A pending delivery may be in flight; requeueing it would reset the attempt its sender finishes.
		if status == webhooks.StatusPending {
			return ErrDeliveryPending
		}
		if requeueErr := qtx.RequeueWebhookDelivery(ctx, deliveryID); requeueErr != nil {
			return fmt.Errorf("requeue delivery: %w", requeueErr)
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name:        audit.WebhookDeliveryRedelivered,
			WorkspaceID: owner.workspaceID,
			Target:      audit.Target{Type: events.SubjectWebhook, ID: new(row.ID), Name: row.Name},
			Data:        map[string]any{fieldDeliveryID: deliveryID.String()},
		})
	})
	if err != nil {
		return nil, err
	}
	return &webhookv1.RedeliverWebhookDeliveryResponse{}, nil
}

func (s *WebhookServer) SendTestEvent(
	ctx context.Context,
	req *webhookv1.SendTestEventRequest,
) (*webhookv1.SendTestEventResponse, error) {
	owner, err := s.webhookOwner(ctx, req.GetWorkspaceId(), req.GetInstallation())
	if err != nil {
		return nil, err
	}
	row, err := s.loadWebhook(ctx, owner, req.GetWebhookId())
	if err != nil {
		return nil, err
	}
	if err = audit.Record(ctx, s.queries, audit.Action{
		Name:        audit.WebhookTest,
		WorkspaceID: owner.workspaceID,
		Target:      audit.Target{Type: events.SubjectWebhook, ID: new(row.ID), Name: row.Name},
		Data:        map[string]any{fieldWebhookURL: row.Url},
	}); err != nil {
		return nil, err
	}
	return &webhookv1.SendTestEventResponse{}, nil
}

// knownRecordTypes reports whether every name is an operational event type or an audit action,
// the two kinds of record a webhook receives.
func knownRecordTypes(names []string) bool {
	return !slices.ContainsFunc(names, func(name string) bool {
		return !events.Known(name) && !slices.Contains(audit.Actions, name)
	})
}

// webhookOwner is both the authorization boundary and the SQL ownership predicate.
type webhookOwner struct {
	workspaceID *uuid.UUID
	kind        genDb.WebhookKind
}

func (s *WebhookServer) webhookOwner(ctx context.Context, workspace string, installation bool) (webhookOwner, error) {
	if installation {
		if workspace != "" {
			return webhookOwner{}, rpcerr.NewCoded(
				connect.CodeInvalidArgument,
				"set either workspace_id or installation",
			)
		}
		return webhookOwner{
			kind: genDb.WebhookKindInstall,
		}, authorizeSystem(
			ctx,
			s.authz,
			actions.ManageInstallWebhooks,
		)
	}
	id, err := parseID("workspace_id", workspace)
	if err != nil {
		return webhookOwner{}, err
	}
	return webhookOwner{
		workspaceID: &id,
		kind:        genDb.WebhookKindWorkspace,
	}, authorize(
		ctx,
		s.authz,
		actions.ManageWorkspaceWebhooks,
		id,
	)
}

func webhookWriteError(operation string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "webhooks_install_url_idx" {
		return rpcerr.NewCoded(connect.CodeAlreadyExists, "an installation webhook already uses this URL")
	}
	return fmt.Errorf("%s webhook: %w", operation, err)
}
