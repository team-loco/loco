package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/rogpeppe/go-internal/testscript"
	"google.golang.org/protobuf/types/known/timestamppb"

	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
	"github.com/team-loco/loco/gen/go/loco/webhook/v1/webhookv1connect"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	errFakeWebhookNotFound = errors.New("fakeapi: webhook or delivery not found")
	errFakeDeliveryPending = errors.New("fakeapi: delivery is pending")
)

const fakeWebhookIDFormat = "00000000-0000-7000-8000-%012d"

var fakeWebhookEpoch = time.Date(2026, time.October, 9, 12, 0, 0, 0, time.UTC)

type fakeWebhooks struct {
	hooks      []*webhookv1.Webhook
	deliveries map[string][]*webhookv1.WebhookDelivery
	// secrets counts the secrets issued; each is "whsec_<n>".
	secrets int
	// graces holds the grace period of each RotateWebhookSecret request.
	graces      []int32
	redelivered []string
}

type fakeWebhookService struct {
	webhookv1connect.UnimplementedWebhookServiceHandler

	api *fakeAPI
}

func cmdFakeWebhooks(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	hooks := &api.platform.webhooks
	switch args[0] {
	case "webhook-delivery":
		requireArgs(
			ts,
			neg,
			args,
			7,
			"fakeapi webhook-delivery <webhook-id> <event> <status> <attempts> <http-status> <error>",
		)
		if hooks.deliveries == nil {
			hooks.deliveries = map[string][]*webhookv1.WebhookDelivery{}
		}
		attempts, err := strconv.ParseInt(args[4], 10, 32)
		if err != nil {
			ts.Fatalf("webhook-delivery attempts: %v", err)
		}
		code, err := strconv.ParseInt(args[5], 10, 32)
		if err != nil {
			ts.Fatalf("webhook-delivery http status: %v", err)
		}
		n := len(hooks.deliveries[args[1]]) + 1
		hooks.deliveries[args[1]] = append(hooks.deliveries[args[1]], &webhookv1.WebhookDelivery{
			Id:             fmt.Sprintf("delivery-%d", n),
			EventType:      args[2],
			Status:         args[3],
			Attempts:       int32(attempts),
			LastStatusCode: int32(code),
			LastError:      args[6],
			CreatedAt:      timestamppb.New(fakeWebhookEpoch.Add(time.Duration(n) * time.Minute)),
		})
	case "webhook-redelivered":
		requireArgs(ts, neg, args, 2, "fakeapi webhook-redelivered <delivery-id>")
		if !slices.Contains(hooks.redelivered, args[1]) {
			ts.Fatalf("redelivered %v, want %s", hooks.redelivered, args[1])
		}
	case "webhook-graces":
		requireArgs(ts, neg, args, 2, "fakeapi webhook-graces <seconds>")
		if got := fmt.Sprint(hooks.graces); got != args[1] {
			ts.Fatalf("webhook-graces = %s, want %s", got, args[1])
		}
	default:
		return false
	}
	return true
}

// begin authenticates the call and locks the fake; the caller unlocks it.
func (s *fakeWebhookService) begin(ctx context.Context, procedure string) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	if _, _, err := s.api.authenticate(connect.Spec{Procedure: procedure}, info.RequestHeader()); err != nil {
		return err
	}
	s.api.mu.Lock()
	return nil
}

func (s *fakeWebhookService) CreateWebhook(
	ctx context.Context,
	req *webhookv1.CreateWebhookRequest,
) (*webhookv1.CreateWebhookResponse, error) {
	if err := s.begin(ctx, webhookv1connect.WebhookServiceCreateWebhookProcedure); err != nil {
		return nil, err
	}
	defer s.api.mu.Unlock()
	hooks := &s.api.platform.webhooks
	hooks.secrets++
	hook := &webhookv1.Webhook{
		Id: fmt.Sprintf(fakeWebhookIDFormat, len(hooks.hooks)+1), Url: req.GetUrl(), Name: req.GetName(),
		EventTypes: req.GetEventTypes(), CreatedAt: timestamppb.New(fakeWebhookEpoch),
	}
	hooks.hooks = append(hooks.hooks, hook)
	return &webhookv1.CreateWebhookResponse{Webhook: hook, Secret: fmt.Sprintf("whsec_%d", hooks.secrets)}, nil
}

func (s *fakeWebhookService) ListWebhooks(
	ctx context.Context,
	_ *webhookv1.ListWebhooksRequest,
) (*webhookv1.ListWebhooksResponse, error) {
	if err := s.begin(ctx, webhookv1connect.WebhookServiceListWebhooksProcedure); err != nil {
		return nil, err
	}
	defer s.api.mu.Unlock()
	return &webhookv1.ListWebhooksResponse{Webhooks: s.api.platform.webhooks.hooks}, nil
}

