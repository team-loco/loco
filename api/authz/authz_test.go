package authz_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/authztest"
	"github.com/team-loco/loco/api/db/dbtest"
	queries "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
)

type fakeQueries struct {
	queries.Querier
}

var (
	org2UUID = uuid.MustParse("01890000-0000-0000-0000-000000000012")
	ws2UUID  = uuid.MustParse("01890000-0000-0000-0000-000000000022")
	res1UUID = uuid.MustParse("01890000-0000-0000-0000-000000000031")
	res2UUID = uuid.MustParse("01890000-0000-0000-0000-000000000032")
	res3UUID = uuid.MustParse("01890000-0000-0000-0000-000000000033")
)

func (*fakeQueries) GetUserScopes(_ context.Context, userID uuid.UUID) ([]queries.GetUserScopesRow, error) {
	return authztest.UserScopes(userID)
}

func (*fakeQueries) GetOrganizationIDByWorkspaceID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	if id == authztest.Workspace1 || id == ws2UUID {
		return authztest.Org1, nil
	}
	if id == authztest.Workspace3 {
		return org2UUID, nil
	}
	return uuid.UUID{}, pgx.ErrNoRows
}

func (*fakeQueries) GetWorkspaceOrganizationIDByResourceID(
	_ context.Context,
	id uuid.UUID,
) (queries.GetWorkspaceOrganizationIDByResourceIDRow, error) {
	if id == res1UUID {
		return queries.GetWorkspaceOrganizationIDByResourceIDRow{
			WorkspaceID: authztest.Workspace1,
			OrgID:       authztest.Org1,
		}, nil
	}
	if id == res2UUID {
		return queries.GetWorkspaceOrganizationIDByResourceIDRow{
			WorkspaceID: ws2UUID,
			OrgID:       authztest.Org1,
		}, nil
	}
	if id == res3UUID {
		return queries.GetWorkspaceOrganizationIDByResourceIDRow{
			WorkspaceID: authztest.Workspace3,
			OrgID:       org2UUID,
		}, nil
	}
	return queries.GetWorkspaceOrganizationIDByResourceIDRow{}, pgx.ErrNoRows
}

func grantedScopes(t *testing.T, a *authz.Authorizer, userID uuid.UUID) []queries.EntityScope {
	t.Helper()
	scopes, err := a.UserScopes(t.Context(), userID)
	if err != nil {
		t.Fatalf("user scopes: %v", err)
	}
	return scopes
}

