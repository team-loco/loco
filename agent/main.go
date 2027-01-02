package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"go.opentelemetry.io/otel/metric/noop"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	"github.com/team-loco/loco/agent/pkg/applier"
	"github.com/team-loco/loco/agent/pkg/appwatch"
	"github.com/team-loco/loco/agent/pkg/buildwatch"
	"github.com/team-loco/loco/agent/pkg/cluster"
	"github.com/team-loco/loco/agent/pkg/domains"
	"github.com/team-loco/loco/agent/pkg/identity"
	"github.com/team-loco/loco/agent/pkg/jobwatch"
	"github.com/team-loco/loco/agent/pkg/kube"
	"github.com/team-loco/loco/agent/pkg/registrycred"
	"github.com/team-loco/loco/agent/pkg/telemetrytoken"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	"github.com/team-loco/loco/gen/go/loco/ingest/v1/ingestv1connect"
	"github.com/team-loco/loco/gen/go/loco/registry/v1/registryv1connect"
	"github.com/team-loco/loco/internal/capacitymetrics"
	"github.com/team-loco/loco/internal/contextcause"
	"github.com/team-loco/loco/internal/otelsetup"
)

// agentLoops is the number of goroutines Agent.Run starts. Each gets a slot in errCh so none
// blocks on its send after Run has returned.
const agentLoops = 7

// serviceName names the agent in its own telemetry.
const serviceName = "loco-agent"

// A dead control-plane connection, and the Sync stream on it, ends within the sum of these two.
const (
	controlPlanePingAfter   = 30 * time.Second
	controlPlanePingTimeout = 15 * time.Second
)

const (
	// controlPlaneDialTimeout bounds the TCP connection and, again, the TLS handshake.
	controlPlaneDialTimeout = 10 * time.Second
	// unaryTimeout bounds every call to the control plane but the Sync stream. It outlasts the API's own
	// 30 second deadline, rpcTimeout in api/main.go.
	unaryTimeout = 45 * time.Second
)

func isCleartext(controlPlaneURL string) bool {
	return strings.HasPrefix(strings.ToLower(controlPlaneURL), "http://")
}

// controlPlaneTransport pings a connection silent for pingAfter and closes it if pingTimeout passes unanswered.
// A non-empty address is where it connects; TLS and the Host header keep the hostname of controlPlaneURL.
func controlPlaneTransport(controlPlaneURL, address string, pingAfter, pingTimeout time.Duration) *http.Transport {
	dialer := &net.Dialer{Timeout: controlPlaneDialTimeout}
	transport := &http.Transport{
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: controlPlaneDialTimeout,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: pingAfter,
			PingTimeout:     pingTimeout,
		},
	}
	transport.Protocols = new(http.Protocols)
	if isCleartext(controlPlaneURL) {
		transport.Protocols.SetUnencryptedHTTP2(true)
	} else {
		transport.Protocols.SetHTTP1(true)
		transport.Protocols.SetHTTP2(true)
	}
	if address != "" {
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, address)
		}
	}
	return transport
}

// compressMinBytes is the size from which the agent compresses a message. A message of a few dozen bytes grows.
const compressMinBytes = 1 << 10

// controlPlaneRPC sends calls to the control plane and gzips each message on its own, on the Sync stream too.
func controlPlaneRPC(httpClient *http.Client, controlPlaneURL string) connect.Transport {
	return connecthttp.NewTransport(
		httpClient, controlPlaneURL, connecthttp.WithSendGzip(), connecthttp.WithCompressMinBytes(compressMinBytes),
	)
}

// unaryDeadline ends a unary call that has no answer after timeout.
func unaryDeadline(timeout time.Duration) connect.ClientInterceptor {
	return func(next connect.ClientFunc) connect.ClientFunc {
		return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
			if spec.StreamType != connect.StreamTypeUnary {
				return next(ctx, spec)
			}
			ctx, cancel := contextcause.WithTimeout(ctx, timeout, "RPC "+spec.Procedure)
			stream, err := next(ctx, spec)
			if err != nil {
				cancel()
				return nil, err
			}
			return deadlineStream{ClientStream: stream, cancel: cancel}, nil
		}
	}
}

// deadlineStream releases its deadline when the call ends.
type deadlineStream struct {
	connect.ClientStream
	cancel context.CancelFunc
}

func (s deadlineStream) Close() error {
	defer s.cancel()
	return s.ClientStream.Close()
}

