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
	"github.com/riverqueue/river"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/api/pkg/webhooksig"
	"github.com/team-loco/loco/internal/clip"
	"github.com/team-loco/loco/internal/tracespan"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	// Queue is the River queue that sends deliveries, and Workers how many one API replica sends at once.
	Queue   = "webhooks"
	Workers = 10
	// timeoutMargin lets a delivery record its outcome after its request times out.
	timeoutMargin   = 30 * time.Second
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

// Config sets how deliveries are sent and retried.
type Config struct {
	RequestTimeout time.Duration
	// RetryDelays[n] is the wait after failed attempt n+1; the delivery fails after len(RetryDelays)+1 attempts.
	// A delivery whose signing secret the key provider cannot open waits RetryDelays[0] without using an attempt.
	RetryDelays []time.Duration
	// WebURL is the dashboard Slack and Discord messages link to; empty leaves the link out.
	WebURL string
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
		MaxIdleConns:          Workers,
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

// Body is the JSON a delivery of row sends.
func Body(row genDb.GetWebhookDeliveryPayloadRow) ([]byte, error) {
	body, err := json.Marshal(payloadFrom(row))
	if err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}
	return body, nil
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

// Args names the delivery a job sends. The database queues these jobs in webhook_deliveries_enqueue.
type Args struct {
	DeliveryID uuid.UUID `json:"delivery_id"`
}

func (Args) Kind() string { return "webhook_delivery" }

// Worker sends a delivery and records each attempt's outcome on its row.
type Worker struct {
	river.WorkerDefaults[Args]

	queries         genDb.Querier
	provider        secretkeys.Provider
	cfg             Config
	workspaceClient *http.Client
	installClient   *http.Client
	now             func() time.Time
}

func NewWorker(
	queries genDb.Querier,
	provider secretkeys.Provider,
	cfg Config,
	workspaceClient, installClient *http.Client,
) *Worker {
	return &Worker{
		queries:         queries,
		provider:        provider,
		cfg:             cfg,
		workspaceClient: workspaceClient,
		installClient:   installClient,
		now:             time.Now,
	}
}

// NextRetry waits the configured delay after the attempt that failed.
func (w *Worker) NextRetry(job *river.Job[Args]) time.Time {
	return w.now().Add(w.retryDelay(job.Attempt))
}

func (w *Worker) Timeout(*river.Job[Args]) time.Duration {
	return w.cfg.RequestTimeout + timeoutMargin
}

// Work returns the send error for River to retry, and cancels the job once the delivery has failed for good.
func (w *Worker) Work(ctx context.Context, job *river.Job[Args]) error {
	id, attempt := job.Args.DeliveryID, job.Attempt
	deliveryID := attribute.String(deliveryIDAttr, id.String())
	attempted := attribute.Int(deliveryAttemptAttr, attempt)
	consumer := trace.WithSpanKind(trace.SpanKindConsumer)
	attributes := trace.WithAttributes(deliveryID, attempted)
	ctx, span := tracing.StartRoot(ctx, deliverySpan, consumer, attributes)
	row, err := w.queries.GetWebhookDeliveryPayload(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		tracespan.End(span, err)
		return w.failMissingRecord(ctx, id, attempt)
	case err != nil:
		tracespan.End(span, err)
		return w.retryLater(ctx, id, fmt.Errorf("load the delivery: %w", err))
	case row.Status != StatusPending:
		// River runs a job again when it stopped before River recorded the delivery's outcome.
		tracespan.End(span, nil)
		return nil
	}
	span.SetAttributes(
		attribute.String(deliveryKindAttr, string(row.Kind)),
		attribute.String(deliveryEventTypeAttr, row.Type),
	)
	tracing.Link(span, row.Traceparent)
	secrets, err := w.signingSecrets(ctx, row)
	var (
		statusCode int32
		sendErr    error
	)
	switch {
	case err == nil:
		statusCode, sendErr = w.send(ctx, id, row, secrets)
	case errors.Is(err, secretkeys.ErrDecrypt):
		slog.ErrorContext(ctx, "failed to open a webhook signing secret", "deliveryId", id, "error", err)
		sendErr = ErrSecretUnusable
	default:
		span.SetAttributes(attribute.String(deliveryStatusAttr, StatusPending))
		tracespan.End(span, err)
		return w.postpone(ctx, id, err)
	}
	outcome := w.outcome(id, attempt, statusCode, sendErr)
	span.SetAttributes(attribute.String(deliveryStatusAttr, outcome.Status))
	tracespan.End(span, sendErr)
	recorded, err := w.queries.FinishWebhookDelivery(context.WithoutCancel(ctx), outcome)
	if err != nil {
		return w.retryLater(ctx, id, fmt.Errorf("record the delivery: %w", err))
	}
	if recorded == 0 {
		return nil
	}
	if outcome.Status == StatusFailed {
		return river.JobCancel(sendErr)
	}
	return sendErr
}

// outcome is what attempt's result makes of the delivery: sent, pending its next attempt, or failed for good.
// statusCode is the receiver's HTTP status, or 0 when the attempt got no response.
func (w *Worker) outcome(id uuid.UUID, attempt int, statusCode int32, sendErr error) genDb.FinishWebhookDeliveryParams {
	params := genDb.FinishWebhookDeliveryParams{
		ID: id, Attempts: int32(attempt), LastStatusCode: statusCode, NextAttemptAt: w.now(),
	}
	if sendErr == nil {
		params.Status = StatusSucceeded
		params.DeliveredAt = &params.NextAttemptAt
		return params
	}
	params.LastError = new(clip.Bytes(sendErr.Error(), maxErrorLength))
	var rejection *endpointRejection
	permanent := errors.As(sendErr, &rejection) && rejection.permanent()
	if permanent || attempt > len(w.cfg.RetryDelays) {
		params.Status = StatusFailed
		return params
	}
	params.Status = StatusPending
	params.NextAttemptAt = w.now().Add(w.retryDelay(attempt))
	return params
}

func (w *Worker) retryDelay(attempt int) time.Duration {
	return w.cfg.RetryDelays[min(attempt, len(w.cfg.RetryDelays))-1]
}

func (w *Worker) clientFor(kind genDb.WebhookKind) (*http.Client, error) {
	switch kind {
	case genDb.WebhookKindWorkspace:
		return w.workspaceClient, nil
	case genDb.WebhookKindInstall:
		return w.installClient, nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnknownKind, kind)
	}
}

