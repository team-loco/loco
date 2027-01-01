package appwatch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/team-loco/loco/agent/pkg/kube"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const applicationsPath = "/apis/infra.loco.io/v1alpha1/placements"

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
		APIResources: []metav1.APIResource{{Name: "placements", Kind: "Placement", Namespaced: true}},
	})
	respond("/api/v1", &metav1.APIResourceList{
		GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "secrets", Kind: "Secret", Namespaced: true}},
	})
	respond(
		"/api/v1/namespaces/"+testAgentNamespace+"/secrets",
		&corev1.SecretList{APIVersion: "v1", Kind: "SecretList"},
	)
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

// servedWatch answers the informer's watch requests, holding each watch open with no events.
func servedWatch(w http.ResponseWriter, r *http.Request) bool {
	query := r.URL.Query()
	if query.Get("sendInitialEvents") == "true" {
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	if query.Get("watch") == "true" {
		<-r.Context().Done()
		return true
	}
	return false
}

func placementList(items ...locoControllerV1.Placement) *locoControllerV1.PlacementList {
	return &locoControllerV1.PlacementList{
		APIVersion:      locoControllerV1.GroupVersion.String(),
		Kind:            "PlacementList",
		ResourceVersion: "1",
		Items:           items,
	}
}

func TestInventoryMatchesClusterWhileCacheLags(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	var changed atomic.Bool
	server := httptest.NewServer(inventoryAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if servedWatch(w, r) {
			return
		}
		items := []locoControllerV1.Placement{*app("updated", "p1", "1"), *app("deleted", "p2", "1")}
		if changed.Load() {
			items = []locoControllerV1.Placement{*app("updated", "p1", "2"), *app("created", "p3", "1")}
		}
		writeInventoryJSON(t, w, placementList(items...))
	}))
	defer server.Close()
	defer cancel()
	watcher, err := Start(ctx, &rest.Config{Host: server.URL}, testAgentNamespace, false)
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
	assertInventory(map[string]int64{"p1": 2, "p3": 1})
}

func TestInventoryListsAllPages(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "complete"
		if expired {
			name = "expired snapshot"
		}
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(inventoryAPI(t, func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				if query.Get("limit") != "500" || query.Get("resourceVersion") != "" {
					t.Errorf("list query = %s, want limit=500 and current snapshot", r.URL.RawQuery)
				}
				start := 0
				switch query.Get("continue") {
				case "":
				case "snapshot-500":
					start = 500
				case "snapshot-1000":
					start = 1000
				default:
					t.Errorf("unexpected continuation %q", query.Get("continue"))
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				requests.Add(1)
				if expired && start == 500 {
					rejection := apierrors.NewResourceExpired("snapshot expired")
					rejection.ErrStatus.Kind, rejection.ErrStatus.APIVersion = "Status", "v1"
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusGone)
					writeInventoryJSON(t, w, &rejection.ErrStatus)
					return
				}
				end := min(start+500, 1001)
				items := make([]locoControllerV1.Placement, 0, end-start)
				for i := start; i < end; i++ {
					application := app("app-"+strconv.Itoa(i), "placement-"+strconv.Itoa(i), strconv.Itoa(i+1))
					missing := &locoControllerV1.EnvSecretRef{Name: "missing", Revision: 1}
					switch i {
					case 0:
						application.Spec.Type = locoControllerV1.ResourceTypeService
						application.Spec.ServiceSpec = &locoControllerV1.ServiceSpec{
							Deployment: &locoControllerV1.ServiceDeploymentSpec{EnvSecretRef: missing},
						}
					case 1000:
						application.Spec.Type = locoControllerV1.ResourceTypeBucket
						application.Spec.BucketSpec = &locoControllerV1.BucketSpec{EnvSecretRef: missing}
					}
					items = append(items, *application)
				}
				continuation := ""
				if end < 1001 {
					continuation = "snapshot-" + strconv.Itoa(end)
				}
				writeInventoryJSON(t, w, &locoControllerV1.PlacementList{
					APIVersion: locoControllerV1.GroupVersion.String(), Kind: "PlacementList",
					ResourceVersion: "1", Continue: continuation, Items: items,
				})
			}))
			defer server.Close()
			scheme, err := kube.NewScheme()
			if err != nil {
				t.Fatal(err)
			}
			reader, err := client.New(&rest.Config{Host: server.URL}, client.Options{Scheme: scheme})
			if err != nil {
				t.Fatal(err)
			}
			sent := false
			err = newWatcher(
				reader,
				testAgentNamespace,
			).WithInventory(t.Context(), func(inventory *agentv1.Inventory) error {
				sent = true
				if len(inventory.GetEntries()) != 1001 {
					t.Fatalf("entries = %d, want 1001", len(inventory.GetEntries()))
				}
				for i, entry := range inventory.GetEntries() {
					if entry.GetPlacementId() != "placement-"+strconv.Itoa(i) || entry.GetRevision() != int64(i+1) {
						t.Fatalf("entry %d = %v", i, entry)
					}
					if entry.GetEnvSecretPending() != (i == 0 || i == 1000) {
						t.Fatalf("entry %d Secret pending = %v", i, entry.GetEnvSecretPending())
					}
				}
				return nil
			})
			wantRequests := int32(3)
			if expired {
				wantRequests = 2
			}
			if got := requests.Load(); got != wantRequests {
				t.Fatalf("page requests = %d, want %d", got, wantRequests)
			}
			if expired {
				if !apierrors.IsResourceExpired(err) || sent {
					t.Fatalf("error = %v, sent = %v; want expired snapshot without sending", err, sent)
				}
				t.Log("expired page 2: no inventory sent")
				return
			}
			if err != nil || !sent {
				t.Fatalf("error = %v, sent = %v; want complete inventory", err, sent)
			}
			t.Log("three pages: all 1001 placements and Secret references preserved")
		})
	}
}

func TestInventoryBoundsListDuration(t *testing.T) {
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	lists := 0
	reader := fake.NewClientBuilder().
		WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > inventoryListTimeout {
					t.Fatal("inventory list has no bounded deadline")
				}
				lists++
				return c.List(ctx, list, opts...)
			},
		}).
		Build()
	if err := newWatcher(
		reader,
		testAgentNamespace,
	).WithInventory(t.Context(), func(*agentv1.Inventory) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if lists != 2 {
		t.Fatalf("lists = %d, want Placement and staged Secret lists", lists)
	}
}

func TestPlacementsReadsTheWatchCacheOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var lists atomic.Int32
	server := httptest.NewServer(inventoryAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if servedWatch(w, r) {
			return
		}
		lists.Add(1)
		writeInventoryJSON(t, w, placementList(*app("cached", "p1", "1")))
	}))
	defer server.Close()
	watcher, err := Start(ctx, &rest.Config{Host: server.URL}, testAgentNamespace, false)
	if err != nil {
		t.Fatal(err)
	}
	synced := lists.Load()
	var apps locoControllerV1.PlacementList
	if err := watcher.Placements().List(ctx, &apps); err != nil {
		t.Fatal(err)
	}
	if len(apps.Items) != 1 || apps.Items[0].Name != "cached" {
		t.Fatalf("Placements = %v, want the cached Placement", apps.Items)
	}
	if got := lists.Load(); got != synced {
		t.Fatalf("Placement list requests = %d after the read, want %d", got, synced)
	}
	var secrets corev1.SecretList
	if err := watcher.Placements().List(ctx, &secrets, client.InNamespace(testAgentNamespace)); err == nil {
		t.Fatal("reading Secrets through the Placement cache started a Secret informer")
	}
}
