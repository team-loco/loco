package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/api/pkg/webhooksig"
	"github.com/team-loco/loco/internal/clip"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	leaseMargin     = 30 * time.Second
	maxErrorLength  = 500
	StatusPending   = "pending"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"

	deliverySpan          = "webhook.deliver"
	deliveryIDAttr        = "loco.webhook.delivery_id"
	deliveryAttemptAttr   = "loco.webhook.attempt"
	deliveryKindAttr      = "loco.webhook.kind"
	deliveryEventTypeAttr = "loco.event.type"
	deliveryStatusAttr    = "loco.webhook.status"

	errRecordDeleted = "the event or audit record was deleted before delivery"

	// Stored on a delivery instead of the provider's error, which can name internal hosts.
	keyUnavailableMessage = "the secret key provider is unavailable; the delivery will be retried"
)

var (
	ErrBlockedAddress = errors.New("webhook address is on a private or reserved network")
	ErrUnknownKind    = errors.New("unknown webhook kind")
	ErrSecretUnusable = errors.New("the webhook signing secret cannot be opened")

	sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")
)

// Config sets how the dispatcher claims, sends and retries deliveries.
type Config struct {
	RequestTimeout time.Duration
	ClaimBatch     int32
	// RetryDelays[n] is the wait after failed attempt n+1; the delivery fails after len(RetryDelays)+1 attempts.
	// A delivery whose signing secret the key provider cannot open waits RetryDelays[0] without using an attempt.
	RetryDelays  []time.Duration
	PollInterval time.Duration
}

// lease outlasts sending a whole claimed batch, so no other dispatcher reclaims a delivery still in flight.
func (c Config) lease() time.Duration {
	return time.Duration(c.ClaimBatch)*c.RequestTimeout + leaseMargin
}

func blocked(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		sharedAddressSpace.Contains(addr)
}

func NewClient(cfg Config, allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: cfg.RequestTimeout}
	if !allowPrivate {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("%w: %s", ErrBlockedAddress, address)
			}
			if blocked(ap.Addr()) {
				return fmt.Errorf("%w: %s", ErrBlockedAddress, ap.Addr())
			}
			return nil
		}
	}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   cfg.RequestTimeout,
		ResponseHeaderTimeout: cfg.RequestTimeout,
		MaxIdleConns:          int(cfg.ClaimBatch),
	}
	return &http.Client{
		Transport: transport,
		Timeout:   cfg.RequestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Source is who made an audit record, or which component reported an event. A principal carries
// the name and email its audit record holds.
type Source struct {
	Type  string     `json:"type"`
	ID    *uuid.UUID `json:"id,omitempty"`
	Name  string     `json:"name,omitempty"`
	Email string     `json:"email,omitempty"`
}

type Subject struct {
	Type string     `json:"type,omitempty"`
	ID   *uuid.UUID `json:"id,omitempty"`
}

// recordAudit marks a delivery of an audit record in GetWebhookDeliveryPayload.
const recordAudit = "audit"

type Payload struct {
	ID            uuid.UUID  `json:"id"`
	Type          string     `json:"type"`
	Seq           int64      `json:"seq"`
	CreatedAt     time.Time  `json:"createdAt"`
	OrgID         *uuid.UUID `json:"orgId,omitempty"`
	WorkspaceID   *uuid.UUID `json:"workspaceId,omitempty"`
	ResourceID    *uuid.UUID `json:"resourceId,omitempty"`
	EnvironmentID *uuid.UUID `json:"environmentId,omitempty"`
	Actor         *Source    `json:"actor,omitempty"`
	Producer      *Source    `json:"producer,omitempty"`
	// Initiator is the principal that requested the build or deployment an event is about.
	Initiator *Source         `json:"initiator,omitempty"`
	Subject   Subject         `json:"subject"`
	Reason    string          `json:"reason,omitempty"`
	Message   string          `json:"message,omitempty"`
	RequestID string          `json:"requestId,omitempty"`
	Data      json.RawMessage `json:"data"`
	Changes   json.RawMessage `json:"changes,omitempty"`
}

func payloadFrom(row genDb.GetWebhookDeliveryPayloadRow) Payload {
	p := Payload{
		ID:            row.EventID,
		Type:          row.Type,
		Seq:           row.Seq,
		CreatedAt:     row.RecordedAt,
		OrgID:         row.OrgID,
		WorkspaceID:   row.WorkspaceID,
		ResourceID:    row.ResourceID,
		EnvironmentID: row.EnvironmentID,
		Subject:       Subject{ID: row.SubjectID},
		Reason:        row.Reason,
		Message:       row.Message,
		Data:          json.RawMessage(row.Data),
	}
	if string(row.Changes) != "{}" {
		p.Changes = json.RawMessage(row.Changes)
	}
	source := &Source{Type: row.SourceType, ID: row.SourceID, Name: row.SourceName, Email: row.SourceEmail}
	if row.Record == recordAudit {
		p.Actor = source
	} else {
		p.Producer = source
	}
	if row.InitiatorType != "" {
		p.Initiator = &Source{
			Type: row.InitiatorType, ID: row.InitiatorID, Name: row.InitiatorName, Email: row.InitiatorEmail,
		}
	}
	if row.SubjectType != nil {
		p.Subject.Type = *row.SubjectType
	}
	if row.RequestID != nil {
		p.RequestID = *row.RequestID
	}
	return p
}

type Dispatcher struct {
	queries         genDb.Querier
	provider        secretkeys.Provider
	cfg             Config
	workspaceClient *http.Client
	installClient   *http.Client
	now             func() time.Time
}

func NewDispatcher(
	queries genDb.Querier,
	provider secretkeys.Provider,
	cfg Config,
	workspaceClient, installClient *http.Client,
) *Dispatcher {
	return &Dispatcher{
		queries:         queries,
		provider:        provider,
		cfg:             cfg,
		workspaceClient: workspaceClient,
		installClient:   installClient,
		now:             time.Now,
	}
}

func (d *Dispatcher) clientFor(kind genDb.WebhookKind) (*http.Client, error) {
	switch kind {
	case genDb.WebhookKindWorkspace:
		return d.workspaceClient, nil
	case genDb.WebhookKindInstall:
		return d.installClient, nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnknownKind, kind)
	}
}

