package interceptor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/tvm"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	"github.com/team-loco/loco/internal/bearer"
)

const deniedOrgName = "acme"

// renameThenRefuse renames the organization in a transaction, then refuses the caller inside it.
type renameThenRefuse struct {
	orgv1connect.UnimplementedOrgServiceHandler
	pool *pgxpool.Pool
}

func (h renameThenRefuse) UpdateOrg(
	ctx context.Context,
	req *orgv1.UpdateOrgRequest,
) (*orgv1.UpdateOrgResponse, error) {
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		orgID := uuid.MustParse(req.GetOrgId())
		if _, err := tx.Exec(ctx, `UPDATE organizations SET name = 'renamed' WHERE id = $1`, orgID); err != nil {
			return err
		}
		err := authz.New(genDb.New(tx)).Check(ctx, nil, genDb.EntityScope{
			EntityType: genDb.EntityTypeOrganization, EntityID: orgID, Scope: genDb.ScopeWrite,
		})
		return connect.NewError(connect.CodePermissionDenied, "permission denied").WithCause(err)
	})
	return nil, err
}

func TestDeniedRecordSurvivesTheRefusedTransaction(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	owner, err := queries.CreateUser(t.Context(), genDb.CreateUserParams{Email: "ada@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	org, err := queries.CreateOrg(t.Context(), genDb.CreateOrgParams{Name: deniedOrgName, CreatedBy: new(owner.ID)})
	if err != nil {
		t.Fatal(err)
	}
	caller, err := queries.CreateUser(t.Context(), genDb.CreateUserParams{Email: "eve@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	machine := tvm.NewVendingMachine(queries, tvm.Config{
		MaxAPITokenDuration: time.Hour, SessionAccessTokenDuration: time.Hour,
		SessionRefreshTokenDuration: time.Hour, LastUsedUpdateInterval: time.Minute,
	})
	token, _, err := machine.IssueSession(t.Context(), caller.ID, netip.Addr{}, "")
	if err != nil {
		t.Fatal(err)
	}
	server := connect.NewServer(
		NewContextInterceptor(0).Interceptor(),
		NewAuthInterceptor(machine, auth.NewVerifier(http.DefaultClient, nil), nil, authz.New(queries),
			auth.StreamConfig{Interval: time.Minute, Timeout: time.Second}).Interceptor(),
		NewDeniedInterceptor(pool),
	)
	orgv1connect.RegisterOrgServiceHandler(server, renameThenRefuse{pool: pool})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	endpoint := httptest.NewServer(mux)
	t.Cleanup(endpoint.Close)
	client := orgv1connect.NewOrgServiceClient(
		connect.NewClient(connecthttp.NewTransport(endpoint.Client(), endpoint.URL)),
	)
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("Authorization", bearer.Header(token))

	_, err = client.UpdateOrg(ctx, &orgv1.UpdateOrgRequest{OrgId: org.ID.String(), Name: new("renamed")})
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("UpdateOrg = %v, want PermissionDenied", err)
	}
	var name string
	if err = pool.QueryRow(t.Context(), `SELECT name FROM organizations WHERE id = $1`, org.ID).
		Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != deniedOrgName {
		t.Fatalf("organization name = %q, want the rename rolled back", name)
	}
	var action, targetName string
	var principalID uuid.UUID
	if err = pool.QueryRow(t.Context(), `
SELECT action, target_name, principal_id FROM audit_log WHERE outcome = 'denied' AND org_id = $1`, org.ID,
	).Scan(&action, &targetName, &principalID); err != nil {
		t.Fatalf("denied record: %v", err)
	}
	if action != "org.updated" || principalID != caller.ID {
		t.Fatalf("denied record = %s by %s, want org.updated by %s", action, principalID, caller.ID)
	}
	if targetName != deniedOrgName {
		t.Fatalf("denied target name = %q, want %q", targetName, deniedOrgName)
	}
}