func main() {
	cfg := newAgentConfig()

	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	})
	logger := slog.New(handler)
	slog.SetDefault(logger)

	slog.Info("starting loco agent",
		"control_plane", cfg.ControlPlaneURL,
		"control_plane_address", cfg.ControlPlaneAddress,
		"version", cfg.AgentVersion,
		"namespace", cfg.Namespace,
		"controller_deployment", cfg.ControllerDeployment,
		"build_namespace", cfg.BuildNamespace,
		"registry_auth", cfg.RegistryAuth,
	)
	transport := controlPlaneTransport(
		cfg.ControlPlaneURL, cfg.ControlPlaneAddress, controlPlanePingAfter, controlPlanePingTimeout,
	)
	httpClient := &http.Client{Transport: transport}

	credentials := identity.NewCredentials(cfg.AssertionLifetime)
	connectClient := connect.NewClient(
		controlPlaneRPC(httpClient, cfg.ControlPlaneURL), unaryDeadline(unaryTimeout), credentials.Interceptor(),
	)
	agentClient := agentv1connect.NewAgentServiceClient(connectClient)
	ingestClient := ingestv1connect.NewIngestServiceClient(connectClient)
	registryClient := registryv1connect.NewRegistryServiceClient(connectClient)

	restConfig, err := kube.RestConfig(cfg.Kubeconfig)
	if err != nil {
		slog.Error("failed to load kubernetes config", "error", err)
		os.Exit(1)
	}

	inspectorConfig := *restConfig
	inspectorConfig.Timeout = cfg.ClusterQueryTimeout
	clientset, err := kubernetes.NewForConfig(&inspectorConfig)
	if err != nil {
		slog.Error("failed to create kubernetes clientset", "error", err)
		os.Exit(1)
	}

	inspector := cluster.NewInspector(clientset, cfg.Namespace, cfg.ControllerDeployment)
	if err = inspector.CheckKubernetesVersion(); err != nil {
		slog.Error("Kubernetes compatibility check failed", "error", err)
		os.Exit(1)
	}
	domainReader, err := domains.NewReader(&inspectorConfig)
	if err != nil {
		slog.Error("failed to create the gateway client", "error", err)
		os.Exit(1)
	}
	domainReporter := domains.New(domainReader, domains.Config{
		Namespace:    cfg.Namespace,
		Gateway:      cfg.Gateway,
		Certificates: cfg.Certificates,
		Domains:      cfg.AppDomains,
	})
	identities := identity.NewStore(clientset, cfg.Namespace, cfg.KeySecret)
	meter := noop.NewMeterProvider().Meter(meterName)

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(fmt.Errorf("agent stopped: %w", context.Canceled))

	var ready atomic.Bool
	go serve(ctx, "probes", cfg.ProbeAddress, probeHandler(&ready))

	if err = inspector.StartCapacity(ctx, restConfig, cfg.BuildNamespace); err != nil {
		slog.Error("failed to watch cluster capacity", "error", err)
		os.Exit(1)
	}
	defer inspector.StopCapacity()
	if cfg.VolumeStorageClass != "" {
		if err = inspector.StartVolumes(ctx, &inspectorConfig, cluster.VolumeConfig{
			StorageClass: cfg.VolumeStorageClass, ReservePercent: cfg.VolumeReservePercent,
			NamespacePrefix: cfg.WorkspaceNamespacePrefix,
		}); err != nil {
			slog.Error("failed to watch the cluster's disks", "error", err)
			os.Exit(1)
		}
	}
	if cfg.CapacityMetricsAddress != "" {
		capacity := http.NewServeMux()
		capacity.Handle(capacitymetrics.Path, inspector.CapacityMetrics())
		go serve(ctx, "capacity metrics", cfg.CapacityMetricsAddress, capacity)
	}

	watcher, err := appwatch.Start(ctx, restConfig, cfg.Namespace, cfg.VolumeBackups)
	if err != nil {
		slog.Error("failed to watch Placements", "error", err)
		os.Exit(1)
	}

	var pullSecrets *registrycred.Manager
	if cfg.RegistryTokenMode() {
		backoff := func() wait.Backoff { return newReconnectBackoff(cfg) }
		pullSecrets, err = registrycred.New(
			restConfig,
			watcher.Placements(),
			registryClient,
			cfg.Namespace,
			cfg.RegistryCheckInterval,
			backoff,
		)
		if err != nil {
			slog.Error("failed to create the registry pull credential manager", "error", err)
			os.Exit(1)
		}
	}

	kubeApplier, err := applier.New(
		restConfig,
		watcher.Placements(),
		cfg.Namespace,
		cfg.WorkspaceNamespacePrefix,
		pullSecrets,
	)
	if err != nil {
		slog.Error("failed to create kubernetes applier", "error", err)
		os.Exit(1)
	}

	jobs, err := jobwatch.Start(ctx, restConfig)
	if err != nil {
		slog.Error("failed to watch run Jobs", "error", err)
		os.Exit(1)
	}

	buildConfig := buildwatch.Config{
		Namespace:           cfg.BuildNamespace,
		Retention:           cfg.BuildRetention,
		InventoryTimeout:    cfg.ClusterQueryTimeout,
		CreateRetryDelay:    cfg.BuildCreateRetryDelay,
		CreateRetryAttempts: cfg.BuildCreateRetryAttempts,
		TokenMode:           cfg.RegistryTokenMode(),
	}
	var builds buildRunner = buildwatch.Disabled{}
	if cfg.RunsBuilds() {
		builds, err = buildwatch.Start(ctx, restConfig, buildConfig)
		if err != nil {
			slog.Error("failed to watch Builds", "error", err)
			os.Exit(1)
		}
	}
	slog.Info("cluster role", "role", cfg.Role)
	go builds.RunCollector(ctx, cfg.BuildCollectInterval)

	var telemetryTokens *telemetrytoken.Renewer
	if cfg.IngestTokenSecret.Name != "" {
		backoff := func() wait.Backoff { return newReconnectBackoff(cfg) }
		telemetryTokens = telemetrytoken.NewRenewer(ingestClient, clientset, cfg.IngestTokenSecret, backoff)
	}

	if cfg.Metrics {
		provider, metricsErr := otelsetup.StartMetrics(ctx, serviceName, cfg.AgentVersion)
		if metricsErr != nil {
			slog.Error("failed to start metrics", "error", metricsErr)
			os.Exit(1)
		}
		defer func() {
			if stopErr := otelsetup.StopMetrics(provider); stopErr != nil {
				slog.Error("failed to flush metrics", "error", stopErr)
			}
		}()
		meter = provider.Meter(meterName)
	}

	agent := &Agent{
		cfg:         cfg,
		client:      agentClient,
		applier:     kubeApplier,
		inspector:   inspector,
		domains:     domainReporter,
		identities:  identities,
		credentials: credentials,
		watcher:     watcher,
		jobs:        jobs,
		builds:      builds,
		ingest:      telemetryTokens,
		pullSecrets: pullSecrets,
	}

	if err = agent.stats.register(meter); err != nil {
		slog.Error("failed to register agent metrics", "error", err)
		os.Exit(1)
	}

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	go func() {
		sig := <-sigChan
		slog.Info("shutdown signal received", "signal", sig)
		cancel(fmt.Errorf("agent shutting down after %s: %w", sig, context.Canceled))
	}()

	ready.Store(true)
	if err := agent.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("agent error", "error", err)
		os.Exit(1)
	}
}