func (d *Dispatcher) Run(ctx context.Context) {
	ticker := time.NewTicker(d.cfg.PollInterval)
	defer ticker.Stop()
	for {
		if _, err := d.DispatchDue(ctx); err != nil {
			slog.ErrorContext(ctx, "webhook dispatch failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *Dispatcher) DispatchDue(ctx context.Context) (int, error) {
	claimed, err := d.queries.ClaimWebhookDeliveries(ctx, genDb.ClaimWebhookDeliveriesParams{
		LeaseSeconds: int32(d.cfg.lease() / time.Second),
		MaxRows:      d.cfg.ClaimBatch,
	})
	if err != nil {
		return 0, fmt.Errorf("claim webhook deliveries: %w", err)
	}
	for _, c := range claimed {
		select {
		case <-ctx.Done():
			return len(claimed), nil
		default:
		}
		d.deliver(ctx, c.ID, int(c.Attempts))
	}
	return len(claimed), nil
}

func (d *Dispatcher) deliver(ctx context.Context, id uuid.UUID, attempt int) {
	deliveryID := attribute.String(deliveryIDAttr, id.String())
	attempted := attribute.Int(deliveryAttemptAttr, attempt)
	consumer := trace.WithSpanKind(trace.SpanKindConsumer)
	attributes := trace.WithAttributes(deliveryID, attempted)
	ctx, span := tracing.StartRoot(ctx, deliverySpan, consumer, attributes)
	row, err := d.queries.GetWebhookDeliveryPayload(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		d.failMissingRecord(ctx, id, attempt)
		tracing.End(span, err)
		return
	}
	if err != nil {
		tracing.End(span, err)
		slog.ErrorContext(ctx, "failed to load webhook delivery", "deliveryId", id, "error", err)
		return
	}
	kind := attribute.String(deliveryKindAttr, string(row.Kind))
	eventType := attribute.String(deliveryEventTypeAttr, row.Type)
	span.SetAttributes(kind, eventType)
	tracing.Link(span, row.Traceparent)
	secrets, err := d.signingSecrets(ctx, row)
	var sendErr error
	switch {
	case err == nil:
		sendErr = d.send(ctx, id, row, secrets)
	case errors.Is(err, secretkeys.ErrDecrypt):
		slog.ErrorContext(ctx, "failed to open a webhook signing secret", "deliveryId", id, "error", err)
		sendErr = ErrSecretUnusable
	default:
		d.postpone(ctx, id, attempt, err)
		span.SetAttributes(attribute.String(deliveryStatusAttr, StatusPending))
		tracing.End(span, err)
		return
	}
	params := genDb.FinishWebhookDeliveryParams{ID: id, Attempts: int32(attempt), NextAttemptAt: d.now()}
	var rejection *endpointRejection
	permanent := errors.As(sendErr, &rejection) && rejection.permanent()
	switch {
	case sendErr == nil:
		params.Status = StatusSucceeded
		delivered := d.now()
		params.DeliveredAt = &delivered
	case permanent || attempt > len(d.cfg.RetryDelays):
		params.Status = StatusFailed
	default:
		params.Status = StatusPending
		params.NextAttemptAt = d.now().Add(d.cfg.RetryDelays[attempt-1])
	}
	if sendErr != nil {
		message := clip.Bytes(sendErr.Error(), maxErrorLength)
		params.LastError = &message
		slog.InfoContext(ctx, "webhook delivery failed", "deliveryId", id, "attempt", attempt, "error", sendErr)
	}
	span.SetAttributes(attribute.String(deliveryStatusAttr, params.Status))
	rows, err := d.queries.FinishWebhookDelivery(context.WithoutCancel(ctx), params)
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "failed to record webhook delivery", "deliveryId", id, "error", err)
	case rows == 0:
		slog.ErrorContext(
			ctx, "webhook delivery was reclaimed before its result was recorded", "deliveryId", id, "attempt", attempt,
		)
	}
	tracing.End(span, sendErr)
}

// failMissingRecord ends a delivery whose event or audit record retention deleted before it was sent.
func (d *Dispatcher) failMissingRecord(ctx context.Context, id uuid.UUID, attempt int) {
	message := errRecordDeleted
	_, err := d.queries.FinishWebhookDelivery(context.WithoutCancel(ctx), genDb.FinishWebhookDeliveryParams{
		ID: id, Attempts: int32(attempt), Status: StatusFailed, LastError: &message, NextAttemptAt: d.now(),
	})
	if err != nil {
		slog.ErrorContext(ctx, "failed to record webhook delivery", "deliveryId", id, "error", err)
	}
}

// signingSecrets opens the webhook's current secret and, until it expires, the secret a rotation replaced.
func (d *Dispatcher) signingSecrets(ctx context.Context, row genDb.GetWebhookDeliveryPayloadRow) ([]string, error) {
	sealed := [][]byte{row.Secret}
	if row.PreviousSecret != nil && row.PreviousSecretExpiresAt.After(d.now()) {
		sealed = append(sealed, row.PreviousSecret)
	}
	key := secretkeys.WrappedKey{Provider: row.Provider, KeyID: row.KekID, Bytes: row.WrappedDek}
	return OpenSecrets(ctx, d.provider, row.WebhookID, key, sealed...)
}

// postpone gives back the attempt the claim took, so a key provider outage of any length
// leaves the delivery pending with every retry intact.
func (d *Dispatcher) postpone(ctx context.Context, id uuid.UUID, attempt int, cause error) {
	slog.WarnContext(ctx, "webhook signing secret unavailable; postponing the delivery",
		"deliveryId", id, "attempt", attempt, "error", cause)
	rows, err := d.queries.PostponeWebhookDelivery(context.WithoutCancel(ctx), genDb.PostponeWebhookDeliveryParams{
		ID:            id,
		Attempts:      int32(attempt),
		LastError:     new(keyUnavailableMessage),
		NextAttemptAt: d.now().Add(d.cfg.RetryDelays[0]),
	})
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "failed to postpone webhook delivery", "deliveryId", id, "error", err)
	case rows == 0:
		slog.ErrorContext(
			ctx, "webhook delivery was reclaimed before it was postponed", "deliveryId", id, "attempt", attempt,
		)
	}
}

func (d *Dispatcher) send(
	ctx context.Context,
	id uuid.UUID,
	row genDb.GetWebhookDeliveryPayloadRow,
	secrets []string,
) error {
	body, err := json.Marshal(payloadFrom(row))
	if err != nil {
		return fmt.Errorf("encode payload: %w", err)
	}
	req, err := webhooksig.NewSignedRequest(ctx, row.Url, secrets, id.String(), body)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Loco-Webhooks")
	if row.Kind == genDb.WebhookKindInstall {
		otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))
	}
	client, err := d.clientFor(row.Kind)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, io.LimitReader(res.Body, webhooksig.MaxResponseBytes)); err != nil {
		slog.DebugContext(ctx, "failed to drain webhook response", "error", err)
	}
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		return &endpointRejection{status: res.StatusCode, message: res.Status}
	}
	return nil
}

type endpointRejection struct {
	status  int
	message string
}

func (e *endpointRejection) Error() string {
	return "endpoint returned " + e.message
}

func (e *endpointRejection) permanent() bool {
	switch e.status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return false
	default:
		return e.status >= http.StatusBadRequest && e.status < http.StatusInternalServerError
	}
}
