package rpc

import (
	"context"
	"net/http"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	"github.com/team-loco/loco/gen/go/loco/audit/v1/auditv1connect"
	"github.com/team-loco/loco/gen/go/loco/auth/v1/authv1connect"
	"github.com/team-loco/loco/gen/go/loco/build/v1/buildv1connect"
	"github.com/team-loco/loco/gen/go/loco/cluster/v1/clusterv1connect"
	"github.com/team-loco/loco/gen/go/loco/config/v1/configv1connect"
	"github.com/team-loco/loco/gen/go/loco/database/v1/databasev1connect"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
	"github.com/team-loco/loco/gen/go/loco/domain/v1/domainv1connect"
	"github.com/team-loco/loco/gen/go/loco/environment/v1/environmentv1connect"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	"github.com/team-loco/loco/gen/go/loco/github/v1/githubv1connect"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	"github.com/team-loco/loco/gen/go/loco/plan/v1/planv1connect"
	"github.com/team-loco/loco/gen/go/loco/preview/v1/previewv1connect"
	"github.com/team-loco/loco/gen/go/loco/resource/v1/resourcev1connect"
	"github.com/team-loco/loco/gen/go/loco/secret/v1/secretv1connect"
	"github.com/team-loco/loco/gen/go/loco/token/v1/tokenv1connect"
	"github.com/team-loco/loco/gen/go/loco/user/v1/userv1connect"
	"github.com/team-loco/loco/gen/go/loco/webhook/v1/webhookv1connect"
	"github.com/team-loco/loco/gen/go/loco/workspace/v1/workspacev1connect"
	"github.com/team-loco/loco/internal/bearer"
)

type Clients struct {
	ClusterAdmin       clusterv1connect.ClusterAdminServiceClient
	RegionAdmin        clusterv1connect.RegionAdminServiceClient
	SystemRole         adminv1connect.SystemRoleServiceClient
	Agent              agentv1connect.AgentServiceClient
	Auth               authv1connect.AuthServiceClient
	Build              buildv1connect.BuildServiceClient
	Config             configv1connect.ConfigServiceClient
	Deployment         deploymentv1connect.DeploymentServiceClient
	Domain             domainv1connect.DomainServiceClient
	Environment        environmentv1connect.EnvironmentServiceClient
	Database           databasev1connect.DatabaseServiceClient
	Preview            previewv1connect.PreviewServiceClient
	Event              eventv1connect.EventServiceClient
	GitHub             githubv1connect.GitHubServiceClient
	EventAdmin         adminv1connect.EventAdminServiceClient
	AuditAdmin         adminv1connect.AuditAdminServiceClient
	Audit              auditv1connect.AuditServiceClient
	Org                orgv1connect.OrgServiceClient
	OrgAdmin           adminv1connect.OrgAdminServiceClient
	Plan               planv1connect.PlanServiceClient
	Resource           resourcev1connect.ResourceServiceClient
	Secret             secretv1connect.SecretServiceClient
	SecretAdmin        adminv1connect.SecretAdminServiceClient
	StorageAdmin       adminv1connect.StorageAdminServiceClient
	Token              tokenv1connect.TokenServiceClient
	User               userv1connect.UserServiceClient
	UserAdmin          adminv1connect.UserAdminServiceClient
	Webhook            webhookv1connect.WebhookServiceClient
	Workspace          workspacev1connect.WorkspaceServiceClient
	ObservabilityAdmin adminv1connect.ObservabilityAdminServiceClient
	Observability      observabilityv1connect.ObservabilityServiceClient
}

// A dead connection, and every stream on it, ends within the sum of these two.
const (
	pingAfter   = 30 * time.Second
	pingTimeout = 15 * time.Second
)

// NewHTTPClient creates an HTTP client with HTTP/2 support that reads HTTP_PROXY, HTTPS_PROXY and NO_PROXY.
func NewHTTPClient() *http.Client {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	return &http.Client{Transport: &http.Transport{
		Proxy:     http.ProxyFromEnvironment,
		Protocols: protocols,
		HTTP2:     &http.HTTP2Config{SendPingTimeout: pingAfter, PingTimeout: pingTimeout},
	}}
}

var defaultHTTPClient = NewHTTPClient()

func ForHost(host, token string) *Clients {
	return NewHTTPClients(defaultHTTPClient, host, token)
}

