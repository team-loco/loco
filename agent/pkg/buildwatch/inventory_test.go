package buildwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

// The API DB regression uses this fixture to cross the agent module boundary.
func TestBuildInventoryAfterCreateFixture(t *testing.T) {
	input := os.Getenv("LOCO_TEST_BUILD_START")
	if input == "" {
		t.Skip("started by the API build inventory regression")
	}
	data, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	var start agentv1.StartBuild
	if err = json.Unmarshal(data, &start); err != nil {
		t.Fatal(err)
	}
	entries := inventoryAfterCreate(t, &start)
	data, err = json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(os.Getenv("LOCO_TEST_BUILD_INVENTORY"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInventoryIncludesBuildBeforeWatchEvent(t *testing.T) {
	entries := inventoryAfterCreate(t, startMessage(testBuildID))
	if len(entries) != 1 || entries[0].GetBuildId() != testBuildID {
		t.Fatalf("inventory = %v, want the created build", entries)
	}
}

func inventoryAfterCreate(t *testing.T, start *agentv1.StartBuild) []*agentv1.InventoryBuild {
	t.Helper()
	var mu sync.Mutex
	var created *loco.Build
	version := loco.GroupVersion.String()
	buildsPath := "/apis/" + version + "/namespaces/" + testNamespace + "/builds"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var response any
		switch r.URL.Path {
		case "/api":
			response = &metav1.APIVersions{Versions: []string{"v1"}}
		case "/apis":
			gv := metav1.GroupVersionForDiscovery{GroupVersion: version, Version: loco.GroupVersion.Version}
			response = &metav1.APIGroupList{Groups: []metav1.APIGroup{{Name: loco.GroupVersion.Group,
				Versions: []metav1.GroupVersionForDiscovery{gv}, PreferredVersion: gv}}}
		case "/apis/" + version:
			response = &metav1.APIResourceList{GroupVersion: version, APIResources: []metav1.APIResource{{
				Name: "builds", Kind: createdBuild, Namespaced: true, Verbs: []string{"list", "watch", "create"},
			}}}
		case buildsPath:
			if r.URL.Query().Get("watch") == "true" {
				if r.URL.Query().Get("sendInitialEvents") == "true" {
					w.WriteHeader(http.StatusBadRequest)
					response = &metav1.Status{
						Status: "Failure",
						Code:   http.StatusBadRequest,
						Reason: metav1.StatusReasonBadRequest,
					}
					break
				}
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Error(err)
				}
				<-r.Context().Done()
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if r.Method == http.MethodPost {
				var build loco.Build
				if err := json.NewDecoder(r.Body).Decode(&build); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				build.ResourceVersion = "2"
				created = &build
				w.WriteHeader(http.StatusCreated)
				response = created
			} else {
				list := &loco.BuildList{APIVersion: version, Kind: "BuildList", ResourceVersion: "2"}
				if created != nil {
					list.Items = []loco.Build{*created}
				}
				response = list
			}
		default:
			t.Errorf("unexpected Kubernetes request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	watcher, err := Start(ctx, &rest.Config{Host: srv.URL}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	watcher.Handle(
		ctx,
		&agentv1.SyncResponse{Message: &agentv1.SyncResponse_StartBuild{StartBuild: start}},
		func(status *agentv1.BuildStatus) {
			t.Errorf("create failed: %v", status)
		},
	)
	mu.Lock()
	exists := created != nil
	mu.Unlock()
	if !exists {
		t.Fatal("Build create did not reach the API server")
	}
	var entries []*agentv1.InventoryBuild
	if err := watcher.WithInventory(ctx, func(inventory []*agentv1.InventoryBuild) error {
		entries = inventory
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestInventoryPagesBuilds(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed_page_%t", fail), func(t *testing.T) {
			calls := 0
			c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, _ client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					options := (&client.ListOptions{}).ApplyOptions(opts)
					if options.Limit != inventoryPageSize || options.Namespace != testNamespace {
						t.Fatalf("list options = %+v", options)
					}
					if _, ok := ctx.Deadline(); !ok {
						t.Fatal("inventory list has no deadline")
					}
					page, ok := list.(*loco.BuildList)
					if !ok {
						t.Fatalf("unexpected list type %T", list)
					}
					calls++
					switch calls {
					case 1:
						if options.Continue != "" {
							t.Fatalf("first page continues from %q", options.Continue)
						}
						page.Items = []loco.Build{
							*build(buildName(testBuildID), testBuildID, ""),
							*build("external", testOtherID, loco.BuildPhaseRunning),
						}
						page.Continue = "next-page"
					case 2:
						if options.Continue != "next-page" {
							t.Fatalf("second page continues from %q", options.Continue)
						}
						if fail {
							return apierrors.NewServiceUnavailable("list unavailable")
						}
						page.Items = []loco.Build{*build(buildName(testOtherID), testOtherID, loco.BuildPhaseRunning)}
					default:
						t.Fatalf("unexpected page %d", calls)
					}
					return nil
				},
			}).Build()
			w := newWatcher(c, nil, testConfig())
			called := false
			err := w.WithInventory(t.Context(), func(entries []*agentv1.InventoryBuild) error {
				called = true
				if len(entries) != 2 {
					t.Fatalf("inventory = %v, want both pages", entries)
				}
				if entries[0].GetBuildId() != testBuildID ||
					entries[0].GetPhase() != agentv1.BuildPhase_BUILD_PHASE_PENDING {
					t.Fatalf("first entry = %v", entries[0])
				}
				if entries[1].GetBuildId() != testOtherID ||
					entries[1].GetPhase() != agentv1.BuildPhase_BUILD_PHASE_RUNNING {
					t.Fatalf("second entry = %v", entries[1])
				}
				return nil
			})
			if calls != 2 {
				t.Fatalf("listed %d pages, want 2", calls)
			}
			if fail {
				if !apierrors.IsServiceUnavailable(err) || called {
					t.Fatalf("failed list: callback=%t, err=%v", called, err)
				}
			} else if err != nil || !called {
				t.Fatalf("complete list: callback=%t, err=%v", called, err)
			}
		})
	}
}

func TestInventoryListTimeout(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}).Build()
	cfg := testConfig()
	cfg.InventoryTimeout = time.Millisecond
	w := newWatcher(c, nil, cfg)
	err := w.WithInventory(t.Context(), func([]*agentv1.InventoryBuild) error {
		t.Fatal("timed out list sent inventory")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("inventory error = %v, want deadline exceeded", err)
	}
}
