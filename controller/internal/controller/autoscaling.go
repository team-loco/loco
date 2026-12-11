package controller

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	autoscalingv2ac "k8s.io/client-go/applyconfigurations/autoscaling/v2"
	"k8s.io/utils/ptr"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/controller/internal/managed"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func (r *PlacementReconciler) ensureAutoscaler(
	ctx context.Context,
	app *locov1alpha1.Placement,
	deployment *appsv1ac.DeploymentApplyConfiguration,
) error {
	name := *deployment.Name
	namespace := *deployment.Namespace
	resources := app.Spec.ServiceSpec.Resources
	stopsService := ptr.Deref(deployment.Spec.Paused, false) && ptr.Deref(deployment.Spec.Replicas, 0) == 0
	hpa := &autoscalingv2.HorizontalPodAutoscaler{Name: name, Namespace: namespace}
	if stopsService {
		// A stop can come before the cache sees a just-created HPA, which would scale the paused Deployment up.
		if err := client.IgnoreNotFound(r.Delete(ctx, hpa)); err != nil {
			return fmt.Errorf("delete autoscaler %s/%s: %w", namespace, name, err)
		}
		return nil
	}
	if !resources.Scalers.Enabled {
		if err := r.deleteCached(ctx, hpa); err != nil {
			return fmt.Errorf("delete autoscaler %s/%s: %w", namespace, name, err)
		}
		return nil
	}

	utilization := autoscalingv2ac.MetricTarget().
		WithType(autoscalingv2.UtilizationMetricType).
		WithAverageUtilization(resources.Scalers.CPUTarget)
	cpu := autoscalingv2ac.MetricSpec().
		WithType(autoscalingv2.ResourceMetricSourceType).
		WithResource(autoscalingv2ac.ResourceMetricSource().WithName(corev1.ResourceCPU).WithTarget(utilization))
	target := autoscalingv2ac.CrossVersionObjectReference().
		WithAPIVersion(appsv1.SchemeGroupVersion.String()).
		WithKind("Deployment").
		WithName(name)
	spec := autoscalingv2ac.HorizontalPodAutoscalerSpec().
		WithScaleTargetRef(target).
		WithMinReplicas(resources.Replicas.Min).
		WithMaxReplicas(resources.Replicas.Max).
		WithMetrics(cpu)
	desired := autoscalingv2ac.HorizontalPodAutoscaler(name, namespace).
		WithLabels(managedLabels(app)).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(spec)
	if err := r.Apply(ctx, desired, managed.ApplyOptions()...); err != nil {
		return fmt.Errorf("apply autoscaler %s/%s: %w", namespace, name, err)
	}
	return nil
}
