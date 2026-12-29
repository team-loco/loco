package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/team-loco/loco/internal/contextcause"
	"github.com/team-loco/loco/internal/otelsetup"

	charmLog "charm.land/log/v2"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	connectcors "connectrpc.com/cors"
	"connectrpc.com/grpcreflect/v2"
	"connectrpc.com/validate"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/rs/cors"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/team-loco/loco/api/alerts"
	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/bucketstorage"
	"github.com/team-loco/loco/api/db"
	"github.com/team-loco/loco/api/dnsrecords"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/interceptor"
	"github.com/team-loco/loco/api/migrations"
	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/api/pkg/imageresolver"
	"github.com/team-loco/loco/api/pkg/pgnotify"
	"github.com/team-loco/loco/api/pkg/registrytoken"
	"github.com/team-loco/loco/api/pkg/transit"
	"github.com/team-loco/loco/api/service"
	"github.com/team-loco/loco/api/storemetrics"
	"github.com/team-loco/loco/api/sweepers"
	"github.com/team-loco/loco/api/tvm"
	"github.com/team-loco/loco/api/webhooks"
	"github.com/team-loco/loco/gen/go/loco/activity/v1/activityv1connect"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	"github.com/team-loco/loco/gen/go/loco/audit/v1/auditv1connect"
	"github.com/team-loco/loco/gen/go/loco/auth/v1/authv1connect"
	"github.com/team-loco/loco/gen/go/loco/build/v1/buildv1connect"
	"github.com/team-loco/loco/gen/go/loco/cluster/v1/clusterv1connect"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/gen/go/loco/config/v1/configv1connect"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
	"github.com/team-loco/loco/gen/go/loco/domain/v1/domainv1connect"
	environmentv1connect "github.com/team-loco/loco/gen/go/loco/environment/v1/environmentv1connect"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	"github.com/team-loco/loco/gen/go/loco/github/v1/githubv1connect"
	"github.com/team-loco/loco/gen/go/loco/ingest/v1/ingestv1connect"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	planv1connect "github.com/team-loco/loco/gen/go/loco/plan/v1/planv1connect"
	"github.com/team-loco/loco/gen/go/loco/preview/v1/previewv1connect"
	"github.com/team-loco/loco/gen/go/loco/registry/v1/registryv1connect"
	"github.com/team-loco/loco/gen/go/loco/resource/v1/resourcev1connect"
	"github.com/team-loco/loco/gen/go/loco/secret/v1/secretv1connect"
	"github.com/team-loco/loco/gen/go/loco/token/v1/tokenv1connect"
	"github.com/team-loco/loco/gen/go/loco/user/v1/userv1connect"
	"github.com/team-loco/loco/gen/go/loco/webhook/v1/webhookv1connect"
	"github.com/team-loco/loco/gen/go/loco/workspace/v1/workspacev1connect"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/ingesttoken"
)

const (
	envProduction = "PRODUCTION"

	// rpcTimeout is the deadline of each unary RPC; streams have none.
	rpcTimeout = 30 * time.Second
	// shutdownDrainTimeout is how long shutdown waits for open requests and running jobs.
	shutdownDrainTimeout = 30 * time.Second
	// placementPollInterval, activityPollInterval and recordPollInterval are how often agent streams recheck
	// placements and their sync generation, deployment watches activity, and event and audit streams their
	// records, in case a notification was missed.
	placementPollInterval = time.Minute
	activityPollInterval  = 30 * time.Second
	recordPollInterval    = 30 * time.Second
)

var version string

func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func withCORS(allowedOrigins []string, allowLoopback bool) func(http.Handler) http.Handler {
	exposedHeaders := append(connectcors.ExposedHeaders(), "x-loco-request-id")
	opts := cors.Options{
		AllowedOrigins:   allowedOrigins,
		AllowedMethods:   connectcors.AllowedMethods(),
		AllowedHeaders:   append(connectcors.AllowedHeaders(), "Authorization"),
		ExposedHeaders:   exposedHeaders,
		AllowCredentials: true,
	}
	if allowLoopback {
		opts.AllowOriginFunc = func(origin string) bool {
			return slices.Contains(allowedOrigins, origin) || isLoopbackOrigin(origin)
		}
	}
	return func(h http.Handler) http.Handler {
		middleware := cors.New(opts)
		return middleware.Handler(h)
	}
}

