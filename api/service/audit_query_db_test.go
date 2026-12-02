package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectinprocess"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	"github.com/team-loco/loco/gen/go/loco/audit/v1/auditv1connect"
)

// actorRecords are the IDs of three audit records in the fixture's organization: two by users, one by Loco.
type actorRecords struct {
	ada, obrien               uuid.UUID
	secret, member, restarted string
}

func seedActorRecords(t *testing.T, f *eventFixture) actorRecords {
	t.Helper()
	orgID := uuid.MustParse(f.orgID)
	r := actorRecords{
		ada:    uuid.MustParse("00000000-0000-4000-8000-000000000001"),
		obrien: uuid.MustParse("00000000-0000-4000-8000-000000000002"),
	}
	insert := func(p genDb.InsertAuditRecordParams) string {
		p.OrgID, p.Outcome, p.Changes = &orgID, genDb.AuditOutcomeSucceeded, []byte(`{}`)
		if p.PrincipalType == "" {
			p.PrincipalType, p.CredentialType = genDb.PrincipalTypeSystem, genDb.CredentialTypeNone
		} else {
			p.CredentialType = genDb.CredentialTypeSession
		}
		id, err := f.queries.InsertAuditRecord(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		return id.String()
	}
	r.secret = insert(genDb.InsertAuditRecordParams{
		Action: audit.SecretSet, PrincipalType: genDb.PrincipalTypeUser, PrincipalID: &r.ada,
		PrincipalName: "Ada Lovelace", PrincipalEmail: "ada@acme.test", Data: []byte(`{}`),
	})
	r.member = insert(genDb.InsertAuditRecordParams{
		Action: audit.MemberAdded, PrincipalType: genDb.PrincipalTypeUser, PrincipalID: &r.obrien,
		PrincipalName: "Conan O'Brien", PrincipalEmail: "ob@acme.test", Data: []byte(`{}`),
	})
	r.restarted = insert(genDb.InsertAuditRecordParams{Action: audit.ResourceRestarted, Data: []byte(`{}`)})
	return r
}

// ownIDs keeps the ids of the three seeded records, sorted; the fixture's org.created record is none of them.
func (r actorRecords) ownIDs(records []*auditv1.AuditRecord) []string {
	var got []string
	for _, record := range records {
		if slices.Contains([]string{r.secret, r.member, r.restarted}, record.GetId()) {
			got = append(got, record.GetId())
		}
	}
	slices.Sort(got)
	return got
}

type actorCase struct {
	name      string
	actorID   string
	actorType string
	actions   []string
	want      []string
}

func actorCases(r actorRecords) []actorCase {
	user, system := string(genDb.PrincipalTypeUser), string(genDb.PrincipalTypeSystem)
	return []actorCase{
		{name: "no actor", want: []string{r.secret, r.member, r.restarted}},
		{name: "principal ID", actorID: r.ada.String(), want: []string{r.secret}},
		{name: "another principal", actorID: r.obrien.String(), want: []string{r.member}},
		{name: "unknown principal", actorID: uuid.NewString()},
		{name: "system type", actorType: system, want: []string{r.restarted}},
		{name: "user type", actorType: user, want: []string{r.secret, r.member}},
		{name: "principal ID and type", actorID: r.ada.String(), actorType: user, want: []string{r.secret}},
		{name: "principal ID and other type", actorID: r.ada.String(), actorType: system},
		{name: "type and action", actorType: user, actions: []string{audit.MemberAdded}, want: []string{r.member}},
	}
}

func TestListAuditActor(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	r := seedActorRecords(t, f)
	for _, tc := range actorCases(r) {
		t.Run(tc.name, func(t *testing.T) {
			res, err := f.audit.ListAudit(f.owner, &auditv1.ListAuditRequest{
				OrgId: f.orgID, ActorId: tc.actorID, ActorType: tc.actorType, Actions: tc.actions,
				IncludeTotalCount: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := r.ownIDs(res.GetRecords()); !slices.Equal(got, slices.Sorted(slices.Values(tc.want))) {
				t.Fatalf("ListAudit = %v, want %v", got, tc.want)
			}
			if want := int32(len(res.GetRecords())); res.GetTotalCount() != want {
				t.Fatalf("total_count = %d, want %d", res.GetTotalCount(), want)
			}
		})
	}
}

func TestListAuditActorIDMustBeAUUID(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	_, err := f.audit.ListAudit(f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID, ActorId: "Alice"})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("ListAudit with actor_id Alice = %v, want InvalidArgument", err)
	}
}

func TestAuditActorTypeIsAPrincipalType(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"user", "api_token", "system", ""} {
		if err := protovalidate.Validate(&auditv1.ListAuditRequest{ActorType: kind}); err != nil {
			t.Errorf("actor_type %q rejected: %v", kind, err)
		}
		if err := protovalidate.Validate(&auditv1.StreamAuditRequest{ActorType: kind}); err != nil {
			t.Errorf("stream actor_type %q rejected: %v", kind, err)
		}
	}
	if err := protovalidate.Validate(&auditv1.ListAuditRequest{ActorType: "agent"}); err == nil {
		t.Error("actor_type agent accepted by ListAuditRequest")
	}
	if err := protovalidate.Validate(&auditv1.StreamAuditRequest{ActorType: "agent"}); err == nil {
		t.Error("actor_type agent accepted by StreamAuditRequest")
	}
}

func TestStreamAuditActor(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	f.audit.poll = 10 * time.Millisecond
	r := seedActorRecords(t, f)
	publishEvents(t, f.pool)
	principal, _ := reqctx.PrincipalFrom(f.owner)
	server := connect.NewServer(eventPrincipalInjector{principal}.Interceptor)
	auditv1connect.RegisterAuditServiceHandler(server, f.audit)
	client := auditv1connect.NewAuditServiceClient(connect.NewClient(connectinprocess.New(server)))
	for _, tc := range actorCases(r) {
		if len(tc.actions) > 0 {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			wait := 5 * time.Second
			if len(tc.want) == 0 {
				wait = 300 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), wait)
			defer cancel()
			stream, err := client.StreamAudit(ctx, &auditv1.StreamAuditRequest{
				OrgId: f.orgID, ActorId: tc.actorID, ActorType: tc.actorType,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			if len(tc.want) == 0 {
				// Nothing matches, so the stream sends nothing until the context ends.
				if batch, recvErr := stream.Receive(); recvErr == nil && len(r.ownIDs(batch.GetRecords())) > 0 {
					t.Fatalf("stream sent %v, want none of the seeded records", batch.GetRecords())
				}
				return
			}
			batch, err := stream.Receive()
			if err != nil {
				t.Fatal(err)
			}
			if got := r.ownIDs(batch.GetRecords()); !slices.Equal(got, slices.Sorted(slices.Values(tc.want))) {
				t.Fatalf("StreamAudit = %v, want %v", got, tc.want)
			}
		})
	}
}