// failMissingRecord fails a pending delivery whose event or audit record retention deleted before it was sent.
func (w *Worker) failMissingRecord(ctx context.Context, id uuid.UUID, attempt int) error {
	recorded, err := w.queries.FinishWebhookDelivery(context.WithoutCancel(ctx), genDb.FinishWebhookDeliveryParams{
		ID:            id,
		Attempts:      int32(attempt),
		Status:        StatusFailed,
		LastError:     new(errRecordDeleted),
		NextAttemptAt: w.now(),
	})
	if err != nil {
		return w.retryLater(ctx, id, fmt.Errorf("record the delivery: %w", err))
	}
	if recorded == 0 {
		return nil
	}
	return river.JobCancel(errors.New(errRecordDeleted))
}

// signingSecrets opens the webhook's current secret and, until it expires, the secret a rotation replaced.
func (w *Worker) signingSecrets(ctx context.Context, row genDb.GetWebhookDeliveryPayloadRow) ([]string, error) {
	sealed := [][]byte{row.Secret}
	if row.PreviousSecret != nil && row.PreviousSecretExpiresAt.After(w.now()) {
		sealed = append(sealed, row.PreviousSecret)
	}
	key := secretkeys.WrappedKey{Provider: row.Provider, KeyID: row.KekID, Bytes: row.WrappedDek}
	return OpenSecrets(ctx, w.provider, row.WebhookID, key, sealed...)
}

// postpone records that the key provider is unavailable on the delivery and retries it later.
func (w *Worker) postpone(ctx context.Context, id uuid.UUID, cause error) error {
	err := w.queries.PostponeWebhookDelivery(context.WithoutCancel(ctx), genDb.PostponeWebhookDeliveryParams{
		ID:            id,
		LastError:     new(keyUnavailableMessage),
		NextAttemptAt: w.now().Add(w.cfg.RetryDelays[0]),
	})
	return w.retryLater(ctx, id, errors.Join(fmt.Errorf("open the signing secret: %w", cause), err))
}

// retryLater snoozes the job without using an attempt, so an outage of any length leaves every retry intact.
func (w *Worker) retryLater(ctx context.Context, id uuid.UUID, cause error) error {
	slog.WarnContext(ctx, "webhook delivery postponed", "deliveryId", id, "error", cause)
	return river.JobSnooze(w.cfg.RetryDelays[0])
}

func (w *Worker) send(
	ctx context.Context,
	id uuid.UUID,
	row genDb.GetWebhookDeliveryPayloadRow,
	secrets []string,
) (int32, error) {
	body, err := Render(FormatFor(row.Url), row, w.cfg.WebURL)
	if err != nil {
		return 0, err
	}
	req, err := webhooksig.NewSignedRequest(ctx, row.Url, secrets, id.String(), body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "Loco-Webhooks")
	if row.Kind == genDb.WebhookKindInstall {
		otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))
	}
	client, err := w.clientFor(row.Kind)
	if err != nil {
		return 0, err
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, io.LimitReader(res.Body, webhooksig.MaxResponseBytes)); err != nil {
		slog.DebugContext(ctx, "failed to drain webhook response", "error", err)
	}
	statusCode := int32(res.StatusCode)
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		return statusCode, &endpointRejection{status: res.StatusCode, message: res.Status}
	}
	return statusCode, nil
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
