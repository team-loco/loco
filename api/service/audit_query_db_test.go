package service

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
)

func TestListAuditQuery(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgID := uuid.MustParse(f.orgID)
	ada := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	obrien := uuid.MustParse("00000000-0000-4000-8000-000000000002")
	domainID := uuid.MustParse("00000000-0000-4000-8000-000000000003")
	requestID := "11111111-1111-4111-8111-111111111111"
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
		PrincipalName: "Ada Lovelace", PrincipalEmail: "ada@acme.test", RequestID: &requestID,
		Data: []byte(`{"names": ["DB_URL", "100%_off"]}`),
	})
	domain := insert(genDb.InsertAuditRecordParams{
		Action: audit.DomainCreated, TargetType: new(events.SubjectDomain), TargetID: &domainID,
		Data: []byte(`{"domain": "shop.example.com"}`),
	})
	member := insert(genDb.InsertAuditRecordParams{
		Action: audit.MemberAdded, PrincipalType: genDb.PrincipalTypeUser, PrincipalID: &obrien,
		PrincipalName: `O'Brien \ "Q"`, PrincipalEmail: "ob@acme.test",
		TargetType: new(events.SubjectUser), TargetID: &ada, TargetName: "ada@acme.test", Data: []byte(`{}`),
	})
	restarted := insert(genDb.InsertAuditRecordParams{
		Action: audit.ResourceRestarted, Data: []byte(`{"name": "a_b"}`),
	})
	updated := insert(genDb.InsertAuditRecordParams{
		Action: audit.ResourceUpdated, Data: []byte(`{"name": "aXb"}`),
	})
	for query, want := range map[string][]string{
		"":                                  {secret, domain, member, restarted, updated},
		"ada":                               {secret, member},
		"LOVELACE":                          {secret},
		"@actor:ada*":                       {secret},
		"@actor:ADA@ACME.TEST":              {secret},
		"@actor:ada":                        nil,
		"@actor:" + ada.String():            {secret},
		"@target:ada@acme.test":             {member},
		"@target:" + ada.String():           {member},
		"@target:" + domainID.String():      {domain},
		"@target:shop.example.com":          {domain},
		"@target:db_url":                    {secret},
		"shop":                              {domain},
		"db_url":                            {secret},
		"%":                                 {secret},
		"100%":                              {secret},
		"_":                                 {secret, restarted},
		"a_b":                               {restarted},
		"@target:a_b*":                      {restarted},
		`"O'Brien"`:                         {member},
		`\`:                                 {member},
		`"\\ \"Q\""`:                        {member},
		"@actor:o'brien*":                   {member},
		"SECRET":                            {secret},
		"@type:resource.*":                  {restarted, updated},
		"-@type:resource.*":                 {secret, domain, member},
		"@type:Resource.*":                  nil,
		"@type:resource.%":                  nil,
		"@actor_type:system":                {domain, restarted, updated},
		"@actor_type:user -@actor:ada*":     {member},
		"@outcome:succeeded":                {secret, domain, member, restarted, updated},
		"@outcome:denied":                   nil,
		requestID:                           {secret},
		"@request:" + requestID:             {secret},
		requestID[:8]:                       nil,
		"-@target:ada*":                     {secret, domain, restarted, updated},
		"-@request:" + requestID:            {domain, member, restarted, updated},
		"ada OR shop":                       {secret, domain, member},
		"-(ada OR @actor_type:api_token)":   {domain, restarted, updated},
		`"'; DROP TABLE audit_log; --"`:     nil,
		`@target:"x' OR '1'='1"`:            nil,
		`@actor:"\\" OR @target:"%" -"_"`:   nil,
		"@type:" + audit.SecretSet + " ada": {secret},
	} {
		// The fixture's org.created record stays out of every result.
		scoped := "-@type:" + audit.OrgCreated
		if query != "" {
			scoped += " (" + query + ")"
		}
		res, err := f.audit.ListAudit(f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID, Query: scoped})
		if err != nil {
			t.Errorf("ListAudit(%q): %v", query, err)
			continue
		}
		var got []string
		for _, record := range res.GetRecords() {
			got = append(got, record.GetId())
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("ListAudit(%q) = %v, want %v", query, got, want)
		}
	}
	all, err := f.audit.ListAudit(f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID})
	if err != nil || len(all.GetRecords()) != 6 {
		t.Fatalf("records after the injection-shaped queries = %v, %v", all, err)
	}
}