func TestUserPermissions(t *testing.T) {
	const (
		org   = queries.EntityTypeOrganization
		ws    = queries.EntityTypeWorkspace
		res   = queries.EntityTypeResource
		user  = queries.EntityTypeUser
		read  = queries.ScopeRead
		write = queries.ScopeWrite
		admin = queries.ScopeAdmin
	)
	tests := []struct {
		name       string
		user       uuid.UUID
		entityType queries.EntityType
		entityID   uuid.UUID
		scope      queries.Scope
		allowed    bool
	}{
		// User 1 holds read, write and admin on itself only.
		{"user 1 denied org 1 read", authztest.User1, org, authztest.Org1, read, false},
		{"user 1 denied workspace 1 read", authztest.User1, ws, authztest.Workspace1, read, false},
		{"user 1 granted self read", authztest.User1, user, authztest.User1, read, true},
		{"user 1 denied other user read", authztest.User1, user, authztest.User2, read, false},
		// User 2 holds read, write and admin on org 1.
		{"user 2 granted org 1 admin", authztest.User2, org, authztest.Org1, admin, true},
		{"user 2 granted org 1 read", authztest.User2, org, authztest.Org1, read, true},
		{"user 2 granted workspace 2 write via org 1", authztest.User2, ws, ws2UUID, write, true},
		{"user 2 denied workspace 3 read", authztest.User2, ws, authztest.Workspace3, read, false},
		{"user 2 denied org 2 read", authztest.User2, org, org2UUID, read, false},
		{"user 2 granted resource 2 write via org 1", authztest.User2, res, res2UUID, write, true},
		{"user 2 denied resource 3 read", authztest.User2, res, res3UUID, read, false},
		// User 3 holds read and write on org 1.
		{"user 3 granted org 1 read", authztest.User3, org, authztest.Org1, read, true},
		{"user 3 granted org 1 write", authztest.User3, org, authztest.Org1, write, true},
		{"user 3 denied org 1 admin", authztest.User3, org, authztest.Org1, admin, false},
		{"user 3 granted workspace 1 write via org 1", authztest.User3, ws, authztest.Workspace1, write, true},
		{"user 3 granted workspace 2 read via org 1", authztest.User3, ws, ws2UUID, read, true},
		{"user 3 denied workspace 3 read", authztest.User3, ws, authztest.Workspace3, read, false},
		{"user 3 granted resource 1 write via org 1", authztest.User3, res, res1UUID, write, true},
		{"user 3 denied resource 3 read", authztest.User3, res, res3UUID, read, false},
		{"user 3 denied org 2 read", authztest.User3, org, org2UUID, read, false},
		// User 4 holds read on workspace 1.
		{"user 4 granted workspace 1 read", authztest.User4, ws, authztest.Workspace1, read, true},
		{"user 4 denied workspace 1 write", authztest.User4, ws, authztest.Workspace1, write, false},
		{"user 4 denied workspace 1 admin", authztest.User4, ws, authztest.Workspace1, admin, false},
		{"user 4 denied workspace 2 read", authztest.User4, ws, ws2UUID, read, false},
		{"user 4 denied org 1 read", authztest.User4, org, authztest.Org1, read, false},
		{"user 4 granted resource 1 read via workspace 1", authztest.User4, res, res1UUID, read, true},
		{"user 4 denied resource 1 write", authztest.User4, res, res1UUID, write, false},
		{"user 4 denied resource 2 read", authztest.User4, res, res2UUID, read, false},
		// User 5 holds read, write and admin on workspace 3.
		{"user 5 granted workspace 3 read", authztest.User5, ws, authztest.Workspace3, read, true},
		{"user 5 granted workspace 3 write", authztest.User5, ws, authztest.Workspace3, write, true},
		{"user 5 granted workspace 3 admin", authztest.User5, ws, authztest.Workspace3, admin, true},
		{"user 5 denied workspace 1 read", authztest.User5, ws, authztest.Workspace1, read, false},
		{"user 5 denied org 1 read", authztest.User5, org, authztest.Org1, read, false},
		{"user 5 denied org 2 read", authztest.User5, org, org2UUID, read, false},
		{"user 5 denied org 2 admin", authztest.User5, org, org2UUID, admin, false},
		{"user 5 denied org 1 admin", authztest.User5, org, authztest.Org1, admin, false},
		{"user 5 granted resource 3 read via workspace 3", authztest.User5, res, res3UUID, read, true},
		{"user 5 granted resource 3 write via workspace 3", authztest.User5, res, res3UUID, write, true},
		{"user 5 granted resource 3 admin via workspace 3", authztest.User5, res, res3UUID, admin, true},
		{"user 5 denied resource 1 read", authztest.User5, res, res1UUID, read, false},
	}
	a := authz.New(&fakeQueries{})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			granted := grantedScopes(t, a, tt.user)
			err := a.Check(t.Context(), granted, queries.EntityScope{
				EntityType: tt.entityType,
				EntityID:   tt.entityID,
				Scope:      tt.scope,
			})
			if tt.allowed && err != nil {
				t.Errorf("expected no error, got: %v", err)
			}
			if !tt.allowed && !errors.Is(err, authz.ErrInsufficientPermissions) {
				t.Errorf("expected insufficient permissions error, got: %v", err)
			}
		})
	}
}

func TestOrgMemberScopeDoesNotCascade(t *testing.T) {
	a := authz.New(&fakeQueries{})
	granted := []queries.EntityScope{
		{EntityType: queries.EntityTypeOrganization, EntityID: authztest.Org1, Scope: queries.ScopeMember},
	}
	denied := []queries.EntityScope{
		{EntityType: queries.EntityTypeOrganization, EntityID: authztest.Org1, Scope: queries.ScopeRead},
		{EntityType: queries.EntityTypeOrganization, EntityID: org2UUID, Scope: queries.ScopeMember},
		{EntityType: queries.EntityTypeWorkspace, EntityID: authztest.Workspace1, Scope: queries.ScopeRead},
		{EntityType: queries.EntityTypeResource, EntityID: res1UUID, Scope: queries.ScopeRead},
	}
	for _, required := range denied {
		if err := a.Check(t.Context(), granted, required); !errors.Is(err, authz.ErrInsufficientPermissions) {
			t.Errorf("org member got %+v: %v", required, err)
		}
	}
	member := queries.EntityScope{
		EntityType: queries.EntityTypeOrganization,
		EntityID:   authztest.Org1,
		Scope:      queries.ScopeMember,
	}
	if err := a.Check(t.Context(), granted, member); err != nil {
		t.Errorf("org member denied membership: %v", err)
	}
}

