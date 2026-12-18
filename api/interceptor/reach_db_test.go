package interceptor

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
)

func TestReachRecordsWhileTheRequestHoldsEveryPoolConnection(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	q := genDb.New(pool)
	ctx := t.Context()
	user, err := q.CreateUser(ctx, genDb.CreateUserParams{Email: "operator@reach.test"})
	if err != nil {
		t.Fatal(err)
	}
	if err = q.AddUserScope(ctx, genDb.AddUserScopeParams{
		UserID: user.ID, EntityType: genDb.EntityTypeSystem, EntityID: uuid.Nil, Scope: genDb.ScopeRead,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = q.StartSystemElevation(ctx, genDb.StartSystemElevationParams{
		UserID: user.ID, Reason: "incident 4", Seconds: 3600,
	}); err != nil {
		t.Fatal(err)
	}
	org, err := q.CreateOrganization(ctx, genDb.CreateOrganizationParams{Name: "reached", CreatedBy: &user.ID})
	if err != nil {
		t.Fatal(err)
	}
	config := pool.Config().Copy()
	config.MaxConns = 1
	requests, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(requests.Close)

	i := (&authInterceptor{}).Elevations(requests, pool)
	ctx, err = i.elevate(ctx, reqctx.Principal{
		UserID:    user.ID,
		ActorType: genDb.DeploymentActorTypeUser,
		Scopes:    []genDb.EntityScope{{EntityType: genDb.EntityTypeSystem, Scope: genDb.ScopeRead}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The request holds the only connection of its pool while it reaches the organization.
	tx, err := requests.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	reachCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err = reqctx.ReachOrg(reachCtx, org.ID); err != nil {
		t.Fatalf("record a reach while the request holds every connection: %v", err)
	}
}
