package appwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/team-loco/loco/agent/pkg/kube"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const applicationsPath = "/apis/infra.loco.io/v1alpha1/namespaces/" + testNamespace + "/applications"

func inventoryAPI(tb testing.TB, applications http.HandlerFunc) http.Handler {
	tb.Helper()
	mux := http.NewServeMux()
	respond := func(path string, body any) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			writeInventoryJSON(tb, w, body)
		})
	}
	version := metav1.GroupVersionForDiscovery{
		GroupVersion: locoControllerV1.GroupVersion.String(), Version: "v1alpha1",
	}
	respond("/api", &metav1.APIVersions{Versions: []string{"v1"}})
	respond("/apis", &metav1.APIGroupList{Groups: []metav1.APIGroup{{
		Name: "infra.loco.io", Versions: []metav1.GroupVersionForDiscovery{version}, PreferredVersion: version,
	}}})
	respond("/apis/infra.loco.io/v1alpha1", &metav1.APIResourceList{
		GroupVersion: version.GroupVersion,
		APIResources: []metav1.APIResource{{Name: "applications", Kind: "Application", Namespaced: true}},
	})
	respond("/api/v1", &metav1.APIResourceList{
		GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "secrets", Kind: "Secret", Namespaced: true}},
	})
	respond("/api/v1/namespaces/"+testNamespace+"/secrets", &corev1.SecretList{APIVersion: "v1", Kind: "SecretList"})
	mux.HandleFunc("GET "+applicationsPath, applications)
	return mux
}

func writeInventoryJSON(tb testing.TB, w http.ResponseWriter, body any) {
	tb.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		tb.Error(err)
	}
}

func TestInventoryMatchesClusterAfterWatchError(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var changed atomic.Bool
	expire := make(chan struct{})
	watchFailed := make(chan struct{})
	server := httptest.NewServer(inventoryAPI(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("sendInitialEvents") == "true" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if query.Get("watch") == "true" {
			select {
			case <-expire:
				expired := apierrors.NewResourceExpired("watch history expired")
				expired.ErrStatus.Kind, expired.ErrStatus.APIVersion = "Status", "v1"
				writeInventoryJSON(t, w, watch.Event{Type: watch.Error, Object: &expired.ErrStatus})
			case <-ctx.Done():
			}
			return
		}
		items := []locoControllerV1.Application{*app("updated", "p1", "1"), *app("deleted", "p2", "1")}
		if changed.Load() {
			if query.Get("resourceVersion") != "" {
				close(watchFailed)
				<-r.Context().Done()
				return
			}
			items = []locoControllerV1.Application{*app("updated", "p1", "2"), *app("created", "p3", "1")}
		}
		writeInventoryJSON(t, w, &locoControllerV1.ApplicationList{
			APIVersion:      locoControllerV1.GroupVersion.String(),
			Kind:            "ApplicationList",
			ResourceVersion: "1",
			Items:           items,
		})
	}))
	defer server.Close()
	defer cancel()
	watcher, err := Start(ctx, &rest.Config{Host: server.URL}, testNamespace)
	if err != nil {
		t.Fatal(err)
	}
	assertInventory := func(want map[string]int64) {
		t.Helper()
		if err := watcher.WithInventory(ctx, func(inventory *agentv1.Inventory) error {
			got := make(map[string]int64)
			for _, entry := range inventory.GetEntries() {
				got[entry.GetPlacementId()] = entry.GetRevision()
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("inventory = %v, want cluster %v", got, want)
			}
			t.Logf("inventory = %v", got)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertInventory(map[string]int64{"p1": 1, "p2": 1})
	changed.Store(true)
	close(expire)
	select {
	case <-watchFailed:
	case <-ctx.Done():
		t.Fatal("reflector did not relist after watch error")
	}
	assertInventory(map[string]int64{"p1": 2, "p3": 1})
}

func BenchmarkInventoryLiveList(b *testing.B) {
	for _, count := range []int{1000, 100000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			items := make([]locoControllerV1.Application, count)
			for i := range items {
				application := app(fmt.Sprintf("resource-%d", i), fmt.Sprintf("placement-%d", i), "1")
				application.Spec = locoControllerV1.ApplicationSpec{
					Type: locoControllerV1.ResourceTypeService, ResourceID: application.Name,
					WorkspaceID: "workspace", EnvironmentID: "environment", DeploymentID: "deployment",
					ServiceSpec: &locoControllerV1.ServiceSpec{Deployment: &locoControllerV1.ServiceDeploymentSpec{
						Image: "example.invalid/app:v1", Platform: "linux/arm64", Port: new(int32(testPort)),
						Env: map[string]string{"CONFIG": strings.Repeat("x", 1024)},
					}},
				}
				items[i] = *application
			}
			body, err := json.Marshal(&locoControllerV1.ApplicationList{
				APIVersion:      locoControllerV1.GroupVersion.String(),
				Kind:            "ApplicationList",
				ResourceVersion: "1",
				Items:           items,
			})
			if err != nil {
				b.Fatal(err)
			}
			server := httptest.NewServer(inventoryAPI(b, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if _, writeErr := w.Write(body); writeErr != nil {
					b.Error(writeErr)
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()
			scheme, err := kube.NewScheme()
			if err != nil {
				b.Fatal(err)
			}
			reader, err := client.New(&rest.Config{Host: server.URL}, client.Options{Scheme: scheme})
			if err != nil {
				b.Fatal(err)
			}
			watcher := newWatcher(reader, testNamespace)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := watcher.WithInventory(ctx, func(inventory *agentv1.Inventory) error {
					if len(inventory.GetEntries()) != count {
						b.Fatalf("entries = %d, want %d", len(inventory.GetEntries()), count)
					}
					return nil
				}); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(body)), "response-bytes")
		})
	}
}
