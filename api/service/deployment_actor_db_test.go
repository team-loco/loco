package service

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/validate"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/auth/authtest"
	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/interceptor"
	"github.com/team-loco/loco/api/limits"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/gen/go/loco/plan/v1/planv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/gen/go/loco/resource/v1/resourcev1connect"
	"github.com/team-loco/loco/internal/rpc"
)

func TestDeploymentRequestedByFromCredentials(t *testing.T) {
	t.Parallel()
	for _, method := range []genDb.DeploymentMethod{
		genDb.DeploymentMethodCli, genDb.DeploymentMethodWeb, genDb.DeploymentMethodApiToken,
	} {
		t.Run(string(method), func(t *testing.T) {
			f := newDeployFixture(t)
			seedDeployment(t, f, sameRegionSpec)
			f.prepareApply(t)
			clients, requester := deploymentActorClients(t, f, method)
			resolved, err := clients.Deployment.ResolveImage(t.Context(), &deploymentv1.ResolveImageRequest{
				WorkspaceId: f.workspaceID(t).String(), Image: testPublicImage,
			})
			if err != nil {
				t.Fatal(err)
			}
			if resolved.GetImage() == "" || f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`) != 0 {
				t.Fatal("image resolution did not return an image without deploying")
			}
			commit := &deploymentv1.SourceCommit{Sha: strings.Repeat("a", 40), Dirty: true}
			created, err := clients.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
				ResourceId:    f.resourceID.String(),
				EnvironmentId: f.envID.String(),
				Regions:       []string{testRegion},
				Spec: &deploymentv1.DeploymentSpec{
					Spec: &deploymentv1.DeploymentSpec_Service{Service: imageService()},
				},
				Commit: commit,
			})
			if err != nil {
				t.Fatal(err)
			}
			assertDeploymentActor(t, clients, f.resourceID.String(), created.GetDeploymentId(), requester, commit)

			f.finishRollouts(t)
			_, err = clients.Resource.RestartResource(t.Context(), &resourcev1.RestartResourceRequest{
				ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if count := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`); count != 1 {
				t.Fatalf("restart created deployment rows: count = %d", count)
			}
			assertDeploymentActor(t, clients, f.resourceID.String(), created.GetDeploymentId(), requester, commit)

			f.finishRollouts(t)
			_, err = clients.Resource.ScaleResource(t.Context(), &resourcev1.ScaleResourceRequest{
				ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Replicas: new(int32(2)),
			})
			if err != nil {
				t.Fatal(err)
			}
			active, err := f.queries.GetLiveDeploymentForRegion(
				t.Context(),
				genDb.GetLiveDeploymentForRegionParams{
					ResourceID: f.resourceID, EnvironmentID: f.envID, Region: testRegion,
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			assertDeploymentActor(
				t,
				clients,
				f.resourceID.String(),
				active.Deployment.ID.String(),
				requester,
				commit,
			)

			file := []byte(planFileHeader + applyFileWorker)
			planned, err := clients.Plan.Plan(
				t.Context(),
				&planv1.PlanRequest{File: file, EnvironmentId: f.envID.String()},
			)
			if err != nil {
				t.Fatal(err)
			}
			applied, err := clients.Plan.Apply(t.Context(), &planv1.ApplyRequest{
				File:          file,
				EnvironmentId: f.envID.String(),
				Revision:      planned.GetRevision(),
				Images:        planned.GetImages(),
				Commit:        commit,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(applied.GetDeployments()) != 1 {
				t.Fatalf("deployments = %v", applied.GetDeployments())
			}
			worker, ok := f.resourceByName(t, applyWorker)
			if !ok {
				t.Fatal("worker not created")
			}
			assertDeploymentActor(
				t,
				clients,
				worker.ID.String(),
				applied.GetDeployments()[0].GetDeploymentId(),
				requester,
				commit,
			)

			avatar := "https://example.test/avatar.png"
			query, args := `UPDATE users SET name = 'renamed-user', avatar_url = $2 WHERE id = $1`, []any{
				requester.GetId(),
				avatar,
			}
			if method == genDb.DeploymentMethodApiToken {
				avatar = ""
				query, args = `UPDATE api_tokens SET name = 'renamed-token' WHERE id = $1`, []any{requester.GetId()}
			}
			if _, updateErr := f.pool.Exec(t.Context(), query, args...); updateErr != nil {
				t.Fatal(updateErr)
			}
			renamed := proto.CloneOf(requester)
			renamed.AvatarUrl = avatar
			listed, err := clients.Deployment.ListDeployments(
				t.Context(),
				&deploymentv1.ListDeploymentsRequest{ResourceId: worker.ID.String()},
			)
			if err != nil {
				t.Fatal(err)
			}
			if got := listed.GetDeployments()[0].GetRequestedBy(); !proto.Equal(got, renamed) {
				t.Fatalf("requested by after rename = %v, want the snapshot %v with the current picture", got, renamed)
			}
			environmentListed, err := clients.Deployment.ListDeployments(
				t.Context(),
				&deploymentv1.ListDeploymentsRequest{
					WorkspaceId: f.workspaceID(t).String(), EnvironmentId: f.envID.String(),
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			want := listed.GetDeployments()[0]
			var found bool
			for _, got := range environmentListed.GetDeployments() {
				if got.GetId() == want.GetId() {
					found = true
					if !proto.Equal(got, want) {
						t.Fatalf("environment and resource lists differ: %v / %v", got, want)
					}
				}
			}
			if !found {
				t.Fatalf("environment list omitted deployment %s", want.GetId())
			}
			if method == genDb.DeploymentMethodApiToken {
				return
			}
			if _, deleteErr := f.pool.Exec(
				t.Context(),
				`DELETE FROM users WHERE id = $1`,
				requester.GetId(),
			); deleteErr != nil {
				t.Fatal(deleteErr)
			}
			if got := f.getDeployment(t, want.GetId()).GetRequestedBy(); !proto.Equal(got, requester) {
				t.Fatalf("requested by after the user was deleted = %v, want %v", got, requester)
			}
		})
	}
}

// deploymentActorClients signs in a user named Deployer by method and returns its clients and the
// principal snapshot its deployments name.
func deploymentActorClients(
	t *testing.T,
	f *deployFixture,
	method genDb.DeploymentMethod,
) (*rpc.Clients, *auditv1.PrincipalSnapshot) {
	t.Helper()
	issuer := authtest.NewIssuer(t)
	resolver := openResolver(t, f.pool)
	user, _, err := resolver.Resolve(t.Context(), auth.Identity{
		Issuer:        issuer.URL(),
		Subject:       "deployer",
		Email:         "deployer@example.test",
		EmailVerified: true,
		Name:          "Deployer",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range f.adminScopes(t) {
		if scopeErr := f.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
			UserID: user.ID, EntityType: scope.EntityType, EntityID: scope.EntityID, Scope: scope.Scope,
		}); scopeErr != nil {
			t.Fatal(scopeErr)
		}
	}
	machine := testMachine(f.queries)
	verifier := auth.NewVerifier(http.DefaultClient, []auth.IssuerConfig{{
		Issuer: issuer.URL(), JWKSURL: issuer.URL() + "/.well-known/jwks.json", Audience: "authenticated",
		Claims: auth.ClaimPaths{Subject: "sub", Email: "email", EmailVerified: "email_verified"},
	}})
	server := connect.NewServer(
		interceptor.NewErrorInterceptor(),
		interceptor.NewAuthInterceptor(machine, verifier, resolver, authz.New(f.queries),
			auth.StreamConfig{Interval: time.Minute, Timeout: time.Second},
		).Interceptor(),
		validate.NewServerInterceptor(),
	)
	deploymentv1connect.RegisterDeploymentServiceHandler(server, NewDeploymentServer(
		f.pool,
		f.queries,
		&fakeResolver{
			digest: testDigest,
		},
		testRegistryHost,
		testServiceDefaults(),
		testClusterSilentAfter,
		testMaxPlacementBytes,
		limits.Defaults(),
		nil,
	))
	planv1connect.RegisterPlanServiceHandler(server, newPlanServer(f))
	resourcev1connect.RegisterResourceServiceHandler(
		server,
		NewResourceServer(
			f.pool,
			f.queries,
			testServiceDefaults(),
			testClusterSilentAfter,
			limits.Defaults(),
			nil,
			nil,
			nil,
			BucketConfig{},
		),
	)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	endpoint := httptest.NewServer(mux)
	t.Cleanup(endpoint.Close)

	requester := &auditv1.PrincipalSnapshot{
		Type: string(genDb.PrincipalTypeUser), Id: user.ID.String(), Name: "Deployer", Email: "deployer@example.test",
		CredentialType: string(genDb.CredentialTypeSession),
	}
	token := issuer.Sign("k1", issuer.Claims("deployer", "deployer@example.test", true))
	switch method {
	case genDb.DeploymentMethodCli:
		requester.CredentialType = string(genDb.CredentialTypeCliSession)
		token, _, err = machine.IssueSession(t.Context(), user.ID, netip.Addr{}, "")
	case genDb.DeploymentMethodApiToken:
		var metadata genDb.CreateAPITokenRow
		token, metadata, err = machine.Issue(t.Context(), "deploy-token", user.ID,
			genDb.Entity{Type: genDb.EntityTypeWorkspace, ID: f.workspaceID(t)}, f.adminScopes(t), time.Hour)
		requester = &auditv1.PrincipalSnapshot{
			Type: string(genDb.PrincipalTypeApiToken), Id: metadata.ID.String(), Name: "deploy-token",
			CredentialType: string(genDb.CredentialTypeApiToken), CredentialName: "deploy-token",
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	return rpc.ForHost(endpoint.URL, token), requester
}

func assertDeploymentActor(
	t *testing.T,
	clients *rpc.Clients,
	resource, id string,
	requester *auditv1.PrincipalSnapshot,
	commit *deploymentv1.SourceCommit,
) {
	t.Helper()
	listed, err := clients.Deployment.ListDeployments(
		t.Context(),
		&deploymentv1.ListDeploymentsRequest{
			ResourceId: resource, View: deploymentv1.DeploymentListView_DEPLOYMENT_LIST_VIEW_FULL,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	got := listed.GetDeployments()[0]
	if got.GetId() != id {
		t.Fatalf("newest deployment = %s, want %s", got.GetId(), id)
	}
	if !proto.Equal(got.GetRequestedBy(), requester) || !proto.Equal(got.GetCommit(), commit) {
		t.Fatalf(
			"deployment requested by %v commit %v, want %v and %v",
			got.GetRequestedBy(),
			got.GetCommit(),
			requester,
			commit,
		)
	}
	detail, err := clients.Deployment.GetDeployment(t.Context(), &deploymentv1.GetDeploymentRequest{DeploymentId: id})
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(detail.GetDeployment(), got) {
		t.Fatalf("get and list differ: %v / %v", detail, got)
	}
}
