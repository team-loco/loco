package applier

import (
	"context"
	"testing"

	"github.com/team-loco/loco/agent/pkg/kube"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestEnvironmentSecretAccessPrecedesSecretReads(t *testing.T) {
	a := newTestApplier(t)
	underlying, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client does not support watches")
	}
	a.client = interceptor.NewClient(underlying, interceptor.Funcs{
		Get: func(
			ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, options ...client.GetOption,
		) error {
			if _, secret := obj.(*corev1.Secret); secret {
				binding := &rbacv1.RoleBinding{}
				bindingKey := client.ObjectKey{Namespace: key.Namespace, Name: a.access.SecretRole}
				if err := c.Get(ctx, bindingKey, binding); err != nil {
					t.Fatalf("Secret read before access granted: %v", err)
				}
				if binding.Labels[locolabels.LabelManagedBy] != kube.ManagedBy {
					t.Fatalf("unmanaged binding: %+v", binding.Labels)
				}
				wantRole := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: a.access.SecretRole}
				if binding.RoleRef != wantRole {
					t.Fatalf("role = %+v", binding.RoleRef)
				}
				if len(binding.Subjects) != 1 || binding.Subjects[0].Namespace != a.access.Namespace ||
					binding.Subjects[0].Name != a.access.ServiceAccount {
					t.Fatalf("subjects = %+v", binding.Subjects)
				}
			}
			return c.Get(ctx, key, obj, options...)
		},
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			t.Fatal("Apply listed cluster resources")
			return nil
		},
	})
	for range 2 {
		if err := a.ApplyPlacement(t.Context(), secretPlacement(t, 1, "synthetic")); err != nil {
			t.Fatal(err)
		}
	}
}
