package service

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
)

func TestOrgRenameRecordsTheNameBeforeAndAfter(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgs := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	if _, err := orgs.UpdateOrg(f.owner, &orgv1.UpdateOrgRequest{OrgId: f.orgID, Name: new("acme-labs")}); err != nil {
		t.Fatal(err)
	}
	updated := recordOf(listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID}), audit.OrgUpdated)
	if updated == nil {
		t.Fatal("no org.updated")
	}
	name := updated.GetChanges()["name"]
	if name.GetBefore().GetStringValue() != membershipOrgName || name.GetAfter().GetStringValue() != "acme-labs" {
		t.Fatalf("name change = %v, want acme to acme-labs", name)
	}
}

func TestUserUpdateRecordsTheProfileBeforeAndAfter(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	users := NewUserServer(f.pool, f.queries, f.machine, configv1.DeploymentMode_DEPLOYMENT_MODE_SELF_HOSTED)
	if _, err := users.UpdateUser(f.owner, &userv1.UpdateUserRequest{
		UserId: f.tenant.ownerID.String(), Name: new("Ada L."),
	}); err != nil {
		t.Fatal(err)
	}
	var row struct {
		Target  string
		Changes []byte
	}
	if err := f.pool.QueryRow(
		t.Context(), "SELECT target_name, changes FROM audit_log WHERE action = $1", audit.UserUpdated,
	).Scan(&row.Target, &row.Changes); err != nil {
		t.Fatal(err)
	}
	var changes map[string]audit.Change
	if err := json.Unmarshal(row.Changes, &changes); err != nil {
		t.Fatal(err)
	}
	if row.Target != auditOwnerEmail {
		t.Fatalf("user.updated target = %q, want %s", row.Target, auditOwnerEmail)
	}
	if want := map[string]audit.Change{
		events.FieldName: {Before: "", After: "Ada L."},
	}; !reflect.DeepEqual(
		changes,
		want,
	) {
		t.Fatalf("user.updated changes = %s, want the name change only", row.Changes)
	}
}

type secretChange struct {
	Before secretVersion `json:"before"`
	After  secretVersion `json:"after"`
}

func TestOverwritingASecretRecordsItsVersionsAndMasksTheValue(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	f.set(t, server, map[string]string{"STRIPE_KEY": "first-value"})
	f.set(t, server, map[string]string{"STRIPE_KEY": stripeValue})
	var raw []byte
	const latest = "SELECT changes FROM audit_log WHERE action = $1 ORDER BY seq DESC LIMIT 1"
	if err := f.pool.QueryRow(t.Context(), latest, audit.SecretSet).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), stripeValue) || strings.Contains(string(raw), "first-value") {
		t.Fatalf("changes = %s, hold a secret value", raw)
	}
	var changes map[string]secretChange
	if err := json.Unmarshal(raw, &changes); err != nil {
		t.Fatal(err)
	}
	got := changes["STRIPE_KEY"]
	want := secretChange{
		Before: secretVersion{Version: 1, Value: audit.Masked}, After: secretVersion{Version: 2, Value: audit.Masked},
	}
	if got != want {
		t.Fatalf("STRIPE_KEY change = %+v, want version 1 to 2, masked", got)
	}
}

func TestATokenRecordNamesTheTokenByID(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	org := genDb.Entity{Type: genDb.EntityTypeOrganization, ID: uuid.MustParse(f.orgID)}
	request := tokenRequest(org, genDb.ScopeRead)
	tokens := NewTokenServer(f.pool, f.queries, f.machine, limits.Defaults())
	if _, err := tokens.CreateToken(f.owner, request); err != nil {
		t.Fatal(err)
	}
	var tokenID uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `SELECT id FROM api_tokens WHERE name = $1`, request.GetName()).
		Scan(&tokenID); err != nil {
		t.Fatal(err)
	}
	created := recordOf(listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID}), audit.TokenCreated)
	if created.GetTarget().GetId() != tokenID.String() {
		t.Fatalf("token.created target = %v, want token %s", created.GetTarget(), tokenID)
	}
}

func TestMembershipRecordsNameTheMemberAndTheirRoles(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	member := o.api.signUp(t, "member")
	o.addOrgMember(t, member)
	o.grantWorkspace(t, member, o.shared)
	if _, err := o.owner.clients.Org.SetOrgMemberRole(t.Context(), &orgv1.SetOrgMemberRoleRequest{
		OrgId: o.orgID, UserId: member.id.String(), Role: orgv1.OrgRole_ORG_ROLE_ADMIN,
	}); err != nil {
		t.Fatal(err)
	}
	email := membershipEmail(member.subject)
	for _, action := range []string{audit.MemberAdded, audit.OrgMemberRoleChanged} {
		var target string
		if err := o.api.pool.QueryRow(
			t.Context(), "SELECT target_name FROM audit_log WHERE action = $1 AND target_id = $2", action, member.id,
		).Scan(&target); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		if target != email {
			t.Fatalf("%s target = %q, want %s", action, target, email)
		}
	}
	var raw []byte
	if err := o.api.pool.QueryRow(
		t.Context(), "SELECT changes->'scopes' FROM audit_log WHERE action = $1", audit.OrgMemberRoleChanged,
	).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var scopes struct {
		Before []string `json:"before"`
		After  []string `json:"after"`
	}
	if err := json.Unmarshal(raw, &scopes); err != nil {
		t.Fatal(err)
	}
	promoted := slices.Contains(scopes.After, genDb.ScopeAdmin) && !slices.Contains(scopes.Before, genDb.ScopeAdmin)
	if !promoted {
		t.Fatalf("scopes change = %s, want admin added", raw)
	}
}

func TestRecordsNameTheirTargetsAsTheyWere(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	f.tenant.workspace(t, testPartial)
	orgs := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	if _, err := orgs.DeleteOrg(f.owner, &orgv1.DeleteOrgRequest{OrgId: f.orgID}); err != nil {
		t.Fatal(err)
	}
	for action, want := range map[string]string{audit.WorkspaceCreated: testPartial, audit.OrgDeleted: membershipOrgName} {
		var name string
		if err := f.pool.QueryRow(
			t.Context(), "SELECT target_name FROM audit_log WHERE action = $1 ORDER BY seq DESC LIMIT 1", action,
		).Scan(&name); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		if name != want {
			t.Fatalf("%s target name = %q, want %q", action, name, want)
		}
	}
}
