package controller

import (
	"context"
	"fmt"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (r *PlacementReconciler) pruneServiceEnvSecrets(ctx context.Context, app *locov1alpha1.Placement) error {
	used := map[string]bool{}
	if ref := app.Spec.Container().EnvSecretRef; ref != nil {
		used[locov1alpha1.PlacementEnvSecretName(&app.Spec, ref.Revision)] = true
	}
	keep := func(spec corev1.PodSpec) {
		for _, container := range append(spec.InitContainers, spec.Containers...) {
			for _, source := range container.EnvFrom {
				if source.SecretRef != nil {
					used[source.SecretRef.Name] = true
				}
			}
		}
	}
	var deployment appsv1.Deployment
	key := client.ObjectKeyFromObject(app)
	if err := r.APIReader.Get(ctx, key, &deployment); err != nil {
		return fmt.Errorf("get deployment for env Secrets: %w", err)
	}
	keep(deployment.Spec.Template.Spec)
	options := []client.ListOption{client.InNamespace(app.Namespace), client.MatchingLabels{labelApp: app.Name}}
	var sets appsv1.ReplicaSetList
	if err := r.APIReader.List(ctx, &sets, options...); err != nil {
		return fmt.Errorf("list ReplicaSets for env Secrets: %w", err)
	}
	for _, set := range sets.Items {
		keep(set.Spec.Template.Spec)
	}
	var pods corev1.PodList
	if err := r.APIReader.List(ctx, &pods, options...); err != nil {
		return fmt.Errorf("list Pods for env Secrets: %w", err)
	}
	for _, pod := range pods.Items {
		keep(pod.Spec)
	}
	return r.pruneEnvSecrets(ctx, app, used)
}