func TestEveryOrgScopeImpliesMembership(t *testing.T) {
	a := authz.New(&fakeQueries{})
	member := queries.EntityScope{
		EntityType: queries.EntityTypeOrganization,
		EntityID:   authztest.Org1,
		Scope:      queries.ScopeMember,
	}
	for _, scope := range []queries.Scope{queries.ScopeRead, queries.ScopeWrite, queries.ScopeAdmin} {
		granted := []queries.EntityScope{
			{EntityType: queries.EntityTypeOrganization, EntityID: authztest.Org1, Scope: scope},
		}
		if err := a.Check(t.Context(), granted, member); err != nil {
			t.Errorf("org %s denied membership: %v", scope, err)
		}
	}
	system := []queries.EntityScope{
		{EntityType: queries.EntityTypeSystem, EntityID: uuid.Nil, Scope: queries.ScopeRead},
	}
	ctx, _ := elevated(t, time.Hour)
	if err := a.Check(ctx, system, member); err != nil {
		t.Errorf("elevated system read denied membership: %v", err)
	}
}

// elevated is a request context whose principal is elevated for d, with the organizations its
// checks reach.
func elevated(t *testing.T, d time.Duration) (context.Context, *[]uuid.UUID) {
	t.Helper()
	reached := &[]uuid.UUID{}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		Elevation: &reqctx.Elevation{ID: uuid.New(), EndsAt: time.Now().Add(d)},
	})
	ctx = reqctx.WithReachRecorder(ctx, func(_ context.Context, orgID uuid.UUID) error {
		*reached = append(*reached, orgID)
		return nil
	})
	return ctx, reached
}

func TestSystemRoleNeedsElevationToReachAnOrganization(t *testing.T) {
	a := authz.New(&fakeQueries{})
	granted := []queries.EntityScope{{EntityType: queries.EntityTypeSystem, Scope: queries.ScopeAdmin}}
	expired, _ := elevated(t, -time.Minute)
	for name, ctx := range map[string]context.Context{"not elevated": t.Context(), "expired": expired} {
		for _, required := range []queries.EntityScope{
			{EntityType: queries.EntityTypeOrganization, EntityID: org2UUID, Scope: queries.ScopeRead},
			{EntityType: queries.EntityTypeWorkspace, EntityID: authztest.Workspace1, Scope: queries.ScopeRead},
			{EntityType: queries.EntityTypeResource, EntityID: res1UUID, Scope: queries.ScopeRead},
		} {
			if err := a.Check(ctx, granted, required); !errors.Is(err, authz.ErrElevationRequired) {
				t.Errorf("%s: system admin on %s: got %v, want ErrElevationRequired", name, required.EntityType, err)
			}
		}
		for _, required := range []queries.EntityScope{
			{EntityType: queries.EntityTypeSystem, Scope: queries.ScopeAdmin},
			{EntityType: queries.EntityTypeUser, EntityID: authztest.User1, Scope: queries.ScopeRead},
		} {
			if err := a.Check(ctx, granted, required); err != nil {
				t.Errorf("%s: system admin denied the installation's %s: %v", name, required.EntityType, err)
			}
		}
	}
}

func TestElevatedReachRecordsTheOwningOrganization(t *testing.T) {
	a := authz.New(&fakeQueries{})
	granted := []queries.EntityScope{{EntityType: queries.EntityTypeSystem, Scope: queries.ScopeRead}}
	ctx, reached := elevated(t, time.Hour)
	for _, required := range []queries.EntityScope{
		{EntityType: queries.EntityTypeOrganization, EntityID: org2UUID, Scope: queries.ScopeRead},
		{EntityType: queries.EntityTypeWorkspace, EntityID: authztest.Workspace1, Scope: queries.ScopeRead},
		{EntityType: queries.EntityTypeResource, EntityID: res1UUID, Scope: queries.ScopeRead},
		{EntityType: queries.EntityTypeSystem, Scope: queries.ScopeRead},
	} {
		if err := a.Check(ctx, granted, required); err != nil {
			t.Fatalf("elevated system read on %s: %v", required.EntityType, err)
		}
	}
	if want := []uuid.UUID{org2UUID, authztest.Org1, authztest.Org1}; !slices.Equal(*reached, want) {
		t.Errorf("reached %v, want %v", *reached, want)
	}
	if !reqctx.OperatorAuthority(ctx) {
		t.Error("an elevated reach did not mark operator authority")
	}
}

