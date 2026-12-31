package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"k8s.io/client-go/kubernetes/fake"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/team-loco/loco/agent/pkg/applier"
	"github.com/team-loco/loco/agent/pkg/buildwatch"
	"github.com/team-loco/loco/agent/pkg/cluster"
	"github.com/team-loco/loco/agent/pkg/jobwatch"
	"github.com/team-loco/loco/agent/pkg/kube"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	locov1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	metricConnected      = "loco.agent.sync.connected"
	metricOutboundDepth  = "loco.agent.sync.outbound.depth"
	metricApplySuccesses = "loco.agent.apply.successes"
	metricApplyFailures  = "loco.agent.apply.failures"
	metricWait           = 10 * time.Second
)

const testAPIGone = "api went away"

// readMetrics exports stats through an SDK reader and returns each metric's value, as the collector receives it.
func readMetrics(t *testing.T, stats *agentStats) func() map[string]float64 {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() {
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := stats.register(provider.Meter(meterName)); err != nil {
		t.Fatal(err)
	}
	return func() map[string]float64 {
		var collected metricdata.ResourceMetrics
		if err := reader.Collect(t.Context(), &collected); err != nil {
			t.Fatal(err)
		}
		values := map[string]float64{}
		for _, scope := range collected.ScopeMetrics {
			for _, m := range scope.Metrics {
				switch data := m.Data.(type) {
				case metricdata.Sum[int64]:
					values[m.Name] = float64(data.DataPoints[0].Value)
				case metricdata.Gauge[int64]:
					values[m.Name] = float64(data.DataPoints[0].Value)
				case metricdata.Gauge[float64]:
					if len(data.DataPoints) > 0 {
						values[m.Name] = data.DataPoints[0].Value
					}
				}
			}
		}
		return values
	}
}

// startSyncServer serves sync with handler over HTTP/2, as the API does.
func startSyncServer(t *testing.T, handler agentv1connect.AgentServiceHandler) agentv1connect.AgentServiceClient {
	t.Helper()
	server := connect.NewServer()
	agentv1connect.RegisterAgentServiceHandler(server, handler)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return agentv1connect.NewAgentServiceClient(connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL)))
}

// applyingServer sends one valid and one invalid placement, answers the agent's inventory once told to, then
// holds the stream until released.
type applyingServer struct {
	agentv1connect.UnimplementedAgentServiceHandler
	application []byte
	applied     chan struct{}
	answer      chan struct{}
	release     chan struct{}
}

func (s *applyingServer) Sync(_ context.Context, stream agentv1connect.AgentServiceSyncServerStream) error {
	for {
		msg, err := stream.Receive()
		if err != nil {
			return err
		}
		if msg.GetInventoryChunk().GetComplete() {
			break
		}
	}
	for id, application := range map[string][]byte{"valid": s.application, "invalid": []byte("{")} {
		apply := &agentv1.Apply{PlacementId: id, Revision: 1, ResourceId: id, Application: application}
		if err := stream.Send(&agentv1.SyncResponse{Message: &agentv1.SyncResponse_Apply{Apply: apply}}); err != nil {
			return err
		}
	}
	for reports := 0; reports < 2; {
		msg, err := stream.Receive()
		if err != nil {
			return err
		}
		if msg.GetApplied() != nil {
			reports++
		}
	}
	close(s.applied)
	<-s.answer
	keep := &agentv1.SyncResponse{
		Message: &agentv1.SyncResponse_KeepWorkspaces{KeepWorkspaces: &agentv1.KeepWorkspaces{}},
	}
	if err := stream.Send(keep); err != nil {
		return err
	}
	<-s.release
	return connect.NewError(connect.CodeUnavailable, testAPIGone)
}

