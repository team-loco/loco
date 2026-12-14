package controller

import (
	"bytes"
	"context"
	"fmt"
	"maps"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (r *PlacementReconciler) pruneServiceEnvSecrets(ctx context.Context, app *locov1alpha1.Placement) error {
	used, err := serviceEnvSecretsInUse(ctx, r.Client, app)
	if apierrors.IsNotFound(err) {
		// The cache has not seen the Deployment this reconcile applied; a later reconcile prunes.
		return nil
	}
	if err != nil {
		return err
	}
	unused, err := r.unusedEnvSecrets(ctx, app, used)
	if err != nil || len(unused) == 0 {
		return err
	}
	// The cache can miss a ReplicaSet or Pod that still mounts a Secret, so the delete rests on live reads.
	used, err = serviceEnvSecretsInUse(ctx, r.APIReader, app)
	if err != nil {
		return err
	}
	return r.pruneEnvSecrets(ctx, app, used)
}

// serviceEnvSecretsInUse names the env Secrets the current revision, the Deployment, its ReplicaSets and Pods mount.
func serviceEnvSecretsInUse(
	ctx context.Context,
	reader client.Reader,
	app *locov1alpha1.Placement,
) (map[string]bool, error) {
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
	if err := reader.Get(ctx, key, &deployment); err != nil {
		return nil, fmt.Errorf("get deployment for env Secrets: %w", err)
	}
	keep(deployment.Spec.Template.Spec)
	options := []client.ListOption{client.InNamespace(app.Namespace), client.MatchingLabels{labelApp: app.Name}}
	var sets appsv1.ReplicaSetList
	if err := reader.List(ctx, &sets, options...); err != nil {
		return nil, fmt.Errorf("list ReplicaSets for env Secrets: %w", err)
	}
	for _, set := range sets.Items {
		keep(set.Spec.Template.Spec)
	}
	var pods corev1.PodList
	if err := reader.List(ctx, &pods, options...); err != nil {
		return nil, fmt.Errorf("list Pods for env Secrets: %w", err)
	}
	for _, pod := range pods.Items {
		keep(pod.Spec)
	}
	return used, nil
}

// serviceEnvSecretName reuses identical owned values so returning to a template preserves its ReplicaSet.
func (r *PlacementReconciler) serviceEnvSecretName(
	ctx context.Context,
	app *locov1alpha1.Placement,
	data map[string][]byte,
) (string, error) {
	revision := app.Spec.Container().EnvSecretRef.Revision
	name := locov1alpha1.PlacementEnvSecretName(&app.Spec, revision)
	var secrets corev1.SecretList
	if err := r.APIReader.List(
		ctx,
		&secrets,
		client.InNamespace(app.Namespace),
		client.MatchingLabels(managedLabels(app)),
	); err != nil {
		return "", fmt.Errorf("list reusable env Secrets: %w", err)
	}
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if !ownedByPlacement(app, secret) || !maps.EqualFunc(secret.Data, data, bytes.Equal) {
			continue
		}
		candidate, ok := locov1alpha1.EnvSecretRevision(secret.Labels)
		if !ok || candidate >= revision {
			continue
		}
		if secret.Name != locov1alpha1.PlacementEnvSecretName(&app.Spec, candidate) {
			continue
		}
		name, revision = secret.Name, candidate
	}
	return name, nil
}
