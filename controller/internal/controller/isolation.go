package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"

	"k8s.io/apimachinery/pkg/api/equality"
	"sigs.k8s.io/controller-runtime/pkg/client"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/intstr"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	networkingv1ac "k8s.io/client-go/applyconfigurations/networking/v1"

	"github.com/team-loco/loco/controller/internal/isolation"
	"github.com/team-loco/loco/controller/internal/managed"
	"github.com/team-loco/loco/controller/internal/tracing"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	namespaceAppLabelValue  = "true"
	labelNamespaceName      = "kubernetes.io/metadata.name"
	labelGatewayName        = "gateway.envoyproxy.io/owning-gateway-name"
	labelGatewayNamespace   = "gateway.envoyproxy.io/owning-gateway-namespace"
	labelAppKubernetesName  = "app.kubernetes.io/name"
	policyEnvironmentAccess = "allow-environment"
	// policyWorkspaceAccess let every environment of a workspace reach the others. The controller
	// deletes it from namespaces that still carry it.
	policyWorkspaceAccess = "allow-workspace"
	policyTelemetryEgress = "allow-telemetry-egress"
	policyGatewayEgress   = "allow-gateway-egress"
)

func environmentNamespaceLabels(app *locov1alpha1.Placement) map[string]string {
	return locolabels.EnvironmentNamespaceLabels(app.Spec.OrganizationID, app.Spec.WorkspaceID, app.Spec.EnvironmentID)
}

func workspaceObjectLabels(app *locov1alpha1.Placement) map[string]string {
	return map[string]string{
		locolabels.LabelManagedBy:   locolabels.ControllerManagedBy,
		locolabels.LabelWorkspaceID: app.Spec.WorkspaceID,
	}
}

// unprivilegedPortStartSysctl is a namespaced safe sysctl. Setting it to 0 lets a non-root
// process with every capability dropped bind any port.
const unprivilegedPortStartSysctl = "net.ipv4.ip_unprivileged_port_start"

func podSecurityContext() *corev1ac.PodSecurityContextApplyConfiguration {
	seccomp := corev1ac.SeccompProfile().WithType(corev1.SeccompProfileTypeRuntimeDefault)
	return corev1ac.PodSecurityContext().
		WithSeccompProfile(seccomp).
		WithSysctls(corev1ac.Sysctl().WithName(unprivilegedPortStartSysctl).WithValue("0"))
}

func containerSecurityContext() *corev1ac.SecurityContextApplyConfiguration {
	capabilities := corev1ac.Capabilities().WithDrop("ALL")
	return corev1ac.SecurityContext().
		WithAllowPrivilegeEscalation(false).
		WithCapabilities(capabilities)
}

func tcpPort(port intstr.IntOrString) *networkingv1ac.NetworkPolicyPortApplyConfiguration {
	return networkingv1ac.NetworkPolicyPort().
		WithProtocol(corev1.ProtocolTCP).
		WithPort(port)
}

func namespacedPodPeer(
	namespace string,
	podLabels map[string]string,
) *networkingv1ac.NetworkPolicyPeerApplyConfiguration {
	namespaceLabels := map[string]string{labelNamespaceName: namespace}
	namespaceSelector := metav1ac.LabelSelector().WithMatchLabels(namespaceLabels)
	podSelector := metav1ac.LabelSelector().WithMatchLabels(podLabels)
	return networkingv1ac.NetworkPolicyPeer().
		WithNamespaceSelector(namespaceSelector).
		WithPodSelector(podSelector)
}

// environmentPeer selects every pod in the environment's namespaces, so one environment never
// reaches another, including another environment of the same workspace.
func environmentPeer(environmentID string) *networkingv1ac.NetworkPolicyPeerApplyConfiguration {
	namespaces := metav1ac.LabelSelector().WithMatchLabels(map[string]string{
		locolabels.LabelEnvironmentID: environmentID,
		locolabels.LabelManagedBy:     locolabels.ControllerManagedBy,
		locolabels.LabelLocoApp:       namespaceAppLabelValue,
	})
	return networkingv1ac.NetworkPolicyPeer().
		WithNamespaceSelector(namespaces).
		WithPodSelector(metav1ac.LabelSelector())
}

