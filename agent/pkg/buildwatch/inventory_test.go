package buildwatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

func TestInventoryIncludesBuildBeforeWatchEvent(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).Build()
	staleFake := fake.NewClientBuilder().WithScheme(newScheme(t)).Build()
	w := newWatcher(c, staleFake, testConfig())
	w.Handle(t.Context(), &agentv1.SyncResponse{Message: &agentv1.SyncResponse_StartBuild{
		StartBuild: startMessage(testBuildID),
	}}, func(status *agentv1.BuildStatus) { t.Fatalf("create failed: %v", status) })
	if err := w.WithInventory(t.Context(), func(entries []*agentv1.InventoryBuild) error {
		t.Logf("created build with empty cache: inventory=%v", entries)
		if len(entries) != 1 || entries[0].GetBuildId() != testBuildID {
			t.Fatalf("inventory = %v, want the created build", entries)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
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
