package service

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

// scopesFixture is an organization whose member holds the given scopes on the shared workspace and a write
// grant on one of its resources.
type scopesFixture struct {
	*membershipOrg
	member    membershipUser
	workspace uuid.UUID
	resource  uuid.UUID
}

func newScopesFixture(t *testing.T, scopes ...genDb.Scope) *scopesFixture {
	t.Helper()
	o := newMembershipOrg(t)
	f := &scopesFixture{
		membershipOrg: o,
		member:        o.api.signUp(t, "member"),
		workspace:     uuid.MustParse(o.shared),
		resource:      o.sharedResource(t, "service"),
	}
	o.addOrgMember(t, f.member)
	f.grant(t, f.member, genDb.EntityTypeWorkspace, f.workspace, scopes...)
	f.grant(t, f.member, genDb.EntityTypeResource, f.resource, genDb.ScopeWrite)
	return f
}

func (f *scopesFixture) grant(
	t *testing.T, user membershipUser, kind genDb.EntityType, id uuid.UUID, scopes ...genDb.Scope,
) {
	t.Helper()
	grants := make([]genDb.EntityScope, len(scopes))
	for i, scope := range scopes {
		grants[i] = genDb.EntityScope{EntityType: kind, EntityID: id, Scope: scope}
	}
	if err := authz.ApplyRoles(t.Context(), f.api.queries, user.id, grants, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *scopesFixture) set(t *testing.T, caller, target membershipUser, scopes ...genDb.Scope) error {
	t.Helper()
	_, err := caller.clients.Workspace.SetMemberScopes(t.Context(), &workspacev1.SetMemberScopesRequest{
		WorkspaceId: f.shared, UserId: target.id.String(), Scopes: scopes,
	})
	return err
}

func (f *scopesFixture) wantScopes(t *testing.T, kind genDb.EntityType, id uuid.UUID, want ...genDb.Scope) {
	t.Helper()
	rows, err := f.api.queries.GetUserScopesOnEntity(t.Context(), genDb.GetUserScopesOnEntityParams{
		UserID: f.member.id, EntityType: kind, EntityID: id,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]genDb.Scope, len(rows))
	for i, row := range rows {
		got[i] = row.Scope
	}
	slices.Sort(got)
	if !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("%s scopes = %v, want %v", kind, got, want)
	}
}

func (f *scopesFixture) changes(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.api.pool.QueryRow(
		t.Context(), "SELECT count(*) FROM audit_log WHERE action = $1", audit.MemberAccessChanged,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSetMemberScopesChangesOnlyTheWorkspaceScopes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ before, after []genDb.Scope }{
		"lower": {[]genDb.Scope{genDb.ScopeRead, genDb.ScopeWrite, genDb.ScopeAdmin}, []genDb.Scope{genDb.ScopeRead}},
		"raise": {[]genDb.Scope{genDb.ScopeRead}, []genDb.Scope{genDb.ScopeRead, genDb.ScopeWrite, genDb.ScopeAdmin}},
		"swap":  {[]genDb.Scope{genDb.ScopeWrite}, []genDb.Scope{genDb.ScopeRead}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newScopesFixture(t, tc.before...)
			for range 2 {
				if err := f.set(t, f.owner, f.member, tc.after...); err != nil {
					t.Fatal(err)
				}
			}
			f.wantScopes(t, genDb.EntityTypeWorkspace, f.workspace, tc.after...)
			f.wantScopes(t, genDb.EntityTypeResource, f.resource, genDb.ScopeWrite)
			if n := f.changes(t); n != 1 {
				t.Fatalf("%d audit records for one change, want 1", n)
			}
			var raw []byte
			var target uuid.UUID
			if err := f.api.pool.QueryRow(t.Context(),
				"SELECT changes->'scopes', target_id FROM audit_log WHERE action = $1", audit.MemberAccessChanged,
			).Scan(&raw, &target); err != nil {
				t.Fatal(err)
			}
			var change struct {
				Before []genDb.Scope `json:"before"`
				After  []genDb.Scope `json:"after"`
			}
			if err := json.Unmarshal(raw, &change); err != nil {
				t.Fatal(err)
			}
			slices.Sort(change.Before)
			before := slices.Sorted(slices.Values(tc.before))
			if target != f.member.id || !slices.Equal(change.Before, before) || !slices.Equal(change.After, tc.after) {
				t.Fatalf("recorded %+v for %s, want %v to %v for %s", change, target, tc.before, tc.after, f.member.id)
			}
		})
	}
}