func (s *fakeWebhookService) UpdateWebhook(
	ctx context.Context,
	req *webhookv1.UpdateWebhookRequest,
) (*webhookv1.UpdateWebhookResponse, error) {
	if err := s.begin(ctx, webhookv1connect.WebhookServiceUpdateWebhookProcedure); err != nil {
		return nil, err
	}
	defer s.api.mu.Unlock()
	hook := s.api.platform.webhooks.hook(req.GetWebhookId())
	if hook == nil {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeWebhookNotFound)
	}
	hook.Url, hook.Name, hook.EventTypes = req.GetUrl(), req.GetName(), req.GetEventTypes()
	return &webhookv1.UpdateWebhookResponse{Webhook: hook}, nil
}

func (s *fakeWebhookService) DeleteWebhook(
	ctx context.Context,
	req *webhookv1.DeleteWebhookRequest,
) (*webhookv1.DeleteWebhookResponse, error) {
	if err := s.begin(ctx, webhookv1connect.WebhookServiceDeleteWebhookProcedure); err != nil {
		return nil, err
	}
	defer s.api.mu.Unlock()
	hooks := &s.api.platform.webhooks
	if hooks.hook(req.GetWebhookId()) == nil {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeWebhookNotFound)
	}
	hooks.hooks = slices.DeleteFunc(hooks.hooks, func(h *webhookv1.Webhook) bool {
		return h.GetId() == req.GetWebhookId()
	})
	return &webhookv1.DeleteWebhookResponse{}, nil
}

func (s *fakeWebhookService) RotateWebhookSecret(
	ctx context.Context,
	req *webhookv1.RotateWebhookSecretRequest,
) (*webhookv1.RotateWebhookSecretResponse, error) {
	if err := s.begin(ctx, webhookv1connect.WebhookServiceRotateWebhookSecretProcedure); err != nil {
		return nil, err
	}
	defer s.api.mu.Unlock()
	hooks := &s.api.platform.webhooks
	hook := hooks.hook(req.GetWebhookId())
	if hook == nil {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeWebhookNotFound)
	}
	hooks.secrets++
	hooks.graces = append(hooks.graces, req.GetGracePeriodSeconds())
	hook.PreviousSecretExpiresAt = nil
	if grace := time.Duration(req.GetGracePeriodSeconds()) * time.Second; grace > 0 {
		hook.PreviousSecretExpiresAt = timestamppb.New(fakeWebhookEpoch.Add(grace))
	}
	return &webhookv1.RotateWebhookSecretResponse{Webhook: hook, Secret: fmt.Sprintf("whsec_%d", hooks.secrets)}, nil
}

func (s *fakeWebhookService) ListWebhookDeliveries(
	ctx context.Context,
	req *webhookv1.ListWebhookDeliveriesRequest,
) (*webhookv1.ListWebhookDeliveriesResponse, error) {
	if err := s.begin(ctx, webhookv1connect.WebhookServiceListWebhookDeliveriesProcedure); err != nil {
		return nil, err
	}
	defer s.api.mu.Unlock()
	hooks := &s.api.platform.webhooks
	if hooks.hook(req.GetWebhookId()) == nil {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeWebhookNotFound)
	}
	var deliveries []*webhookv1.WebhookDelivery
	for _, d := range slices.Backward(hooks.deliveries[req.GetWebhookId()]) {
		if req.GetStatus() == "" || d.GetStatus() == req.GetStatus() {
			deliveries = append(deliveries, d)
		}
	}
	return &webhookv1.ListWebhookDeliveriesResponse{Deliveries: deliveries}, nil
}

func (s *fakeWebhookService) RedeliverWebhookDelivery(
	ctx context.Context,
	req *webhookv1.RedeliverWebhookDeliveryRequest,
) (*webhookv1.RedeliverWebhookDeliveryResponse, error) {
	if err := s.begin(ctx, webhookv1connect.WebhookServiceRedeliverWebhookDeliveryProcedure); err != nil {
		return nil, err
	}
	defer s.api.mu.Unlock()
	hooks := &s.api.platform.webhooks
	for _, d := range hooks.deliveries[req.GetWebhookId()] {
		if d.GetId() != req.GetDeliveryId() {
			continue
		}
		if d.GetStatus() == "pending" {
			return nil, rpcerr.New(connect.CodeFailedPrecondition, errFakeDeliveryPending)
		}
		hooks.redelivered = append(hooks.redelivered, d.GetId())
		return &webhookv1.RedeliverWebhookDeliveryResponse{}, nil
	}
	return nil, rpcerr.New(connect.CodeNotFound, errFakeWebhookNotFound)
}

func (w *fakeWebhooks) hook(id string) *webhookv1.Webhook {
	for _, h := range w.hooks {
		if h.GetId() == id {
			return h
		}
	}
	return nil
}