func NewHTTPClients(httpClient *http.Client, host, token string) *Clients {
	return newHTTPClients(httpClient, host, BearerInterceptor(token))
}

// ForLogin is ForHost for a login whose token changes while the clients are in use.
func ForLogin(host string, tokens TokenSource) *Clients {
	return newHTTPClients(defaultHTTPClient, host, loginInterceptor(tokens))
}

func newHTTPClients(httpClient *http.Client, host string, credentials connect.ClientInterceptor) *Clients {
	transport := connecthttp.NewTransport(httpClient, host)
	return NewClients(connect.NewClient(transport, credentials, RequestIDInterceptor))
}

func NewClients(connectClient *connect.Client) *Clients {
	return &Clients{
		ClusterAdmin:       clusterv1connect.NewClusterAdminServiceClient(connectClient),
		RegionAdmin:        clusterv1connect.NewRegionAdminServiceClient(connectClient),
		SystemRole:         adminv1connect.NewSystemRoleServiceClient(connectClient),
		Agent:              agentv1connect.NewAgentServiceClient(connectClient),
		Auth:               authv1connect.NewAuthServiceClient(connectClient),
		Build:              buildv1connect.NewBuildServiceClient(connectClient),
		Config:             configv1connect.NewConfigServiceClient(connectClient),
		Deployment:         deploymentv1connect.NewDeploymentServiceClient(connectClient),
		Domain:             domainv1connect.NewDomainServiceClient(connectClient),
		Environment:        environmentv1connect.NewEnvironmentServiceClient(connectClient),
		Database:           databasev1connect.NewDatabaseServiceClient(connectClient),
		Preview:            previewv1connect.NewPreviewServiceClient(connectClient),
		Event:              eventv1connect.NewEventServiceClient(connectClient),
		GitHub:             githubv1connect.NewGitHubServiceClient(connectClient),
		EventAdmin:         adminv1connect.NewEventAdminServiceClient(connectClient),
		Audit:              auditv1connect.NewAuditServiceClient(connectClient),
		AuditAdmin:         adminv1connect.NewAuditAdminServiceClient(connectClient),
		Org:                orgv1connect.NewOrgServiceClient(connectClient),
		OrgAdmin:           adminv1connect.NewOrgAdminServiceClient(connectClient),
		Plan:               planv1connect.NewPlanServiceClient(connectClient),
		Resource:           resourcev1connect.NewResourceServiceClient(connectClient),
		Secret:             secretv1connect.NewSecretServiceClient(connectClient),
		SecretAdmin:        adminv1connect.NewSecretAdminServiceClient(connectClient),
		StorageAdmin:       adminv1connect.NewStorageAdminServiceClient(connectClient),
		Token:              tokenv1connect.NewTokenServiceClient(connectClient),
		User:               userv1connect.NewUserServiceClient(connectClient),
		UserAdmin:          adminv1connect.NewUserAdminServiceClient(connectClient),
		Webhook:            webhookv1connect.NewWebhookServiceClient(connectClient),
		Workspace:          workspacev1connect.NewWorkspaceServiceClient(connectClient),
		ObservabilityAdmin: adminv1connect.NewObservabilityAdminServiceClient(connectClient),
		Observability:      observabilityv1connect.NewObservabilityServiceClient(connectClient),
	}
}

// UserAgentInterceptor sets the User-Agent header of every request.
func UserAgentInterceptor(agent string) connect.ClientInterceptor {
	return func(next connect.ClientFunc) connect.ClientFunc {
		return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
			info, ok := connect.CallInfoForClientContext(ctx)
			if !ok {
				ctx, info = connect.NewClientContext(ctx)
			}
			info.RequestHeader().Set("User-Agent", agent)
			return next(ctx, spec)
		}
	}
}

func BearerInterceptor(token string) connect.ClientInterceptor {
	return func(next connect.ClientFunc) connect.ClientFunc {
		return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
			if token != "" {
				ctx = withBearer(ctx, token)
			}
			return next(ctx, spec)
		}
	}
}

func withBearer(ctx context.Context, token string) context.Context {
	info, ok := connect.CallInfoForClientContext(ctx)
	if !ok {
		ctx, info = connect.NewClientContext(ctx)
	}
	info.RequestHeader().Set("Authorization", bearer.Header(token))
	return ctx
}