func newPprofServer(addr string) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
}

func newOutboundHTTPClient() *http.Client {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		base = &http.Transport{}
	}
	transport := base.Clone()
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.Protocols.SetHTTP2(true)
	traced := otelhttp.NewTransport(transport)
	return &http.Client{Transport: traced, Timeout: 15 * time.Second}
}

func serve(server *http.Server) error {
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		os.Exit(1)
	}
}

// run logs the error it returns.
func run() (err error) {
	ac := newAPIConfig()

	defer func() {
		if err != nil {
			slog.Error("loco api failed", "error", err)
		}
	}()
	handler := otelsetup.LogHandler(getLoggerHandler(ac), requestLogAttrs)
	logger := slog.New(handler)
	slog.SetDefault(logger)
	slog.Info("starting loco api", "version", ac.Version)

	tracerProvider, err := startTracing(context.Background(), ac.TracingEnabled, ac.Version)
	if err != nil {
		return err
	}
	defer stopTracing(tracerProvider)
	meterProvider, err := startMetrics(context.Background(), ac.MetricsEnabled, ac.Version)
	if err != nil {
		return err
	}
	defer stopMetrics(meterProvider)
	storeMetrics, err := startStoreMetrics(context.Background(), ac.MetricsEnabled)
	if err != nil {
		return err
	}
	defer stopStoreMetrics(storeMetrics)

	if err = migrations.Up(context.Background(), ac.Database.URL); err != nil {
		return err
	}
	pool, err := db.NewPool(context.Background(), ac.Database, apiMeters(meterProvider))
	if err != nil {
		return err
	}
	defer pool.Close()
	reachPool, err := db.NewPool(context.Background(), reachPoolConfig(ac.Database), noop.NewMeterProvider())
	if err != nil {
		return err
	}
	defer reachPool.Close()
	sessionPool, err := db.NewSessionPool(
		context.Background(), ac.DatabaseListenConfig, service.PullRequestPreviewWorkers,
	)
	if err != nil {
		return err
	}
	defer sessionPool.Close()
	if err = migrations.UpRiver(context.Background(), sessionPool); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var clickhouse *chClient.Client
	if ac.ClickHouse.URL == "" {
		slog.Warn("CLICKHOUSE_URL is not set; logs, metrics and traces are unavailable")
	} else {
		cfg := ac.ClickHouse
		clickhouse, err = chClient.NewClient(cfg.URL, cfg.Database, cfg.MaxConns, cfg.QueryTimeout)
		if err != nil {
			return fmt.Errorf("connect to clickhouse: %w", err)
		}
		defer clickhouse.Close()
	}

	d, err := newDeps(ctx, ac, pool, sessionPool, clickhouse, telemetry{
		meter:  meterProvider,
		stores: storeMetrics,
	})
	if err != nil {
		return err
	}
	d.reaches = reachPool
	// stopJobs ends running jobs within the soft stop timeout; the signal context would cancel them.
	if err = d.jobs.Start(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("start job queue: %w", err)
	}
	defer stopJobs(d.jobs)
	baseServer, authenticatedServer, err := newRPCServers(ctx, ac, d, apiMeters(meterProvider))
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	registerHandlers(mux, baseServer, authenticatedServer, d)
	mountRPCServers(mux, baseServer, authenticatedServer)
	mountOpenAPI(mux, ac.Version)

	var background sync.WaitGroup
	var pprofServer *http.Server
	defer func() {
		stop()
		if pprofServer != nil {
			// Closing here lets the pprof goroutine finish when run returns before shutdown does.
			if closeErr := pprofServer.Close(); closeErr != nil {
				slog.Warn("failed to close pprof server", "error", closeErr)
			}
		}
		background.Wait()
	}()
	startBackground(ctx, &background, d)

	server := newServer(ac, mux)
	if ac.PprofAddr != "" {
		pprofServer = newPprofServer(ac.PprofAddr)
		background.Go(func() {
			slog.Info("starting pprof server", "addr", pprofServer.Addr)
			if err := pprofServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("pprof server error", "error", err)
			}
		})
	}

	slog.Info("starting server", "addr", server.Addr)
	served := make(chan error, 1)
	go func() { served <- serve(server) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	slog.InfoContext(ctx, "shutdown signal received", "signal", context.Cause(ctx))
	shutdownErr := shutdown(server, pprofServer)
	return errors.Join(shutdownErr, <-served)
}