type buildRunner interface {
	Attach(sink buildwatch.Sink) func()
	WithInventory(ctx context.Context, fn func([]*agentv1.InventoryBuild) error) error
	Handle(ctx context.Context, msg *agentv1.SyncResponse, report buildwatch.Sink)
	RunCollector(ctx context.Context, interval time.Duration)
	Wait(ctx context.Context) error
}

// Agent represents the loco agent that runs in each cluster.
type Agent struct {
	cfg               *Config
	client            agentv1connect.AgentServiceClient
	applier           *applier.Applier
	inspector         *cluster.Inspector
	domains           *domains.Reporter
	identities        *identity.Store
	credentials       *identity.Credentials
	watcher           *appwatch.Watcher
	jobs              *jobwatch.Watcher
	builds            buildRunner
	heartbeatInterval time.Duration
	ingest            *telemetrytoken.Renewer
	pullSecrets       *registrycred.Manager
	stats             agentStats
}

// Run starts the agent's main loop.
func (a *Agent) Run(ctx context.Context) error {
	if err := a.waitForRegistration(ctx); err != nil {
		return fmt.Errorf("registration failed: %w", err)
	}

	if a.pullSecrets != nil {
		go a.pullSecrets.Run(ctx)
	}
	go a.jobs.Run(ctx, a.cfg.InventoryInterval)

	errCh := make(chan error, agentLoops)

	if a.ingest != nil {
		go func() {
			errCh <- a.ingest.Run(ctx)
		}()
	}

	go func() {
		errCh <- a.runSync(ctx)
	}()

	go func() {
		errCh <- a.inspector.WaitCapacity(ctx)
	}()

	go func() {
		errCh <- a.inspector.WaitVolumes(ctx)
	}()

	go func() {
		errCh <- a.watcher.Wait(ctx)
	}()

	go func() {
		errCh <- a.jobs.Wait(ctx)
	}()

	go func() {
		errCh <- a.builds.Wait(ctx)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// serve serves handler on address until ctx ends.
func serve(ctx context.Context, name, address string, handler http.Handler) {
	server := &http.Server{Addr: address, Handler: handler, ReadHeaderTimeout: serverHeaderTimeout}
	go func() {
		<-ctx.Done()
		shutdown, cancel := contextcause.WithTimeout(
			context.WithoutCancel(ctx),
			serverHeaderTimeout,
			"agent HTTP server shutdown",
		)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			slog.WarnContext(ctx, "stop "+name+" server", "error", err)
		}
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.ErrorContext(ctx, "serve "+name, "error", err)
		os.Exit(1)
	}
}

const serverHeaderTimeout = 10 * time.Second
