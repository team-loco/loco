package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/validate"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/auth/authtest"
	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/interceptor"
	"github.com/team-loco/loco/api/limits"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpc"
)

const otherResourceName = "other"

type deniedRecord struct {
	Action          string
	TargetType      string
	TargetID        uuid.UUID
	TargetName      string
	OutcomeReason   string
	RepeatCount     int32
	PrincipalID     uuid.UUID
	CredentialType  genDb.CredentialType
	OrgID           uuid.UUID
	ResourceID      uuid.UUID
	ActedAsOperator bool
	HasClientIP     bool
	HasUserAgent    bool
}

func deniedRecords(t *testing.T, f *deployFixture) []deniedRecord {
	t.Helper()
	rows, err := f.pool.Query(t.Context(), `
SELECT action, COALESCE(target_type, '') AS target_type, COALESCE(target_id, $1) AS target_id, target_name,
    COALESCE(outcome_reason, '') AS outcome_reason, repeat_count, principal_id, credential_type,
    COALESCE(org_id, $1) AS org_id, COALESCE(resource_id, $1) AS resource_id, acted_as_operator,
    client_ip IS NOT NULL AS has_client_ip, user_agent <> '' AS has_user_agent
FROM audit_log WHERE outcome = 'denied' ORDER BY seq`, uuid.Nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := pgx.CollectRows(rows, pgx.RowToStructByName[deniedRecord])
	if err != nil {
		t.Fatal(err)
	}
	return records
}

// viewerDeploymentClient is a deployment client for a CLI session of a user who reads the
// fixture's resource, through the API's interceptor chain.
func viewerDeploymentClient(t *testing.T, f *deployFixture) (deploymentv1connect.DeploymentServiceClient, uuid.UUID) {
	t.Helper()
	issuer := authtest.NewIssuer(t)
	resolver := openResolver(t, f.pool)
	viewer, _, err := resolver.Resolve(t.Context(), auth.Identity{
		Issuer: issuer.URL(), Subject: "viewer", Email: "viewer@example.test", EmailVerified: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
		UserID: viewer.ID, EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeRead,
	}); err != nil {
		t.Fatal(err)
	}
	machine := testMachine(f.queries)
	server := connect.NewServer(
		interceptor.NewErrorInterceptor(),
		interceptor.NewContextInterceptor(0).Interceptor(),
		interceptor.NewAuthInterceptor(machine, auth.NewVerifier(http.DefaultClient, nil), resolver,
			authz.New(f.queries), auth.StreamConfig{Interval: time.Minute, Timeout: time.Second},
		).Interceptor(),
		interceptor.NewDeniedInterceptor(f.pool),
		validate.NewServerInterceptor(),
	)
	deploymentv1connect.RegisterDeploymentServiceHandler(server, NewDeploymentServer(
		f.pool, f.queries, nil, "", nil, testServiceDefaults(), testClusterSilentAfter, testMaxPlacementBytes,
		limits.Defaults(), nil,
	))
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	endpoint := httptest.NewServer(mux)
	t.Cleanup(endpoint.Close)
	token, _, err := machine.IssueSession(t.Context(), viewer.ID, netip.Addr{}, "")
	if err != nil {
		t.Fatal(err)
	}
	return rpc.ForHost(endpoint.URL, token).Deployment, viewer.ID
}

func TestDeniedCancelIsRecordedOnceAMinute(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	deploymentID, err := f.deploy(t.Context(), staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	otherResource := f.tenant.resource(t, f.workspaceID(t), otherResourceName, &resourcev1.ServiceSpec{})
	otherDeployment := f.deploymentOf(t, otherResource)
	client, viewerID := viewerDeploymentClient(t, f)
	cancel := func(id uuid.UUID) error {
		_, cancelErr := client.CancelDeployment(t.Context(), &deploymentv1.CancelDeploymentRequest{
			DeploymentId: id.String(),
		})
		return cancelErr
	}

	if err = cancel(deploymentID); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("viewer cancel = %v, want PermissionDenied", err)
	}
	records := deniedRecords(t, f)
	if len(records) != 1 {
		t.Fatalf("denied records = %d, want 1", len(records))
	}
	want := deniedRecord{
		Action:     "loco.deployment.v1.DeploymentService/CancelDeployment",
		TargetType: string(genDb.EntityTypeResource), TargetID: f.resourceID, TargetName: planSvc,
		OutcomeReason: "requires resource:write", RepeatCount: 1,
		PrincipalID: viewerID, CredentialType: genDb.CredentialTypeCliSession,
		OrgID: f.tenant.orgID, ResourceID: f.resourceID, HasClientIP: true, HasUserAgent: true,
	}
	if records[0] != want {
		t.Fatalf("denied record = %+v, want %+v", records[0], want)
	}
	if status := f.deploymentStatus(t, deploymentID); status != genDb.DeploymentStatusDeploying {
		t.Fatalf("deployment status = %s, want it still deploying", status)
	}
	if n := f.count(t, `SELECT count(*) FROM audit_log WHERE outcome = 'succeeded' AND resource_id = $1
AND action = 'deployment.cancel_requested'`); n != 0 {
		t.Fatalf("succeeded cancel records = %d", n)
	}

	for range 10 {
		if err = cancel(deploymentID); connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("repeated viewer cancel = %v, want PermissionDenied", err)
		}
	}
	want.RepeatCount = 11
	if records = deniedRecords(t, f); !slices.Equal(records, []deniedRecord{want}) {
		t.Fatalf("denied records after repeats = %+v, want %+v", records, want)
	}

	// The viewer cannot read the other resource, so its deployment answers as missing.
	if err = cancel(otherDeployment); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("cancel on an unreadable resource = %v, want NotFound", err)
	}
	other := want
	other.TargetID, other.ResourceID, other.TargetName = otherResource, otherResource, otherResourceName
	other.RepeatCount = 1
	if records = deniedRecords(t, f); !slices.Equal(records, []deniedRecord{want, other}) {
		t.Fatalf("denied records after another target = %+v, want %+v", records, []deniedRecord{want, other})
	}

	_, err = client.GetDeployment(t.Context(), &deploymentv1.GetDeploymentRequest{
		DeploymentId: otherDeployment.String(),
	})
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("read on an unreadable resource = %v, want NotFound", err)
	}
	if records = deniedRecords(t, f); len(records) != 2 {
		t.Fatalf("denied records after a denied read = %d, want 2", len(records))
	}
}

// deploymentOf records a deploying deployment of resourceID.
func (f *deployFixture) deploymentOf(t *testing.T, resourceID uuid.UUID) uuid.UUID {
	t.Helper()
	params := f.paramsFor(f.clusterID)
	params.ResourceID = resourceID
	var id uuid.UUID
	err := withTx(context.Background(), f.pool, func(qtx *genDb.Queries) error {
		counts, err := f.counts(context.Background(), qtx)
		if err != nil {
			return err
		}
		id, err = recordTestDeployment(context.Background(), qtx, counts, params, staticSpec)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}
