package service

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectinprocess"
	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	"github.com/team-loco/loco/gen/go/loco/audit/v1/auditv1connect"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
)

func TestPublicHistoryRejectsNilOrganization(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	principal, _ := reqctx.PrincipalFrom(operatorContext(t, genDb.ScopeAdmin))
	server := testEventServer(t, eventPrincipalInjector{principal}.Interceptor)
	eventv1connect.RegisterEventServiceHandler(server, f.events)
	auditv1connect.RegisterAuditServiceHandler(server, f.audit)
	transport := connect.NewClient(connectinprocess.New(server))
	events := eventv1connect.NewEventServiceClient(transport)
	audit := auditv1connect.NewAuditServiceClient(transport)
	for name, call := range map[string]func(context.Context) error{
		"event history": func(ctx context.Context) error {
			_, err := events.ListEvents(ctx, &eventv1.ListEventsRequest{OrgId: uuid.Nil.String()})
			return err
		},
		"audit history": func(ctx context.Context) error {
			_, err := audit.ListAudit(ctx, &auditv1.ListAuditRequest{OrgId: uuid.Nil.String()})
			return err
		},
		"event subscription": func(ctx context.Context) error {
			stream, err := events.StreamEvents(ctx, &eventv1.StreamEventsRequest{OrgId: uuid.Nil.String()})
			if err != nil {
				return err
			}
			defer stream.Close()
			_, err = stream.Receive()
			return err
		},
		"audit subscription": func(ctx context.Context) error {
			stream, err := audit.StreamAudit(ctx, &auditv1.StreamAuditRequest{OrgId: uuid.Nil.String()})
			if err != nil {
				return err
			}
			defer stream.Close()
			_, err = stream.Receive()
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := call(ctx)
			wantCode(t, err, connect.CodeInvalidArgument)
			t.Logf("installation admin with nil org_id: %s => %s", name, connect.CodeOf(err))
		})
	}
}