// reachPoolConns bounds the connections that record elevation reaches.
const reachPoolConns = 2

// reachPoolConfig connects straight to PostgreSQL, past any transaction pooler, so recording a
// reach never waits for a connection a request holds while it waits for the reach.
func reachPoolConfig(database db.Config) db.Config {
	return db.Config{URL: database.URL, MaxConns: reachPoolConns, StatementTimeout: database.StatementTimeout}
}

type deps struct {
	pool *pgxpool.Pool
	// reaches records elevation reaches on connections no request holds.
	reaches            *pgxpool.Pool
	jobs               *river.Client[pgx.Tx]
	machine            *tvm.VendingMachine
	queries            *genDb.Queries
	verifier           *auth.Verifier
	resolver           *auth.Resolver
	authorizer         *authz.Authorizer
	placementNotifier  *pgnotify.Notifier
	deploymentNotifier *pgnotify.Notifier
	eventNotifier      *pgnotify.Notifier
	auditNotifier      *pgnotify.Notifier

	config        *service.ConfigServer
	clusterAdmin  *service.ClusterAdminServer
	regionAdmin   *service.RegionAdminServer
	systemRole    *service.SystemRoleServer
	user          *service.UserServer
	auth          *service.AuthServer
	event         *service.EventServer
	eventAdmin    *service.EventAdminServer
	audit         *service.AuditServer
	webhook       *service.WebhookServer
	org           *service.OrgServer
	workspace     *service.WorkspaceServer
	resource      *service.ResourceServer
	deployment    *service.DeploymentServer
	activity      *service.ActivityServer
	build         *service.BuildServer
	domain        *service.DomainServer
	token         *service.TokenServer
	agent         *service.AgentServer
	ingest        *service.IngestServer
	registry      *service.RegistryServer
	plan          *service.PlanServer
	environment   *service.EnvironmentServer
	secret        *service.SecretServer
	preview       *service.PreviewServer
	observability *service.ObservabilityServer
	github        *service.GitHubServer
	// gitHubWebhook is nil unless push-to-deploy is configured.
	gitHubWebhook http.Handler
	// registryKey is nil unless registry auth runs in token mode.
	registryKey http.HandlerFunc
	ready       http.HandlerFunc
}