func TestAFailedScopeChangeLeavesTheOldAccess(t *testing.T) {
	t.Parallel()
	f := newScopesFixture(t, genDb.ScopeWrite, genDb.ScopeAdmin)
	if _, err := f.api.pool.Exec(t.Context(), `
CREATE FUNCTION refuse_removal() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'refused'; END $$;
CREATE TRIGGER refuse_removal BEFORE DELETE ON user_scopes 
	FOR EACH ROW EXECUTE FUNCTION refuse_removal()`); err != nil {
		t.Fatal(err)
	}
	if err := f.set(t, f.owner, f.member, genDb.ScopeRead); err == nil {
		t.Fatal("a change that could not be saved succeeded")
	}
	f.wantScopes(t, genDb.EntityTypeWorkspace, f.workspace, genDb.ScopeWrite, genDb.ScopeAdmin)
	if n := f.changes(t); n != 0 {
		t.Fatalf("%d audit records for a change that did not happen", n)
	}
}

func TestSetMemberScopesNeedsTheScopesItChanges(t *testing.T) {
	t.Parallel()
	read := []genDb.Scope{genDb.ScopeRead}
	write := []genDb.Scope{genDb.ScopeWrite}
	writer := []genDb.Scope{genDb.ScopeRead, genDb.ScopeWrite}
	lone := []genDb.Scope{genDb.ScopeWrite, genDb.ScopeAdmin}
	all := []genDb.Scope{genDb.ScopeRead, genDb.ScopeWrite, genDb.ScopeAdmin}
	denied := connect.CodePermissionDenied
	for name, tc := range map[string]struct {
		caller, before, after []genDb.Scope
		want                  connect.Code
	}{
		"reader cannot raise":              {read, read, writer, denied},
		"reader cannot keep":               {read, read, read, denied},
		"writer raises to write":           {writer, read, writer, 0},
		"writer cannot grant admin":        {writer, read, all, denied},
		"writer cannot lower":              {writer, writer, read, denied},
		"admin cannot grant what it lacks": {lone, write, read, denied},
		"admin lowers":                     {all, all, read, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newScopesFixture(t, tc.before...)
			caller := f.api.signUp(t, "caller")
			f.addOrgMember(t, caller)
			f.grant(t, caller, genDb.EntityTypeWorkspace, f.workspace, tc.caller...)
			err := f.set(t, caller, f.member, tc.after...)
			if tc.want == 0 {
				if err != nil {
					t.Fatal(err)
				}
				f.wantScopes(t, genDb.EntityTypeWorkspace, f.workspace, tc.after...)
				return
			}
			if codeOf(err) != tc.want {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			f.wantScopes(t, genDb.EntityTypeWorkspace, f.workspace, tc.before...)
		})
	}
}

func TestSetMemberScopesNeedsAWorkspaceMember(t *testing.T) {
	t.Parallel()
	f := newScopesFixture(t)
	if err := f.set(t, f.owner, f.member, genDb.ScopeRead); codeOf(err) != connect.CodeNotFound {
		t.Fatalf("error = %v, want NotFound", err)
	}
	f.wantScopes(t, genDb.EntityTypeWorkspace, f.workspace)
}

func TestConcurrentScopeChangesEndOnOneOfThem(t *testing.T) {
	t.Parallel()
	f := newScopesFixture(t, genDb.ScopeRead)
	var wg sync.WaitGroup
	for _, scope := range []genDb.Scope{genDb.ScopeWrite, genDb.ScopeAdmin} {
		wg.Go(func() {
			if err := f.set(t, f.owner, f.member, scope); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	rows, err := f.api.queries.GetUserScopesOnEntity(t.Context(), genDb.GetUserScopesOnEntityParams{
		UserID: f.member.id, EntityType: genDb.EntityTypeWorkspace, EntityID: f.workspace,
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("scopes = %v, %v, want the scope of one change", rows, err)
	}
}

func TestRemovingAWorkspaceMemberRemovesTheirResourceGrants(t *testing.T) {
	t.Parallel()
	f := newScopesFixture(t, genDb.ScopeRead)
	if _, err := f.owner.clients.Workspace.DeleteMember(t.Context(), &workspacev1.DeleteMemberRequest{
		WorkspaceId: f.shared, UserId: f.member.id.String(),
	}); err != nil {
		t.Fatal(err)
	}
	f.wantScopes(t, genDb.EntityTypeWorkspace, f.workspace)
	f.wantScopes(t, genDb.EntityTypeResource, f.resource)
}