func (r *PlacementReconciler) environmentNetworkPolicies(
	app *locov1alpha1.Placement,
	exclusions isolation.EgressExclusions,
) []*networkingv1ac.NetworkPolicyApplyConfiguration {
	namespace := app.Namespace
	labels := workspaceObjectLabels(app)
	ingress := networkingv1.PolicyTypeIngress
	egress := networkingv1.PolicyTypeEgress

	denyAll := isolation.DenyAllSpec()

	environmentIngress := networkingv1ac.NetworkPolicyIngressRule().WithFrom(environmentPeer(app.Spec.EnvironmentID))
	environmentEgress := networkingv1ac.NetworkPolicyEgressRule().WithTo(environmentPeer(app.Spec.EnvironmentID))
	environmentAccess := networkingv1ac.NetworkPolicySpec().
		WithPolicyTypes(ingress, egress).
		WithIngress(environmentIngress).
		WithEgress(environmentEgress)

	dnsEgress := isolation.DNSEgressSpec()

	telemetryLabels := map[string]string{labelAppKubernetesName: r.Telemetry.CollectorService}
	telemetryPeer := namespacedPodPeer(r.Telemetry.Namespace, telemetryLabels)
	grpcPort := tcpPort(intstr.FromInt32(r.Telemetry.GRPCPort))
	httpPort := tcpPort(intstr.FromInt32(r.Telemetry.HTTPPort))
	telemetryRule := networkingv1ac.NetworkPolicyEgressRule().
		WithTo(telemetryPeer).
		WithPorts(grpcPort, httpPort)
	telemetryEgress := networkingv1ac.NetworkPolicySpec().WithPolicyTypes(egress).WithEgress(telemetryRule)

	gatewayRule := networkingv1ac.NetworkPolicyEgressRule().WithTo(r.gatewayPeer())
	gatewayEgress := networkingv1ac.NetworkPolicySpec().WithPolicyTypes(egress).WithEgress(gatewayRule)

	internetEgress := isolation.InternetEgressSpec(exclusions)

	return []*networkingv1ac.NetworkPolicyApplyConfiguration{
		isolation.NamespacePolicy(isolation.PolicyDefaultDeny, namespace, labels, denyAll),
		isolation.NamespacePolicy(policyEnvironmentAccess, namespace, labels, environmentAccess),
		isolation.NamespacePolicy(isolation.PolicyDNSEgress, namespace, labels, dnsEgress),
		isolation.NamespacePolicy(policyTelemetryEgress, namespace, labels, telemetryEgress),
		isolation.NamespacePolicy(policyGatewayEgress, namespace, labels, gatewayEgress),
		isolation.NamespacePolicy(isolation.PolicyInternetEgress, namespace, labels, internetEgress),
	}
}

// gatewayPeer is the gateway's proxy pods, which serve every app's public hostname.
func (r *PlacementReconciler) gatewayPeer() *networkingv1ac.NetworkPolicyPeerApplyConfiguration {
	gatewayLabels := map[string]string{
		labelGatewayName:      r.Gateway,
		labelGatewayNamespace: r.LocoNamespace,
	}
	return namespacedPodPeer(r.LocoNamespace, gatewayLabels)
}