func newDeps(
	ctx context.Context,
	ac *APIConfig,
	pool *pgxpool.Pool,
	sessionPool *pgxpool.Pool,
	clickhouse *chClient.Client,
	otel telemetry,
) (*deps, error) {
	queries := genDb.New(pool)
	authorizer := authz.New(queries)
	machine := tvm.NewVendingMachine(queries, ac.Tokens)

	authClient := newOutboundHTTPClient()
	verifier := auth.NewVerifier(authClient, ac.AuthIssuers)
	resolver := auth.NewResolver(
		pool, ac.SignupPolicy, ac.CountLimits, ac.Tokens.LastUsedUpdateInterval,
		auth.WithSystemRoles(ac.SystemRoles),
	)
	if err := auth.SyncSystemRoles(ctx, pool, ac.SystemRoles); err != nil {
		return nil, fmt.Errorf("sync configured system roles: %w", err)
	}

	placementNotifier := pgnotify.New(ac.DatabaseListenConfig, "placements", placementPollInterval)
	if err := placementNotifier.Connect(ctx); err != nil {
		return nil, fmt.Errorf("start placement listener: %w", err)
	}

	deploymentNotifier := pgnotify.New(ac.DatabaseListenConfig, "deployment_activity", activityPollInterval)
	if err := deploymentNotifier.Connect(ctx); err != nil {
		return nil, fmt.Errorf("start deployment listener: %w", err)
	}

	eventNotifier := pgnotify.New(ac.DatabaseListenConfig, events.EventsChannel, recordPollInterval)
	if err := eventNotifier.Connect(ctx); err != nil {
		return nil, fmt.Errorf("start event listener: %w", err)
	}

	auditNotifier := pgnotify.New(ac.DatabaseListenConfig, events.AuditChannel, recordPollInterval)
	if err := auditNotifier.Connect(ctx); err != nil {
		return nil, fmt.Errorf("start audit listener: %w", err)
	}

	workspaceWebhookClient := webhooks.NewClient(ac.Webhooks, ac.WebhooksAllowPrivate)
	installWebhookClient := webhooks.NewClient(ac.Webhooks, true)
	var provider *auth.WebProvider
	if issuer, configured := auth.WebIssuer(ac.AuthIssuers); configured {
		provider = auth.NewWebProvider(authClient, verifier, issuer, ac.WebURL)
	}
	authServiceHandler := service.NewAuthServer(
		pool,
		queries,
		machine,
		ac.WebURL,
		service.WebAuth{
			Provider: provider,
			Resolver: resolver,
			Cookies:  auth.NewWebCookies(ac.WebURL, ac.CORSAllowedOrigins),

			TrustedProxyHops: ac.TrustedProxyHops,
		},
	)
	clusterSilentAfter := service.ClusterSilentAfter(ac.HeartbeatInterval)

	sourceBucket := newSourceBucket(ac.SourceBucket)
	if ac.RegistryHost == "" {
		slog.Warn("LOCO_REGISTRY_HOST is not set; builds are disabled")
	}
	var sourceSweeper *sweepers.SourceSweeper
	if sourceBucket != nil {
		sourceSweeper = sweepers.NewSourceSweeper(
			pool,
			queries,
			sourceBucket,
			ac.SourceSweep,
			service.FinishBuildDeployments,
		)
	}
	var gitHubApp *githubapp.App
	if ac.GitHub == nil {
		slog.Warn("LOCO_GITHUB_APP_ID is not set; GitHub deploys are off")
	} else {
		gitHubApp = githubapp.New(*ac.GitHub, newOutboundHTTPClient())
	}
	imageResolver := imageresolver.New(ac.ImageResolveTimeout, ac.PublicImageMaxBytes, ac.TargetPlatform)

	var registryKey *transit.PinnedKey
	if ac.RegistryAuth.TokenMode() {
		registryKey = &ac.RegistryAuth.TransitKey
	}
	transitKeys, err := newTransitKeys(ctx, ac.Transit, ac.Secrets, ac.Ingest.TransitKey, registryKey)
	if err != nil {
		return nil, fmt.Errorf("verify the transit keys: %w", err)
	}
	secretKeyProvider := transitKeys.Provider
	buckets := ac.Buckets
	buckets.HTTPClient = newOutboundHTTPClient()
	buckets.Provider = secretKeyProvider
	clusterAuthenticator := service.NewClusterAuthenticator(queries, ac.Agent.AssertionMaxLifetime)
	registryConfig := service.RegistryConfig{
		TokenMode:              ac.RegistryAuth.TokenMode(),
		Service:                ac.RegistryAuth.Service,
		Issuer:                 ac.WebURL,
		RegistryHost:           ac.RegistryHost,
		RegistryPrefix:         ac.RegistryPrefix,
		AccessTokenLifetime:    ac.RegistryAuth.AccessTokenLifetime,
		PullCredentialLifetime: ac.RegistryAuth.PullCredentialLifetime,
	}
	registryServiceHandler := service.NewRegistryServer(
		queries,
		clusterAuthenticator,
		transitKeys.Registry,
		transitKeys.RegistryKeyID,
		registryConfig,
	)
	registryClientConfig := ac.Registry
	if ac.RegistryAuth.TokenMode() {
		registryClientConfig.TokenSource = registryServiceHandler.SignAPIToken
	}
	imageRegistry, err := newImageRegistry(registryClientConfig, ac.ImageSweep.Retention)
	if err != nil {
		return nil, err
	}
	var imageSweeper *sweepers.ImageSweeper
	if imageRegistry != nil {
		imageSweeper = sweepers.NewImageSweeper(pool, queries, imageRegistry, ac.ImageSweep)
	}
	var registryKeyHandler http.HandlerFunc
	var registrySweeper *sweepers.RegistrySweeper
	if registryKey != nil {
		registryKeyHandler, err = service.NewRegistryKeyHandler(transitKeys.RegistryPublicKey)
		if err != nil {
			return nil, fmt.Errorf("encode the registry public key: %w", err)
		}
		registrySweeper = sweepers.NewRegistrySweeper(pool)
	}
	var dnsPublisher *dnsrecords.Publisher
	if ac.DNS.Enabled() {
		if dnsPublisher, err = newDNSPublisher(ac, queries, clusterSilentAfter); err != nil {
			return nil, err
		}
	}
	buildConfig := service.BuildConfig{
		TargetPlatform:        ac.TargetPlatform,
		ClusterSilentAfter:    clusterSilentAfter,
		RegistryHost:          ac.RegistryHost,
		RegistryPrefix:        ac.RegistryPrefix,
		SourceMaxBytes:        ac.SourceMaxBytes,
		SourceMaxContextBytes: ac.SourceMaxContextBytes,
		SourceMaxContextFiles: int(ac.SourceMaxContextFiles),
	}
	periodic := housekeeping{
		dns:              dnsPublisher,
		machine:          machine,
		queries:          queries,
		placementWindows: sweepers.NewPlacementWindowSweeper(pool),
		clusterSilence:   sweepers.NewClusterSilenceSweeper(pool, clusterSilentAfter),
		alerts:           alerts.New(pool, clickhouse, ac.Alerts),
		sources:          sourceSweeper,
		waitingBuilds:    service.NewWaitingBuildStarter(pool, buildConfig, ac.CountLimits),
		images:           imageSweeper,
		registry:         registrySweeper,
	}
	if otel.stores != nil {
		periodic.stores = storemetrics.New(queries, clickhouse, otel.stores.Export)
	}
	if clickhouse != nil {
		periodic.bucketStorage = bucketstorage.New(pool, clickhouse, ac.CountLimits)
	}
	deployment := service.NewDeploymentServer(
		pool,
		queries,
		imageResolver,
		ac.RegistryHost,
		ac.ServiceDefaults,
		clusterSilentAfter,
		ac.SecretLimits.MaxPlacementBytes,
		ac.CountLimits,
		deploymentNotifier,
	)
	workers := river.NewWorkers()
	gitHubBuilds := gitHubApp != nil && sourceBucket != nil
	if gitHubBuilds {
		river.AddWorker(workers, service.NewGitHubSourceWorker(
			pool, queries, gitHubApp, sourceBucket, buildConfig, ac.CountLimits,
		))
	}
	buildsEnabled := sourceBucket != nil && ac.RegistryHost != ""
	webhookConfigured := ac.GitHub != nil && ac.GitHub.WebhookSecret != ""
	pushDeploys := buildsEnabled && webhookConfigured
	pullRequestPreviews := service.NewPullRequestPreviewWorker(pool, sessionPool, queries, gitHubApp, ac.WebURL)
	if pushDeploys {
		river.AddWorker(workers, service.NewGitHubPushWorker(pool, buildConfig, ac.CountLimits, deployment))
		river.AddWorker(workers, pullRequestPreviews)
	}
	river.AddWorker(workers, webhooks.NewWorker(
		queries, secretKeyProvider, ac.Webhooks, workspaceWebhookClient, installWebhookClient,
	))
	schedules := periodic.schedule(workers, ac)
	jobs, purges, err := newJobs(
		ac.Purge, shutdownDrainTimeout, pool, sessionPool, transitKeys.Ingest, otel, workers, schedules,
	)
	if err != nil {
		return nil, err
	}
	periodic.previews = service.NewPreviewSweeper(pool, purges)

	var builds service.GitHubBuilds
	if gitHubBuilds {
		builds = service.GitHubBuilds{App: gitHubApp, Jobs: jobs}
	}
	build := service.NewBuildServer(pool, queries, sourceBucket, buildConfig, ac.CountLimits, builds)
	var gitHubWebhook http.Handler
	if pushDeploys {
		gitHubWebhook = service.NewGitHubWebhook(pool, queries, jobs, ac.GitHub.WebhookSecret)
	}
	placer := service.NewBucketPlacer(queries, ac.ServiceDefaults, clusterSilentAfter, ac.CountLimits, buckets)
	secrets := service.NewSecretServer(pool, queries, secretKeyProvider, ac.SecretLimits, ac.CountLimits)
	plan := service.NewPlanServer(
		pool,
		queries,
		imageResolver,
		ac.RegistryHost,
		ac.ServiceDefaults,
		ac.SecretLimits,
		clusterSilentAfter,
		ac.CountLimits,
		purges,
		gitHubApp,
		buildConfig,
		builds.Jobs,
		placer,
	)
	preview := service.NewPreviewServer(pool, queries, ac.CountLimits, secrets)
	pullRequestPreviews.Previews, pullRequestPreviews.Plans, pullRequestPreviews.Purges = preview, plan, purges
	return &deps{
		jobs:               jobs,
		machine:            machine,
		queries:            queries,
		verifier:           verifier,
		resolver:           resolver,
		authorizer:         authorizer,
		pool:               pool,
		placementNotifier:  placementNotifier,
		deploymentNotifier: deploymentNotifier,
		eventNotifier:      eventNotifier,
		auditNotifier:      auditNotifier,

		config: service.NewConfigServer(service.ConfigSettings{
			APIVersion:          ac.Version,
			MinCLIVersion:       ac.MinCLIVersion,
			SchemaURL:           ac.SchemaURL,
			ServiceDefaults:     ac.ServiceDefaults,
			AuthIssuers:         ac.AuthIssuers,
			OrgLinks:            ac.OrgLinks,
			APITokenMaxLifetime: ac.Tokens.MaxAPITokenDuration,
			CountLimits:         ac.CountLimits,
			SystemRetentionDays: ac.Observability.SystemRetentionDays,
			HistoryRetention: &configv1.HistoryRetention{
				BuildImagesPerResource: ac.ImageSweep.Retention,
				Events:                 durationpb.New(ac.EventsRetention),
			},
			DefaultRegion:  ac.DefaultRegion,
			DeploymentMode: ac.DeploymentMode,
			BucketLinkTTL:  ac.Buckets.LinkTTL,
		}, queries),
		clusterAdmin: service.NewClusterAdminServer(
			pool,
			queries,
			ac.Agent.JoinTokenTTL,
			ac.Agent.JoinTokenMaxTTL,
			ac.HeartbeatInterval, clickhouse,
		),
		regionAdmin: service.NewRegionAdminServer(queries),
		systemRole:  service.NewSystemRoleServer(pool, queries),
		user:        service.NewUserServer(pool, queries, machine, ac.DeploymentMode),
		auth:        authServiceHandler,
		event:       service.NewEventServer(pool, queries, eventNotifier),
		eventAdmin:  service.NewEventAdminServer(pool, queries, eventNotifier),
		audit:       service.NewAuditServer(queries, auditNotifier),
		webhook: service.NewWebhookServer(
			pool, queries, secretKeyProvider, ac.WebhooksAllowPrivate, ac.CountLimits,
		),
		org:       service.NewOrgServer(pool, queries, ac.Invitations, ac.CountLimits, purges),
		workspace: service.NewWorkspaceServer(pool, queries, ac.CountLimits, purges),
		resource: service.NewResourceServer(
			pool, queries, ac.ServiceDefaults, clusterSilentAfter, ac.CountLimits, clickhouse, purges, placer,
			deployment,
		),
		deployment: deployment,
		activity:   service.NewActivityServer(pool, queries),
		build:      build,
		domain:     service.NewDomainServer(pool, queries, ac.ServiceDefaults, clusterSilentAfter),
		token:      service.NewTokenServer(pool, queries, machine, ac.CountLimits),
		agent: service.NewAgentServer(
			pool,
			queries,
			placementNotifier,
			sourceBucket,
			secretKeyProvider,
			ac.HeartbeatInterval,
			ac.Agent,
		),
		ingest: service.NewIngestServer(
			queries,
			clusterAuthenticator,
			transitKeys.Ingest,
			ac.Ingest.TokenLifetime,
			ac.CountLimits,
		),
		registry:      registryServiceHandler,
		plan:          plan,
		environment:   service.NewEnvironmentServer(pool, queries, secretKeyProvider, ac.CountLimits, purges),
		secret:        secrets,
		preview:       preview,
		observability: service.NewObservabilityServer(clickhouse, authorizer, queries, ac.Observability),
		github:        service.NewGitHubServer(pool, queries, gitHubApp),
		gitHubWebhook: gitHubWebhook,
		registryKey:   registryKeyHandler,
		ready:         readyHandler(pool.Ping),
	}, nil
}

