package controller

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	autoscalingv2ac "k8s.io/client-go/applyconfigurations/autoscaling/v2"
	"k8s.io/utils/ptr"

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
	if !resources.Scalers.Enabled || stopsService {
		hpa := &autoscalingv2.HorizontalPodAutoscaler{Name: name, Namespace: namespace}
		if err := r.Delete(ctx, hpa); err != nil && !apierrors.IsNotFound(err) {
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
	hpa := autoscalingv2ac.HorizontalPodAutoscaler(name, namespace).
		WithLabels(managedLabels(app)).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(spec)
	if err := r.Apply(ctx, hpa, managed.ApplyOptions()...); err != nil {
		return fmt.Errorf("apply autoscaler %s/%s: %w", namespace, name, err)
	}
	return nil
}
