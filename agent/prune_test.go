package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/team-loco/loco/agent/pkg/applier"
	"github.com/team-loco/loco/agent/pkg/buildwatch"
	"github.com/team-loco/loco/agent/pkg/cluster"
	"github.com/team-loco/loco/agent/pkg/jobwatch"
	"github.com/team-loco/loco/agent/pkg/kube"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
)

const testPrunes = 3

type pruneSyncServer struct {
	agentv1connect.UnimplementedAgentServiceHandler
	streams atomic.Int32
	refused <-chan struct{}
	done    chan struct{}
}

// Sync waits for the agent to report its empty environment, asks it to prune that one, whose namespace the agent
// cannot delete, waits for each refusal, then asks again.
func (s *pruneSyncServer) Sync(ctx context.Context, stream agentv1connect.AgentServiceSyncServerStream) error {
	if s.streams.Add(1) > 1 {
		return connect.NewError(connect.CodeAborted, errTestStreamDropped.Error())
	}
	var empty []string
	for empty == nil {
		msg, err := stream.Receive()
		if err != nil {
			return err
		}
		empty = msg.GetEmptyEnvironments().GetEnvironmentIds()
	}
	prune := &agentv1.SyncResponse{Message: &agentv1.SyncResponse_Prune{Prune: &agentv1.Prune{EnvironmentIds: empty}}}
	for range testPrunes {
		if err := stream.Send(prune); err != nil {
			return err
		}
		select {
		case <-s.refused:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	close(s.done)
	<-ctx.Done()
	return ctx.Err()
}

func TestSyncStreamOutlivesAPruneTheClusterRefuses(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	dropped := &corev1.Namespace{Name: "dropped", Labels: map[string]string{
		locolabels.LabelManagedBy:     locolabels.ControllerManagedBy,
		locolabels.LabelLocoApp:       strconv.FormatBool(true),
		locolabels.LabelWorkspaceID:   "dropped-workspace",
		locolabels.LabelEnvironmentID: "dropped-environment",
	}}
	refused := make(chan struct{})
	clusterClient := fakeclient.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(dropped).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
				refused <- struct{}{}
				return apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, "dropped", nil)
			},
		}).
		Build()
	handler := &pruneSyncServer{refused: refused, done: make(chan struct{})}
	server := connect.NewServer()
	agentv1connect.RegisterAgentServiceHandler(server, handler)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	cfg := testConfig()
	cfg.InventoryInterval = time.Hour
	cfg.ReconcileRetryBaseDelay = time.Second
	cfg.ReconcileRetryMaxDelay = time.Second
	cfg.SyncOutboundBuffer = 4
	cfg.BuildQueueSize = 4
	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	a := &Agent{
		cfg:               cfg,
		client:            agentv1connect.NewAgentServiceClient(connect.NewClient(transport)),
		applier:           applier.NewWithClient(clusterClient, testAgentNamespace, testAgentNamespace, nil),
		watcher:           bootstrapWatcher(t, ctx, 0),
		jobs:              jobwatch.New(nil),
		builds:            buildwatch.Disabled{},
		inspector:         cluster.NewInspector(fake.NewClientset(), testAgentNamespace, "loco-controller"),
		domains:           testDomains(t),
		heartbeatInterval: time.Hour,
	}
	syncErr := make(chan error, 1)
	go func() { syncErr <- a.syncLoop(ctx) }()
	select {
	case <-handler.done:
	case err := <-syncErr:
		t.Fatalf("sync stream ended after a refused prune: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the agent did not retry the prune on the open stream")
	}
	cancel()
	if err := <-syncErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("sync ended with %v, want cancellation", err)
	}
	if got := handler.streams.Load(); got != 1 {
		t.Fatalf("sync streams = %d, want 1", got)
	}
	t.Logf("%d refused prunes on one open stream", testPrunes)
}

func TestQueuePruneAddsToARequestNotYetTaken(t *testing.T) {
	prunes := make(chan *agentv1.Prune, 1)
	queueMerged(prunes, &agentv1.Prune{
		OrphanPlacementIds: []string{"first"}, FailedDeletePlacementIds: []string{"failed"},
	})
	queueMerged(prunes, &agentv1.Prune{EnvironmentIds: []string{"empty"}, OrphanPlacementIds: []string{"second"}})
	got := <-prunes
	want := &agentv1.Prune{
		EnvironmentIds:           []string{"empty"},
		OrphanPlacementIds:       []string{"first", "second"},
		FailedDeletePlacementIds: []string{"failed"},
	}
	if !proto.Equal(got, want) {
		t.Fatalf("queued prune = %v, want %v", got, want)
	}
}