func newRPCServers(
	ctx context.Context,
	ac *APIConfig,
	d *deps,
	meters metric.MeterProvider,
) (base, authenticated *connect.Server, err error) {
	deadlineInterceptor := interceptor.NewDeadlineInterceptor(ctx, rpcTimeout)
	errorInterceptor := interceptor.NewErrorInterceptor()
	streamTracing, err := newStreamingTracingInterceptor()
	if err != nil {
		return nil, nil, err
	}
	unaryTelemetry, err := newUnaryTelemetryInterceptor(meters)
	if err != nil {
		return nil, nil, err
	}
	streamLimiter, err := interceptor.NewStreamLimiter(ac.StreamLimits, meters.Meter(meterName))
	if err != nil {
		return nil, nil, err
	}
	base = connect.NewServer(
		streamTracing, unaryTelemetry, deadlineInterceptor.Interceptor(), errorInterceptor,
	)
	authenticated = connect.NewServer(
		streamTracing,
		unaryTelemetry,
		deadlineInterceptor.Interceptor(),
		errorInterceptor,
		interceptor.NewContextInterceptor(ac.TrustedProxyHops).Interceptor(),
		interceptor.NewAuthInterceptor(d.machine, d.verifier, d.resolver, d.authorizer, ac.StreamAuth).
			WebCookies(auth.NewWebCookies(ac.WebURL, ac.CORSAllowedOrigins)).
			Elevations(d.pool, d.reaches).
			Interceptor(),
		interceptor.NewDeniedInterceptor(d.pool),
		streamLimiter.Interceptor(),
		validate.NewServerInterceptor(),
	)
	return base, authenticated, nil
}

