package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// appliedSpecInputs is everything the spec steps of a service reconcile act on.
type appliedSpecInputs struct {
	Generation  int64               `json:"generation"`
	Annotations map[string]string   `json:"annotations"`
	Settings    appliedSpecSettings `json:"settings"`
	// Objects maps each owned object to the version the cache holds, "" when it holds none.
	Objects map[string]string `json:"objects"`
}

type appliedSpecSettings struct {
	LocoNamespace      string `json:"locoNamespace"`
	PullSecretName     string `json:"pullSecretName"`
	RegistryTokenMode  bool   `json:"registryTokenMode"`
	Gateway            string `json:"gateway"`
	TelemetryNamespace string `json:"telemetryNamespace"`
	CollectorService   string `json:"collectorService"`
	CollectorGRPCPort  int32  `json:"collectorGrpcPort"`
	CollectorHTTPPort  int32  `json:"collectorHttpPort"`
	MinReadySeconds    int32  `json:"minReadySeconds"`
	DrainSeconds       int32  `json:"drainSeconds"`
}

// appliedSpec digests the inputs of a service's spec steps; an outside edit to an owned object changes it too.
func (r *PlacementReconciler) appliedSpec(ctx context.Context, app *locov1alpha1.Placement) (string, error) {
	inputs := appliedSpecInputs{
		Generation:  app.Generation,
		Annotations: app.Annotations,
		Settings: appliedSpecSettings{
			LocoNamespace:      r.LocoNamespace,
			PullSecretName:     r.PullSecretName,
			RegistryTokenMode:  r.RegistryTokenMode,
			Gateway:            r.Gateway,
			TelemetryNamespace: r.Telemetry.Namespace,
			CollectorService:   r.Telemetry.CollectorService,
			CollectorGRPCPort:  r.Telemetry.GRPCPort,
			CollectorHTTPPort:  r.Telemetry.HTTPPort,
			MinReadySeconds:    r.MinReadySeconds,
			DrainSeconds:       r.DrainSeconds,
		},
		Objects: make(map[string]string),
	}
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	namespace := app.Namespace
	owned := map[string]client.Object{
		"serviceaccount":   &corev1.ServiceAccount{Name: name, Namespace: namespace},
		"deployment":       &appsv1.Deployment{Name: name, Namespace: namespace},
		"service":          &corev1.Service{Name: name, Namespace: namespace},
		"autoscaler":       &autoscalingv2.HorizontalPodAutoscaler{Name: name, Namespace: namespace},
		"gateway-policy":   &networkingv1.NetworkPolicy{Name: getGatewayPolicyName(app), Namespace: namespace},
		"route":            &v1Gateway.HTTPRoute{Name: getRouteName(app), Namespace: namespace},
		"pull-secret-copy": &corev1.Secret{Name: workspacePullSecretName, Namespace: namespace},
	}
	if private := locov1alpha1.PrivateServiceName(app.Spec.Slug); private != "" {
		owned["private-service"] = &corev1.Service{Name: private, Namespace: namespace}
	}
	if r.copiesPullSecret() {
		source := r.pullSecretSource(app)
		owned["pull-secret"] = &corev1.Secret{Name: source.Name, Namespace: source.Namespace}
	}
	for key, obj := range owned {
		version, err := r.cachedVersion(ctx, obj)
		if err != nil {
			return "", err
		}
		inputs.Objects[key] = version
	}
	var secrets corev1.SecretList
	if err := r.List(ctx, &secrets, client.InNamespace(namespace), client.MatchingLabels(managedLabels(app)),
		client.HasLabels{locov1alpha1.KeyPlacementRevision}); err != nil {
		return "", fmt.Errorf("list cached env Secrets: %w", err)
	}
	for i := range secrets.Items {
		inputs.Objects["env-secret/"+secrets.Items[i].Name] = secrets.Items[i].ResourceVersion
	}
	raw, err := json.Marshal(inputs)
	if err != nil {
		return "", fmt.Errorf("encode the applied spec: %w", err)
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

// cachedVersion is what changes when an outside edit reaches obj, "" when the cache holds no obj.
func (r *PlacementReconciler) cachedVersion(ctx context.Context, obj client.Object) (string, error) {
	err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get cached %T %s: %w", obj, client.ObjectKeyFromObject(obj), err)
	}
	switch obj.(type) {
	case *appsv1.Deployment, *autoscalingv2.HorizontalPodAutoscaler, *v1Gateway.HTTPRoute:
		// Status writes move these objects' resourceVersion; their generation moves only with the spec.
		raw, err := json.Marshal([]any{
			obj.GetUID(), obj.GetGeneration(), obj.GetLabels(), obj.GetAnnotations(), obj.GetOwnerReferences(),
		})
		return string(raw), err
	default:
		return string(obj.GetUID()) + "/" + obj.GetResourceVersion(), nil
	}
}

// deploymentApplyConfiguration turns a cached Deployment into the form a server-side apply returns.
func deploymentApplyConfiguration(deployment *appsv1.Deployment) (*appsv1ac.DeploymentApplyConfiguration, error) {
	raw, err := json.Marshal(deployment)
	if err != nil {
		return nil, fmt.Errorf("encode deployment %s/%s: %w", deployment.Namespace, deployment.Name, err)
	}
	dep := &appsv1ac.DeploymentApplyConfiguration{}
	if err := json.Unmarshal(raw, dep); err != nil {
		return nil, fmt.Errorf("decode deployment %s/%s: %w", deployment.Namespace, deployment.Name, err)
	}
	return dep, nil
}