func TestEntityGrantRecordsNoReach(t *testing.T) {
	a := authz.New(&fakeQueries{})
	granted := []queries.EntityScope{
		{EntityType: queries.EntityTypeSystem, Scope: queries.ScopeAdmin},
		{EntityType: queries.EntityTypeOrganization, EntityID: authztest.Org1, Scope: queries.ScopeRead},
	}
	ctx, reached := elevated(t, time.Hour)
	required := queries.EntityScope{
		EntityType: queries.EntityTypeResource,
		EntityID:   res1UUID,
		Scope:      queries.ScopeRead,
	}
	if err := a.Check(ctx, granted, required); err != nil {
		t.Fatal(err)
	}
	if len(*reached) != 0 {
		t.Errorf("a member's own grant recorded operator reaches %v", *reached)
	}
	if reach, err := a.SystemReach(ctx, granted, required); err != nil || reach {
		t.Errorf("SystemReach = %v, %v; want false for a member's own grant", reach, err)
	}
	if len(*reached) != 0 {
		t.Errorf("SystemReach over a member's own grant recorded operator reaches %v", *reached)
	}
	if reqctx.OperatorAuthority(ctx) {
		t.Error("a member's own grant marked operator authority")
	}
	other := queries.EntityScope{
		EntityType: queries.EntityTypeOrganization,
		EntityID:   org2UUID,
		Scope:      queries.ScopeRead,
	}
	if reach, err := a.SystemReach(ctx, granted, other); err != nil || !reach {
		t.Errorf("SystemReach = %v, %v; want the system scope to reach another organization", reach, err)
	}
	if want := []uuid.UUID{org2UUID}; !slices.Equal(*reached, want) {
		t.Errorf("SystemReach recorded %v, want %v", *reached, want)
	}
}

func TestUnrecordedReachIsRefused(t *testing.T) {
	a := authz.New(&fakeQueries{})
	granted := []queries.EntityScope{{EntityType: queries.EntityTypeSystem, Scope: queries.ScopeRead}}
	ctx, _ := elevated(t, time.Hour)
	failed := errors.New("audit write failed")
	ctx = reqctx.WithReachRecorder(ctx, func(context.Context, uuid.UUID) error { return failed })
	required := queries.EntityScope{
		EntityType: queries.EntityTypeOrganization,
		EntityID:   org2UUID,
		Scope:      queries.ScopeRead,
	}
	if err := a.Check(ctx, granted, required); !errors.Is(err, failed) {
		t.Errorf("got %v, want the recorder's failure", err)
	}
}

// TestSystemRolesCoverEveryEntity checks an elevated system role.
func TestSystemRolesCoverEveryEntity(t *testing.T) {
	a := authz.New(&fakeQueries{})
	entities := []queries.Entity{
		{Type: queries.EntityTypeSystem},
		{Type: queries.EntityTypeOrganization, ID: org2UUID},
		{Type: queries.EntityTypeWorkspace, ID: authztest.Workspace1},
		{Type: queries.EntityTypeResource, ID: res1UUID},
		{Type: queries.EntityTypeUser, ID: authztest.User1},
	}
	held := map[queries.Scope][]queries.Scope{
		queries.ScopeRead:  {queries.ScopeMember, queries.ScopeRead},
		queries.ScopeAdmin: {queries.ScopeMember, queries.ScopeRead, queries.ScopeWrite, queries.ScopeAdmin},
	}
	ctx, _ := elevated(t, time.Hour)
	for role, allowed := range held {
		granted := []queries.EntityScope{{EntityType: queries.EntityTypeSystem, Scope: role}}
		for _, entity := range entities {
			for _, scope := range []queries.Scope{
				queries.ScopeMember, queries.ScopeRead, queries.ScopeWrite, queries.ScopeAdmin,
			} {
				required := queries.EntityScope{EntityType: entity.Type, EntityID: entity.ID, Scope: scope}
				err := a.Check(ctx, granted, required)
				if slices.Contains(allowed, scope) != (err == nil) {
					t.Errorf("system %s on %s %s: %v", role, entity.Type, scope, err)
				}
			}
		}
	}
}