func registerHandlers(mux *http.ServeMux, baseServer, authenticatedServer *connect.Server, d *deps) {
	mux.HandleFunc(livePath, liveHandler)
	mux.HandleFunc(healthPath, liveHandler)
	mux.HandleFunc(readyPath, d.ready)
	mux.HandleFunc("/application-not-found", d.domain.ApplicationNotFound)

	configv1connect.RegisterConfigServiceHandler(baseServer, d.config)
	agentv1connect.RegisterAgentServiceHandler(baseServer, d.agent)
	ingestv1connect.RegisterIngestServiceHandler(baseServer, d.ingest)
	registryv1connect.RegisterRegistryServiceHandler(baseServer, d.registry)

	clusterv1connect.RegisterClusterAdminServiceHandler(authenticatedServer, d.clusterAdmin)
	clusterv1connect.RegisterRegionAdminServiceHandler(authenticatedServer, d.regionAdmin)
	adminv1connect.RegisterSystemRoleServiceHandler(authenticatedServer, d.systemRole)
	userv1connect.RegisterUserServiceHandler(authenticatedServer, d.user)
	adminv1connect.RegisterUserAdminServiceHandler(authenticatedServer, d.user)
	authv1connect.RegisterAuthServiceHandler(authenticatedServer, d.auth)
	eventv1connect.RegisterEventServiceHandler(authenticatedServer, d.event)
	adminv1connect.RegisterEventAdminServiceHandler(authenticatedServer, d.eventAdmin)
	auditv1connect.RegisterAuditServiceHandler(authenticatedServer, d.audit)
	adminv1connect.RegisterAuditAdminServiceHandler(authenticatedServer, service.NewAuditAdminServer(d.audit))
	webhookv1connect.RegisterWebhookServiceHandler(authenticatedServer, d.webhook)
	orgv1connect.RegisterOrgServiceHandler(authenticatedServer, d.org)
	adminv1connect.RegisterOrgAdminServiceHandler(authenticatedServer, d.org)
	workspacev1connect.RegisterWorkspaceServiceHandler(authenticatedServer, d.workspace)
	resourcev1connect.RegisterResourceServiceHandler(authenticatedServer, d.resource)
	deploymentv1connect.RegisterDeploymentServiceHandler(authenticatedServer, d.deployment)
	activityv1connect.RegisterActivityServiceHandler(authenticatedServer, d.activity)
	buildv1connect.RegisterBuildServiceHandler(authenticatedServer, d.build)
	githubv1connect.RegisterGitHubServiceHandler(authenticatedServer, d.github)
	domainv1connect.RegisterDomainServiceHandler(authenticatedServer, d.domain)
	tokenv1connect.RegisterTokenServiceHandler(authenticatedServer, d.token)
	planv1connect.RegisterPlanServiceHandler(authenticatedServer, d.plan)
	environmentv1connect.RegisterEnvironmentServiceHandler(authenticatedServer, d.environment)
	secretv1connect.RegisterSecretServiceHandler(authenticatedServer, d.secret)
	previewv1connect.RegisterPreviewServiceHandler(authenticatedServer, d.preview)
	adminv1connect.RegisterSecretAdminServiceHandler(authenticatedServer, d.secret)
	observabilityv1connect.RegisterObservabilityServiceHandler(authenticatedServer, d.observability)
	adminv1connect.RegisterObservabilityAdminServiceHandler(
		authenticatedServer,
		service.NewObservabilityAdminServer(d.observability),
	)

	if d.gitHubWebhook != nil {
		mux.Handle("POST "+service.GitHubWebhookPath, d.gitHubWebhook)
	}
	mux.HandleFunc("GET "+ingesttoken.JWKSPath, d.ingest.JWKS)
	if d.registryKey != nil {
		mux.HandleFunc("GET "+registrytoken.KeyPath, d.registryKey)
		mux.HandleFunc("GET "+registrytoken.TokenPath, d.registry.Token)
		mux.HandleFunc("POST "+registrytoken.TokenPath, d.registry.Token)
	}
}

