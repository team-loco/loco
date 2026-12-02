package service

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
)

func TestListAuditActor(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgID := uuid.MustParse(f.orgID)
	ada := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	obrien := uuid.MustParse("00000000-0000-4000-8000-000000000002")
	insert := func(r genDb.InsertAuditRecordParams) string {
		r.OrgID, r.Outcome, r.Changes = &orgID, genDb.AuditOutcomeSucceeded, []byte(`{}`)
		if r.PrincipalType == "" {
			r.PrincipalType, r.CredentialType = genDb.PrincipalTypeSystem, genDb.CredentialTypeNone
		} else {
			r.CredentialType = genDb.CredentialTypeSession
		}
		id, err := f.queries.InsertAuditRecord(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		return id.String()
	}
	secret := insert(genDb.InsertAuditRecordParams{
		Action: audit.SecretSet, PrincipalType: genDb.PrincipalTypeUser, PrincipalID: &ada,
		PrincipalName: "Ada Lovelace", PrincipalEmail: "ada@acme.test", Data: []byte(`{}`),
	})
	member := insert(genDb.InsertAuditRecordParams{
		Action: audit.MemberAdded, PrincipalType: genDb.PrincipalTypeUser, PrincipalID: &obrien,
		PrincipalName: "Conan O'Brien", PrincipalEmail: "ob@acme.test", Data: []byte(`{}`),
	})
	restarted := insert(genDb.InsertAuditRecordParams{Action: audit.ResourceRestarted, Data: []byte(`{}`)})
	user, system := string(genDb.PrincipalTypeUser), string(genDb.PrincipalTypeSystem)
	for name, tc := range map[string]struct {
		req  *auditv1.ListAuditRequest
		want []string
	}{
		"no actor":          {&auditv1.ListAuditRequest{}, []string{secret, member, restarted}},
		"principal ID":      {&auditv1.ListAuditRequest{ActorId: ada.String()}, []string{secret}},
		"another principal": {&auditv1.ListAuditRequest{ActorId: obrien.String()}, []string{member}},
		"unknown principal": {&auditv1.ListAuditRequest{ActorId: uuid.NewString()}, nil},
		"system type":       {&auditv1.ListAuditRequest{ActorType: system}, []string{restarted}},
		"user type":         {&auditv1.ListAuditRequest{ActorType: user}, []string{secret, member}},
		"type without records": {
			&auditv1.ListAuditRequest{ActorType: "agent"}, nil,
		},
		"principal ID and type": {&auditv1.ListAuditRequest{ActorId: ada.String(), ActorType: user}, []string{secret}},
		"principal ID and other type": {
			&auditv1.ListAuditRequest{ActorId: ada.String(), ActorType: system}, nil,
		},
		"principal and action": {
			&auditv1.ListAuditRequest{ActorType: user, Actions: []string{audit.MemberAdded}}, []string{member},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc.req.OrgId = f.orgID
			res, err := f.audit.ListAudit(f.owner, tc.req)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, record := range res.GetRecords() {
				// The fixture's org.created record is none of the three.
				if slices.Contains([]string{secret, member, restarted}, record.GetId()) {
					got = append(got, record.GetId())
				}
			}
			slices.Sort(got)
			slices.Sort(tc.want)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ListAudit = %v, want %v", got, tc.want)
			}
		})
	}
}
