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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	networkingv1ac "k8s.io/client-go/applyconfigurations/networking/v1"

	"github.com/team-loco/loco/controller/internal/isolation"
	"github.com/team-loco/loco/controller/internal/managed"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	namespaceAppLabelValue = "true"
	labelNamespaceName     = "kubernetes.io/metadata.name"
	labelGatewayName       = "gateway.envoyproxy.io/owning-gateway-name"
	labelGatewayNamespace  = "gateway.envoyproxy.io/owning-gateway-namespace"
	labelAppKubernetesName = "app.kubernetes.io/name"
	policyWorkspaceAccess  = "allow-workspace"
	policyWorkspaceEgress  = "allow-workspace-egress"
	// controllerPodName is the app.kubernetes.io/name of the worker chart's controller pods.
	controllerPodName = "loco-controller"
	// resourceTypeBucket is the LabelResourceType of bucket servers, which reach only DNS and telemetry.
	resourceTypeBucket    = "bucket"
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

func workspacePeer(workspaceID string) *networkingv1ac.NetworkPolicyPeerApplyConfiguration {
	namespaces := metav1ac.LabelSelector().WithMatchLabels(map[string]string{
		locolabels.LabelWorkspaceID: workspaceID,
		locolabels.LabelManagedBy:   locolabels.ControllerManagedBy,
		locolabels.LabelLocoApp:     namespaceAppLabelValue,
	})
	return networkingv1ac.NetworkPolicyPeer().
		WithNamespaceSelector(namespaces).
		WithPodSelector(metav1ac.LabelSelector())
}

func (r *PlacementReconciler) workspaceNetworkPolicies(
	app *locov1alpha1.Placement,
	exclusions isolation.EgressExclusions,
) []*networkingv1ac.NetworkPolicyApplyConfiguration {
	namespace := app.Namespace
	labels := workspaceObjectLabels(app)
	ingress := networkingv1.PolicyTypeIngress
	egress := networkingv1.PolicyTypeEgress

	denyAll := isolation.DenyAllSpec()

	workspaceIngressPeer := workspacePeer(app.Spec.WorkspaceID)
	workspaceEgressPeer := workspacePeer(app.Spec.WorkspaceID)
	workspaceIngress := networkingv1ac.NetworkPolicyIngressRule().WithFrom(workspaceIngressPeer)
	workspaceEgress := networkingv1ac.NetworkPolicyEgressRule().WithTo(workspaceEgressPeer)
	workspaceAccess := networkingv1ac.NetworkPolicySpec().
		WithPolicyTypes(ingress).
		WithIngress(workspaceIngress)
	workspaceEgressAccess := networkingv1ac.NetworkPolicySpec().
		WithPolicyTypes(egress).
		WithEgress(workspaceEgress)

	dnsEgress := isolation.DNSEgressSpec()

	telemetryLabels := map[string]string{labelAppKubernetesName: r.Telemetry.CollectorService}
	telemetryPeer := namespacedPodPeer(r.Telemetry.Namespace, telemetryLabels)
	grpcPort := tcpPort(intstr.FromInt32(r.Telemetry.GRPCPort))
	httpPort := tcpPort(intstr.FromInt32(r.Telemetry.HTTPPort))
	telemetryRule := networkingv1ac.NetworkPolicyEgressRule().
		WithTo(telemetryPeer).
		WithPorts(grpcPort, httpPort)
	telemetryEgress := networkingv1ac.NetworkPolicySpec().WithPolicyTypes(egress).WithEgress(telemetryRule)

	gatewayPorts := make([]*networkingv1ac.NetworkPolicyPortApplyConfiguration, 0, len(r.GatewayPodPorts))
	for _, port := range r.GatewayPodPorts {
		gatewayPorts = append(gatewayPorts, tcpPort(intstr.FromInt32(port)))
	}
	gatewayRule := networkingv1ac.NetworkPolicyEgressRule().WithTo(r.gatewayPeer()).WithPorts(gatewayPorts...)
	gatewayEgress := networkingv1ac.NetworkPolicySpec().WithPolicyTypes(egress).WithEgress(gatewayRule)

	internetEgress := isolation.InternetEgressSpec(exclusions)

	return []*networkingv1ac.NetworkPolicyApplyConfiguration{
		isolation.NamespacePolicy(isolation.PolicyDefaultDeny, namespace, labels, denyAll),
		isolation.NamespacePolicy(policyWorkspaceAccess, namespace, labels, workspaceAccess),
		exceptBuckets(isolation.NamespacePolicy(policyWorkspaceEgress, namespace, labels, workspaceEgressAccess)),
		isolation.NamespacePolicy(isolation.PolicyDNSEgress, namespace, labels, dnsEgress),
		isolation.NamespacePolicy(policyTelemetryEgress, namespace, labels, telemetryEgress),
		exceptBuckets(isolation.NamespacePolicy(policyGatewayEgress, namespace, labels, gatewayEgress)),
		exceptBuckets(isolation.NamespacePolicy(isolation.PolicyInternetEgress, namespace, labels, internetEgress)),
	}
}

// exceptBuckets narrows an environment policy to every pod but the bucket servers.
func exceptBuckets(
	policy *networkingv1ac.NetworkPolicyApplyConfiguration,
) *networkingv1ac.NetworkPolicyApplyConfiguration {
	notBucket := metav1ac.LabelSelectorRequirement().
		WithKey(locolabels.LabelResourceType).
		WithOperator(metav1.LabelSelectorOpNotIn).
		WithValues(resourceTypeBucket)
	policy.Spec.WithPodSelector(metav1ac.LabelSelector().WithMatchExpressions(notBucket))
	return policy
}

// gatewayPeer is the gateway's proxy pods, which serve every app's public hostname.
func (r *PlacementReconciler) gatewayPeer() *networkingv1ac.NetworkPolicyPeerApplyConfiguration {
	gatewayLabels := map[string]string{
		labelGatewayName:      r.Gateway,
		labelGatewayNamespace: r.LocoNamespace,
	}
	return namespacedPodPeer(r.LocoNamespace, gatewayLabels)
}

func (r *PlacementReconciler) ensureWorkspaceNetworkPolicies(
	ctx context.Context,
	app *locov1alpha1.Placement,
) error {
	exclusions, err := isolation.DiscoverEgressExclusions(ctx, r.Client)
	if err != nil {
		return err
	}
	policies := r.workspaceNetworkPolicies(app, exclusions)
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
		err = r.APIReader.Get(ctx, client.ObjectKeyFromObject(desired), current)
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("get environment policy: %w", err)
		}
		if apierrors.IsNotFound(err) {
			if err := r.Create(ctx, desired); err != nil {
				return fmt.Errorf("create environment policy %s: %w", desired.Name, err)
			}
			continue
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
			return fmt.Errorf("update environment policy %s: %w", desired.Name, err)
		}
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
