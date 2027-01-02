package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/team-loco/loco/controller/internal/managed"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/k8sapi/volumepool"
)

// errCacheBehind marks a write the apiserver refused because the cached copy it started from was out of date.
var errCacheBehind = errors.New("the cache is behind the apiserver")

const cacheBehindRequeue = time.Second

// cacheBehind marks an update conflict, which a stale cached read causes and a retry fixes.
func cacheBehind(err error) error {
	if apierrors.IsConflict(err) {
		return fmt.Errorf("%w: %w", errCacheBehind, err)
	}
	return err
}

func CacheOptions(locoNamespace, pullSecretName string, registryTokenMode bool) cache.Options {
	managedSet := labels.Set(managed.Labels())
	managedSelector := labels.SelectorFromSet(managedSet)
	managedObjects := cache.ByObject{Label: managedSelector}
	secrets := managedObjects
	if locoNamespace != "" && pullSecretName != "" {
		everything := labels.Everything()
		pullSecretSelector := fields.OneTermEqualSelector("metadata.name", pullSecretName)
		secrets = cache.ByObject{
			Label: managedSelector,
			Namespaces: map[string]cache.Config{
				locoNamespace:       {LabelSelector: everything, FieldSelector: pullSecretSelector},
				cache.AllNamespaces: {},
			},
		}
	}
	if locoNamespace != "" && registryTokenMode {
		registryPull, err := labels.NewRequirement(locov1alpha1.LabelRegistryPull, selection.Exists, nil)
		if err != nil {
			panic(fmt.Errorf("select registry pull secrets: %w", err))
		}
		registryPullSelector := labels.NewSelector().Add(*registryPull)
		secrets = cache.ByObject{
			Label: managedSelector,
			Namespaces: map[string]cache.Config{
				locoNamespace:       {LabelSelector: registryPullSelector},
				cache.AllNamespaces: {},
			},
		}
	}
	podSet := labels.Set{
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
		managed.LabelComponent:    componentPlacement,
	}
	podSelector := labels.SelectorFromSet(podSet)
	placementPods := cache.ByObject{Label: podSelector}
	jobSet := labels.Set{
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
		managed.LabelComponent:    componentJob,
	}
	runJobs := cache.ByObject{Label: labels.SelectorFromSet(jobSet)}
	stripManagedFields := cache.TransformStripManagedFields()
	return cache.Options{
		DefaultTransform: stripManagedFields,
		ByObject: map[client.Object]cache.ByObject{
			&corev1.Namespace{}:                      {Label: workspaceNamespaceSelector()},
			&corev1.Secret{}:                         secrets,
			&corev1.Service{}:                        managedObjects,
			&corev1.ServiceAccount{}:                 managedObjects,
			&corev1.PersistentVolumeClaim{}:          managedObjects,
			&corev1.PersistentVolume{}:               {Transform: volumepool.Compact},
			&networkingv1.NetworkPolicy{}:            managedObjects,
			&appsv1.Deployment{}:                     managedObjects,
			&batchv1.Job{}:                           runJobs,
			&appsv1.ReplicaSet{}:                     placementPods,
			&autoscalingv2.HorizontalPodAutoscaler{}: managedObjects,
			&v1Gateway.HTTPRoute{}:                   managedObjects,
			&corev1.Pod{}:                            placementPods,
			&eventsv1.Event{}: {
				Field:     fields.OneTermEqualSelector("regarding.kind", podKind),
				Transform: trimPodEvent,
			},
		},
	}
}

func workspaceNamespaceSelector() labels.Selector {
	workspace, err := labels.NewRequirement(locolabels.LabelWorkspaceID, selection.Exists, nil)
	if err != nil {
		panic(err)
	}
	return labels.SelectorFromSet(labels.Set{
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
		locolabels.LabelLocoApp:   namespaceAppLabelValue,
	}).Add(*workspace)
}

func placementForObject(_ context.Context, obj client.Object) []reconcile.Request {
	name := obj.GetLabels()[labelApp]
	for _, owner := range obj.GetOwnerReferences() {
		if owner.APIVersion == locov1alpha1.GroupVersion.String() && owner.Kind == "Placement" {
			name = owner.Name
			break
		}
	}
	if name == "" {
		return nil
	}
	namespace := obj.GetNamespace()
	key := types.NamespacedName{Namespace: namespace, Name: name}
	return []reconcile.Request{{NamespacedName: key}}
}

// podPlacementsIndex selects the Placements that run pods; a cluster can hold many more
// buckets and volumes, which need nothing from their environment and stay out of environment-wide fan-outs.
const (
	podPlacementsIndex = "loco.placement.runsPods"
	podPlacementsValue = "true"
)

func indexPodPlacements(ctx context.Context, indexer client.FieldIndexer) error {
	if err := indexer.IndexField(ctx, &locov1alpha1.Placement{}, podPlacementsIndex, placementRunsPods); err != nil {
		return fmt.Errorf("index Placements that run pods: %w", err)
	}
	return nil
}

func placementRunsPods(obj client.Object) []string {
	app := obj.(*locov1alpha1.Placement) //nolint:errcheck // The index takes Placements only.
	if !runsPods(app) {
		return nil
	}
	return []string{podPlacementsValue}
}

func runsPods(app *locov1alpha1.Placement) bool {
	return app.Spec.Type != locov1alpha1.ResourceTypeBucket && app.Spec.Type != locov1alpha1.ResourceTypeVolume
}

func (r *PlacementReconciler) placementPerEnvironment(ctx context.Context, _ client.Object) []reconcile.Request {
	var apps locov1alpha1.PlacementList
	if err := r.List(ctx, &apps, client.MatchingFields{podPlacementsIndex: podPlacementsValue}); err != nil {
		slog.WarnContext(ctx, "failed to list Placements for an environment-wide change", "error", err)
		return nil
	}
	seen := make(map[string]bool, len(apps.Items))
	var requests []reconcile.Request
	for i := range apps.Items {
		app := &apps.Items[i]
		if seen[app.Spec.EnvironmentID] || !app.DeletionTimestamp.IsZero() {
			continue
		}
		if err := app.Spec.Validate(); err != nil {
			continue
		}
		seen[app.Spec.EnvironmentID] = true
		key := client.ObjectKeyFromObject(app)
		requests = append(requests, reconcile.Request{NamespacedName: key})
	}
	return requests
}