func startBackground(ctx context.Context, background *sync.WaitGroup, d *deps) {
	background.Go(func() { events.RunPublisher(ctx, d.pool) })
	background.Go(func() { d.placementNotifier.Run(ctx) })
	background.Go(func() { d.deploymentNotifier.Run(ctx) })
	background.Go(func() { d.eventNotifier.Run(ctx) })
	background.Go(func() { d.auditNotifier.Run(ctx) })
}

func newServer(ac *APIConfig, mux *http.ServeMux) *http.Server {
	allowLoopback := ac.Env != envProduction
	corsOrigins := ac.CORSAllowedOrigins
	webOrigin := auth.NewWebCookies(ac.WebURL, nil).Origin()
	if webOrigin != "" && !slices.Contains(corsOrigins, webOrigin) {
		corsOrigins = append(slices.Clone(corsOrigins), webOrigin)
	}
	corsMiddleware := withCORS(corsOrigins, allowLoopback)
	tracedMux := withServerTracing(mux, ac.TrustTraceParent)
	muxWCors := corsMiddleware(tracedMux)

	// Serve HTTP/1.1 alongside unencrypted HTTP/2 (h2c) using the stdlib
	// Protocols field; golang.org/x/net/http2/h2c is deprecated as of Go 1.26.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)

	return &http.Server{
		Addr:              ac.Port,
		Handler:           auth.StreamTransport(muxWCors),
		Protocols:         protocols,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// shutdown closes the pprof server, then drains server for up to shutdownDrainTimeout before closing the
// connections still open.
func shutdown(server, pprofServer *http.Server) error {
	ctx := context.Background()
	drainCtx, cancel := contextcause.WithTimeout(ctx, shutdownDrainTimeout, "API request draining")
	defer cancel()

	if pprofServer != nil {
		if err := pprofServer.Close(); err != nil {
			slog.WarnContext(ctx, "failed to close pprof server", "error", err)
		}
	}

	if err := server.Shutdown(drainCtx); err != nil {
		slog.WarnContext(ctx, "graceful shutdown did not finish, closing remaining connections", "error", err)
		return server.Close()
	}
	slog.InfoContext(ctx, "server shutdown completed gracefully")
	return nil
}

func getLoggerHandler(ac *APIConfig) slog.Handler {
	if ac.Env == envProduction {
		return slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
			Level:     ac.LogLevel,
			AddSource: true,
		})
	}
	return charmLog.NewWithOptions(os.Stderr, charmLog.Options{ReportCaller: true, ReportTimestamp: true})
}

func mountRPCServers(mux *http.ServeMux, baseServer, authenticatedServer *connect.Server) {
	grpcreflect.Register(authenticatedServer, grpcreflect.WithNamer(grpcreflect.NamerFunc(func() []string {
		var names []string
		seen := map[string]bool{}
		for _, server := range []*connect.Server{baseServer, authenticatedServer} {
			for spec := range server.Specs() {
				serviceName, _, _ := strings.Cut(strings.TrimPrefix(spec.Procedure, "/"), "/")
				if !seen[serviceName] {
					names = append(names, serviceName)
					seen[serviceName] = true
				}
			}
		}
		return names
	})))
	connecthttp.Mount(mux, baseServer)
	connecthttp.Mount(mux, authenticatedServer)
}