func syncAgent(t *testing.T, client agentv1connect.AgentServiceClient, placements int) *Agent {
	t.Helper()
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	clusterClient := fakeclient.NewClientBuilder().
		WithScheme(scheme).
		Build()
	cfg := testConfig()
	cfg.InventoryInterval = time.Hour
	cfg.ReconcileWorkers = 1
	cfg.ReconcileRetryBaseDelay = time.Second
	cfg.ReconcileRetryMaxDelay = time.Second
	cfg.SyncOutboundBuffer = 4
	cfg.BuildQueueSize = 4
	return &Agent{
		cfg:               cfg,
		client:            client,
		watcher:           bootstrapWatcher(t, t.Context(), placements),
		jobs:              jobwatch.New(clusterClient),
		builds:            buildwatch.Disabled{},
		applier:           applier.NewWithClient(clusterClient, testAgentNamespace, testAgentNamespace, nil),
		inspector:         cluster.NewInspector(fake.NewClientset(), testAgentNamespace, "loco-controller"),
		domains:           testDomains(t),
		heartbeatInterval: time.Hour,
	}
}

// runSyncLoop runs one sync stream until the test ends; done closes once it has ended with *err.
func runSyncLoop(t *testing.T, a *Agent) (done <-chan struct{}, err *error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	var syncErr error
	go func() {
		syncErr = a.syncLoop(ctx)
		close(ended)
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
	})
	return ended, &syncErr
}

func TestSyncMetricsFollowTheStreamAndItsApplies(t *testing.T) {
	spec := &locov1.PlacementSpec{Type: "SERVICE", ResourceID: "valid", EnvironmentID: "env-test"}
	application, err := json.Marshal(locov1.PlacementPayload{AppSpec: spec})
	if err != nil {
		t.Fatal(err)
	}
	server := &applyingServer{
		application: application,
		answer:      make(chan struct{}),
		applied:     make(chan struct{}),
		release:     make(chan struct{}),
	}
	a := syncAgent(t, startSyncServer(t, server), 1)
	metrics := readMetrics(t, &a.stats)
	if got := metrics()[metricConnected]; got != 0 {
		t.Fatalf("%s before any stream = %v, want 0", metricConnected, got)
	}
	done, syncErr := runSyncLoop(t, a)

	select {
	case <-server.applied:
	case <-done:
		t.Fatalf("sync ended before both applies were reported: %v", *syncErr)
	case <-time.After(metricWait):
		t.Fatal("the API received no apply reports")
	}
	open := metrics()
	for name, want := range map[string]float64{metricConnected: 0, metricApplySuccesses: 1, metricApplyFailures: 1} {
		if open[name] != want {
			t.Errorf("%s before the API answers the inventory = %v, want %v", name, open[name], want)
		}
	}

	close(server.answer)
	for deadline := time.Now().Add(metricWait); metrics()[metricConnected] != 1; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s stayed 0 after the API answered the inventory", metricConnected)
		}
	}

	close(server.release)
	select {
	case <-done:
		if connect.CodeOf(*syncErr) != connect.CodeUnavailable {
			t.Fatalf("sync ended with %v, want the API's Unavailable", *syncErr)
		}
	case <-time.After(metricWait):
		t.Fatal("sync kept running after the API ended the stream")
	}
	if got := metrics()[metricConnected]; got != 0 {
		t.Errorf("%s after the stream ended = %v, want 0", metricConnected, got)
	}
}

// stalledTransport opens no stream: each request waits, unread, until it is canceled, so the
// agent's first Send blocks.
type stalledTransport struct {
	started chan struct{}
}

func (s stalledTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	close(s.started)
	<-request.Context().Done()
	return nil, request.Context().Err()
}

func TestOutboundBufferFillsWhileTheAPIHasNotAnswered(t *testing.T) {
	transport := stalledTransport{started: make(chan struct{})}
	client := agentv1connect.NewAgentServiceClient(connect.NewClient(
		connecthttp.NewTransport(&http.Client{Transport: transport}, "http://api.test"),
	))
	// The stream carries two messages: the empty inventory and the first heartbeat.
	a := syncAgent(t, client, 0)
	metrics := readMetrics(t, &a.stats)
	runSyncLoop(t, a)

	<-transport.started
	// One message blocks in Send; the other waits in the outbound buffer.
	deadline := time.Now().Add(metricWait)
	for metrics()[metricOutboundDepth] < 1 {
		if time.Now().After(deadline) {
			t.Fatalf("%s stayed below 1 behind the stalled stream", metricOutboundDepth)
		}
		runtime.Gosched()
	}
	if got := metrics()[metricConnected]; got != 0 {
		t.Errorf("%s while the API has not answered = %v, want 0", metricConnected, got)
	}
}
