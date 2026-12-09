package controller

import (
	"context"
	"fmt"
	"log/slog"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	egv1a1 "github.com/envoyproxy/gateway/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/team-loco/loco/controller/internal/managed"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const kindHTTPRoute = "HTTPRoute"

// ensureTraceSampling applies the gateway policy that samples the app route's new traces at the app's rate.
func (r *PlacementReconciler) ensureTraceSampling(ctx context.Context, app *locov1alpha1.Placement) error {
	err := r.applyBackendTrafficPolicy(ctx, traceSamplingPolicy(app, app.Namespace))
	if meta.IsNoMatchError(err) {
		slog.WarnContext(ctx, "gateway trace sampling skipped: the BackendTrafficPolicy API is not installed")
		return nil
	}
	return err
}

func (r *PlacementReconciler) applyBackendTrafficPolicy(
	ctx context.Context,
	policy *egv1a1.BackendTrafficPolicy,
) error {
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(policy)
	if err != nil {
		return fmt.Errorf("convert BackendTrafficPolicy: %w", err)
	}
	delete(object, "status")
	apply := client.ApplyConfigurationFromUnstructured(&unstructured.Unstructured{Object: object})
	if err := r.Apply(ctx, apply, managed.ApplyOptions()...); err != nil {
		return fmt.Errorf("apply BackendTrafficPolicy %s/%s: %w", policy.Namespace, policy.Name, err)
	}
	return nil
}

func traceSamplingPolicy(app *locov1alpha1.Placement, namespace string) *egv1a1.BackendTrafficPolicy {
	routeName := getRouteName(app)
	target := v1Gateway.LocalPolicyTargetReferenceWithSectionName{
		Group: v1Gateway.GroupName,
		Kind:  kindHTTPRoute,
		Name:  v1Gateway.ObjectName(routeName),
	}
	sampling := &v1Gateway.Fraction{
		Numerator:   app.Spec.Container().Observability.TraceSampling,
		Denominator: ptr.To[int32](tracePercentBase),
	}
	return &egv1a1.BackendTrafficPolicy{
		APIVersion: egv1a1.GroupVersion.String(),
		Kind:       egv1a1.KindBackendTrafficPolicy,
		Name:       routeName,
		Namespace:  namespace,
		Labels:     managedLabels(app),
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(app, locov1alpha1.GroupVersion.WithKind("Placement")),
		},
		Spec: egv1a1.BackendTrafficPolicySpec{
			TargetRefs: []v1Gateway.LocalPolicyTargetReferenceWithSectionName{target},
			Telemetry:  &egv1a1.BackendTelemetry{Tracing: &egv1a1.Tracing{SamplingFraction: sampling}},
		},
	}
}