func (r *PlacementReconciler) ensureEnvironmentNetworkPolicies(
	ctx context.Context,
	app *locov1alpha1.Placement,
) error {
	var exclusions isolation.EgressExclusions
	err := tracing.Step(ctx, exclusionsSpan, func(ctx context.Context) error {
		discovered, discoverErr := isolation.DiscoverEgressExclusions(ctx, r.Client)
		exclusions = discovered
		return discoverErr
	})
	if err != nil {
		return err
	}
	policies := r.environmentNetworkPolicies(app, exclusions)
	for _, policy := range policies {
		raw, err := json.Marshal(policy)
		if err != nil {
			return fmt.Errorf("encode environment policy: %w", err)
		}
		desired := &networkingv1.NetworkPolicy{}
		if err = json.Unmarshal(raw, desired); err != nil {
			return fmt.Errorf("decode environment policy: %w", err)
		}
		current := &networkingv1.NetworkPolicy{}
		err = r.Get(ctx, client.ObjectKeyFromObject(desired), current)
		if apierrors.IsNotFound(err) {
			err = r.Create(ctx, desired.DeepCopy())
			if err == nil {
				continue
			}
			if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("create environment policy %s: %w", desired.Name, err)
			}
			// The cache lags the policy, or holds no copy because its managed label was removed.
			err = r.APIReader.Get(ctx, client.ObjectKeyFromObject(desired), current)
		}
		if err != nil {
			return fmt.Errorf("get environment policy: %w", err)
		}
		if networkPolicyMatches(current, desired) {
			continue
		}
		current.Spec = desired.Spec
		if current.Labels == nil {
			current.Labels = make(map[string]string)
		}
		maps.Copy(current.Labels, desired.Labels)
		if err := r.Update(ctx, current); err != nil {
			return cacheBehind(fmt.Errorf("update environment policy %s: %w", desired.Name, err))
		}
	}
	// allow-environment exists now, so dropping the legacy policy cuts no traffic inside the
	// environment.
	return r.deleteWorkspaceAccessPolicy(ctx, app.Namespace)
}

// deleteWorkspaceAccessPolicy removes allow-workspace, which namespaces created before
// environments were isolated still carry. Policies add up, so while it stays it reopens every
// environment of the workspace to this one.
func (r *PlacementReconciler) deleteWorkspaceAccessPolicy(ctx context.Context, namespace string) error {
	legacy := &networkingv1.NetworkPolicy{}
	key := client.ObjectKey{Namespace: namespace, Name: policyWorkspaceAccess}
	if err := r.Get(ctx, key, legacy); apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("get policy %s: %w", policyWorkspaceAccess, err)
	}
	if err := r.Delete(ctx, legacy); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete policy %s: %w", policyWorkspaceAccess, err)
	}
	return nil
}

func (r *PlacementReconciler) gatewayIngressPolicy(
	app *locov1alpha1.Placement,
) *networkingv1ac.NetworkPolicyApplyConfiguration {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	namespace := app.Namespace
	policyName := getGatewayPolicyName(app)
	labels := managedLabels(app)

	appLabels := map[string]string{labelApp: name}
	appSelector := metav1ac.LabelSelector().WithMatchLabels(appLabels)
	port := tcpPort(intstr.FromString(applicationPortName))
	rule := networkingv1ac.NetworkPolicyIngressRule().WithFrom(r.gatewayPeer()).WithPorts(port)
	spec := networkingv1ac.NetworkPolicySpec().
		WithPodSelector(appSelector).
		WithPolicyTypes(networkingv1.PolicyTypeIngress).
		WithIngress(rule)

	return networkingv1ac.NetworkPolicy(policyName, namespace).
		WithLabels(labels).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(spec)
}

func (r *PlacementReconciler) ensureGatewayIngressPolicy(
	ctx context.Context,
	app *locov1alpha1.Placement,
) error {
	namespace := app.Namespace
	policyName := getGatewayPolicyName(app)

	if app.Spec.ServiceSpec.Routing == nil {
		existing := &networkingv1.NetworkPolicy{Name: policyName, Namespace: namespace}
		if err := r.Delete(ctx, existing); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete network policy %s/%s: %w", namespace, policyName, err)
		}
		return nil
	}

	slog.DebugContext(ctx, "ensuring gateway ingress policy", "namespace", namespace, "name", policyName)
	policy := r.gatewayIngressPolicy(app)
	opts := managed.ApplyOptions()
	if err := r.Apply(ctx, policy, opts...); err != nil {
		return fmt.Errorf("apply network policy %s/%s: %w", namespace, policyName, err)
	}
	return nil
}

func networkPolicyMatches(current, desired *networkingv1.NetworkPolicy) bool {
	return containsLabels(current.Labels, desired.Labels) && equality.Semantic.DeepEqual(current.Spec, desired.Spec)
}
