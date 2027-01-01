package applier

import (
	"context"
	"testing"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestEnvSecretOperationsStayInTheAgentNamespace(t *testing.T) {
	a := newTestApplier(t)
	base, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client cannot watch")
	}
	check := func(namespace string) {
		if namespace != testAgentNamespace {
			t.Fatalf("env Secret operation in %q", namespace)
		}
	}
	a.client = interceptor.NewClient(base, interceptor.Funcs{
		Get: func(
			ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
		) error {
			if _, secret := obj.(*corev1.Secret); secret {
				check(key.Namespace)
			}
			return c.Get(ctx, key, obj, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, secret := obj.(*corev1.Secret); secret {
				check(obj.GetNamespace())
			}
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if _, secret := obj.(*corev1.Secret); secret {
				check(obj.GetNamespace())
			}
			return c.Update(ctx, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, secret := obj.(*corev1.Secret); secret {
				check(obj.GetNamespace())
				options := (&client.DeleteOptions{}).ApplyOptions(opts)
				pre := options.Preconditions
				if pre == nil || pre.UID == nil || pre.ResourceVersion == nil {
					t.Fatal("staged Secret deletion lacks UID/resourceVersion preconditions")
				}
				if *pre.UID != obj.GetUID() || *pre.ResourceVersion != obj.GetResourceVersion() {
					t.Fatal("staged Secret deletion uses stale preconditions")
				}
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
	for _, revision := range []int64{1, 2} {
		if err := a.ApplyPlacement(t.Context(), secretPlacement(t, revision, "synthetic")); err != nil {
			t.Fatal(err)
		}
	}
	without := placement(t, testPlacementID, 3)
	without.Application = serviceApplication(t)
	if err := a.ApplyPlacement(t.Context(), without); err != nil {
		t.Fatal(err)
	}
}

func TestPruningRetainsASecretStagedDuringInventory(t *testing.T) {
	a := newTestApplier(t)
	base, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client cannot watch")
	}
	created := false
	a.client = interceptor.NewClient(base, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, sources := list.(*corev1.SecretList); sources && !created {
				created = true
				if err := c.Create(ctx, appliedApplication(2, true)); err != nil {
					return err
				}
				if err := c.Create(ctx, stagedSecret(2, "live")); err != nil {
					return err
				}
			}
			return c.List(ctx, list, opts...)
		},
	})
	if err := a.KeepWorkspaces(t.Context(), &agentv1.KeepWorkspaces{}); err != nil {
		t.Fatal(err)
	}
	source, err := a.envSecret(t)
	if err != nil || string(source.Data[databaseURLName]) != "live" {
		t.Fatalf("staged Secret during inventory = %+v, %v", source, err)
	}
}

func TestPruningRemovesUnreferencedStagedSecrets(t *testing.T) {
	kept := stagedSecret(2, "kept")
	orphan := kept.DeepCopy()
	orphan.Name = loco.StagedEnvSecretName("orphan")
	orphan.Labels[loco.KeyPlacementID] = "orphan"
	outside := orphan.DeepCopy()
	outside.Namespace = testNamespace
	a := newTestApplier(t, appliedApplication(2, true), kept, orphan, outside)
	if err := a.KeepWorkspaces(t.Context(), &agentv1.KeepWorkspaces{}); err != nil {
		t.Fatal(err)
	}
	var sources corev1.SecretList
	if err := a.client.List(t.Context(), &sources); err != nil {
		t.Fatal(err)
	}
	if len(sources.Items) != 2 {
		t.Fatalf("staged Secrets after pruning = %+v", sources.Items)
	}
	for _, source := range sources.Items {
		if source.Namespace == testAgentNamespace && source.Name != kept.Name {
			t.Fatalf("orphan staged Secret remains: %s", source.Name)
		}
	}
}
