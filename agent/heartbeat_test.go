package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/team-loco/loco/agent/pkg/cluster"
	"github.com/team-loco/loco/agent/pkg/domains"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

const (
	testHeartbeatInterval = 10 * time.Millisecond
	testHeartbeatWait     = 2 * time.Second
	testHeartbeatCount    = 3
	testServedDomain      = "apps.test"
	testGatewayNamespace  = "platform"
	testGateway           = "ingress"
	testRegion            = "us-ca-1"
	testGatewayGeneration = 1
	testGatewayAddress    = "203.0.113.7"
)

// testDomains returns a reporter for a gateway with one ready listener per app domain.
func testDomains(t *testing.T) *domains.Reporter {
	t.Helper()
	return testDomainsWith(t, interceptor.Funcs{})
}

// testDomainsWith returns testDomains' reporter, reading through funcs.
func testDomainsWith(t *testing.T, funcs interceptor.Funcs) *domains.Reporter {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := gatewayv1.Install(scheme); err != nil {
		t.Fatal(err)
	}
	ready := func(condition gatewayv1.ListenerConditionType) metav1.Condition {
		return metav1.Condition{
			Type:               string(condition),
			Status:             metav1.ConditionTrue,
			ObservedGeneration: testGatewayGeneration,
		}
	}
	gateway := &gatewayv1.Gateway{Name: testGateway, Namespace: testGatewayNamespace, Generation: testGatewayGeneration}
	gateway.Status.Addresses = []gatewayv1.GatewayStatusAddress{{Value: testGatewayAddress}}
	for i, domain := range testConfig().AppDomains {
		name := gatewayv1.SectionName(fmt.Sprintf("https-%d", i))
		host := gatewayv1.Hostname("*." + domain)
		gateway.Spec.Listeners = append(gateway.Spec.Listeners, gatewayv1.Listener{Name: name, Hostname: &host})
		gateway.Status.Listeners = append(gateway.Status.Listeners, gatewayv1.ListenerStatus{
			Name: name,
			Conditions: []metav1.Condition{
				ready(gatewayv1.ListenerConditionAccepted),
				ready(gatewayv1.ListenerConditionProgrammed),
			},
		})
	}
	reader := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(gateway).WithInterceptorFuncs(funcs).Build()
	return domains.New(reader, domains.Config{
		Namespace: testGatewayNamespace,
		Gateway:   testGateway,
		Domains:   testConfig().AppDomains,
	})
}

const (
	testStorageClass    = "disks"
	testVolumeFreeBytes = int64(5 << 30)
)

// testVolumeRoom is what a storage driver publishes for a node with testVolumeFreeBytes free.
func testVolumeRoom() *storagev1.CSIStorageCapacity {
	return &storagev1.CSIStorageCapacity{
		Name: "node", Namespace: "storage",
		StorageClassName: testStorageClass,
		Capacity:         resource.NewQuantity(testVolumeFreeBytes, resource.BinarySI),
	}
}

func testConfig() *Config {
	return &Config{
		Role:                clusterv1.ClusterRole_CLUSTER_ROLE_BUILDS,
		AppDomains:          []string{testServedDomain},
		Region:              testRegion,
		ObjectStore:         true,
		ObjectStoreHostname: testStoreHostname,
		VolumeStorageClass:  testStorageClass,
	}
}

func TestSendHeartbeatsEnqueuesOneAtOnceAndOneEveryInterval(t *testing.T) {
	inspector := cluster.NewInspector(fake.NewClientset(testVolumeRoom()), testAgentNamespace, "loco-controller")
	a := &Agent{
		inspector:         inspector,
		domains:           testDomains(t),
		cfg:               testConfig(),
		heartbeatInterval: testHeartbeatInterval,
	}
	ctx, cancel := context.WithCancel(t.Context())
	sent := make(chan *agentv1.SyncRequest)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		a.sendHeartbeats(ctx, func(msg *agentv1.SyncRequest) {
			select {
			case sent <- msg:
			case <-ctx.Done():
			}
		})
	}()

	for range testHeartbeatCount {
		select {
		case msg := <-sent:
			if msg.GetHeartbeat().GetRole() != clusterv1.ClusterRole_CLUSTER_ROLE_BUILDS {
				t.Fatalf("sent %v, want a heartbeat that reports the builds role", msg)
			}
			if !slices.Equal(msg.GetHeartbeat().GetDomains(), []string{testServedDomain}) {
				t.Fatalf("sent %v, want a heartbeat that reports %s", msg, testServedDomain)
			}
			if !msg.GetHeartbeat().GetObjectStore() {
				t.Fatalf("sent %v, want a heartbeat that reports the object store", msg)
			}
			if got := msg.GetHeartbeat().GetObjectStoreHostname(); got != testStoreHostname {
				t.Fatalf("sent object store hostname %q, want %s", got, testStoreHostname)
			}
			if got := msg.GetHeartbeat(); !got.GetVolumes() || got.GetVolumeLargestFreeBytes() != testVolumeFreeBytes {
				t.Fatalf("sent %v, want volumes with %d bytes free", msg, testVolumeFreeBytes)
			}
			if !slices.Equal(msg.GetHeartbeat().GetGatewayAddresses(), []string{testGatewayAddress}) {
				t.Fatalf("sent %v, want a heartbeat that reports the gateway address %s", msg, testGatewayAddress)
			}
		case <-time.After(testHeartbeatWait):
			t.Fatalf("no heartbeat within %s", testHeartbeatWait)
		}
	}

	cancel()
	select {
	case <-stopped:
	case <-time.After(testHeartbeatWait):
		t.Fatal("heartbeats kept going after the sync stream's context ended")
	}
}

func TestAFailedGatewayReadReportsTheLastRead(t *testing.T) {
	var failing atomic.Bool
	reporter := testDomainsWith(t, interceptor.Funcs{
		Get: func(
			ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
		) error {
			if failing.Load() {
				return errGatewayRead
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	a := &Agent{
		inspector: cluster.NewInspector(fake.NewClientset(), testAgentNamespace, "loco-controller"),
		domains:   reporter,
		cfg:       testConfig(),
	}
	if got := a.heartbeat(t.Context()); !slices.Equal(got.GetGatewayAddresses(), []string{testGatewayAddress}) ||
		got.GetGatewayUnread() {
		t.Fatalf("heartbeat %v, want the read address [%s]", got, testGatewayAddress)
	}
	failing.Store(true)
	got := a.heartbeat(t.Context())
	if !slices.Equal(got.GetDomains(), []string{testServedDomain}) ||
		!slices.Equal(got.GetGatewayAddresses(), []string{testGatewayAddress}) {
		t.Fatalf("after a failed read the heartbeat reports %v and %v, want the last read's [%s] and [%s]",
			got.GetDomains(), got.GetGatewayAddresses(), testServedDomain, testGatewayAddress)
	}
}

var errGatewayRead = errors.New("the API server is unavailable")

func TestAGatewayNeverReadIsReportedUnread(t *testing.T) {
	reporter := testDomainsWith(t, interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errGatewayRead
		},
	})
	a := &Agent{
		inspector: cluster.NewInspector(fake.NewClientset(), testAgentNamespace, "loco-controller"),
		domains:   reporter,
		cfg:       testConfig(),
	}
	got := a.heartbeat(t.Context())
	if !got.GetGatewayUnread() || len(got.GetDomains()) != 0 || len(got.GetGatewayAddresses()) != 0 {
		t.Fatalf("heartbeat %v, want it unread with no domains or addresses", got)
	}
}