func TestCheckReportsDatabaseFailure(t *testing.T) {
	pool := dbtest.ClosedPool(t)
	a := authz.New(queries.New(pool))
	for _, entityType := range []queries.EntityType{queries.EntityTypeWorkspace, queries.EntityTypeResource} {
		required := queries.EntityScope{EntityType: entityType, EntityID: uuid.New(), Scope: queries.ScopeRead}
		err := a.Check(t.Context(), nil, required)
		if err == nil || errors.Is(err, authz.ErrEntityNotFound) || errors.Is(err, authz.ErrInsufficientPermissions) {
			t.Errorf("%s lookup on a closed pool: got %v, want the database error", entityType, err)
		}
	}
}

func TestReadableWorkspacesReportsAFailedCheck(t *testing.T) {
	a := authz.New(&fakeQueries{})
	errRecorder := errors.New("connection reset")
	ctx, _ := elevated(t, time.Hour)
	ctx = reqctx.WithReachRecorder(ctx, func(context.Context, uuid.UUID) error { return errRecorder })
	granted := []queries.EntityScope{
		{EntityType: queries.EntityTypeSystem, Scope: queries.ScopeRead},
		{EntityType: queries.EntityTypeWorkspace, EntityID: authztest.Workspace1, Scope: queries.ScopeRead},
	}
	all, workspaces, err := a.ReadableWorkspaces(ctx, granted, authztest.Org1)
	if all || workspaces != nil || !errors.Is(err, errRecorder) {
		t.Fatalf("readable workspaces = %t, %v, %v, want the recorder's error alone", all, workspaces, err)
	}
	all, workspaces, err = a.ReadableWorkspaces(t.Context(), granted, authztest.Org1)
	if all || !slices.Equal(workspaces, []uuid.UUID{authztest.Workspace1}) || err != nil {
		t.Fatalf("without an elevation = %t, %v, %v, want workspace 1", all, workspaces, err)
	}
}

func TestReadableEntities(t *testing.T) {
	a := authz.New(nil)
	granted := []queries.EntityScope{
		{EntityType: queries.EntityTypeOrganization, EntityID: authztest.Org1, Scope: queries.ScopeRead},
		{EntityType: queries.EntityTypeOrganization, EntityID: org2UUID, Scope: queries.ScopeAdmin},
		{EntityType: queries.EntityTypeWorkspace, EntityID: authztest.Workspace1, Scope: queries.ScopeRead},
		{EntityType: queries.EntityTypeWorkspace, EntityID: authztest.Workspace3, Scope: queries.ScopeWrite},
		{EntityType: queries.EntityTypeResource, EntityID: res1UUID, Scope: queries.ScopeRead},
		{EntityType: queries.EntityTypeResource, EntityID: uuid.New(), Scope: queries.ScopeMember},
		{EntityType: queries.EntityTypeUser, EntityID: authztest.User1, Scope: queries.ScopeRead},
	}
	got := a.ReadableEntities(granted)
	if got.System || !slices.Equal(got.Organizations, []uuid.UUID{authztest.Org1}) ||
		!slices.Equal(got.Workspaces, []uuid.UUID{authztest.Workspace1}) ||
		!slices.Equal(got.Resources, []uuid.UUID{res1UUID}) {
		t.Fatalf("readable entities = %+v", got)
	}
	for _, scope := range []queries.Scope{queries.ScopeRead, queries.ScopeWrite, queries.ScopeAdmin} {
		entities := a.ReadableEntities([]queries.EntityScope{{EntityType: queries.EntityTypeSystem, Scope: scope}})
		if entities.System != (scope != queries.ScopeWrite) {
			t.Fatalf("system %s: %+v", scope, entities)
		}
	}
	empty := a.ReadableEntities(nil)
	if empty.System || len(empty.Organizations)+len(empty.Workspaces)+len(empty.Resources) != 0 {
		t.Fatalf("empty grants expose entities: %+v", empty)
	}
}
