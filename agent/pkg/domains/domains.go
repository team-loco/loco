package domains

import (
	"context"
	"fmt"
	"slices"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const (
	wildcardPrefix       = "*."
	certificateReady     = "Ready"
	certificateDNSNames  = "dnsNames"
	certificateSpec      = "spec"
	certificateStatus    = "status"
	certificateCondition = "conditions"
)

// dnsAddressTypes are the Gateway address types a DNS record can point at.
var dnsAddressTypes = []gatewayv1.AddressType{gatewayv1.IPAddressType, gatewayv1.HostnameAddressType}

var certificateKind = schema.GroupVersionKind{Group: "cert-manager.io", Version: "v1", Kind: "Certificate"}

type Config struct {
	Namespace    string
	Gateway      string
	Certificates []string
	Domains      []string
}

// Reporter reads what the Gateway serves. A name stays certified while its Certificate exists and lists it,
// so a renewal that takes the Certificate out of Ready drops no domain.
type Reporter struct {
	reader client.Reader
	config Config

	mu        sync.Mutex
	certified map[string]bool
	last      Gateway
	read      bool
}

func NewReader(config *rest.Config) (client.Reader, error) {
	scheme := runtime.NewScheme()
	if err := gatewayv1.Install(scheme); err != nil {
		return nil, fmt.Errorf("add gateway types to scheme: %w", err)
	}
	reader, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("create gateway client: %w", err)
	}
	return reader, nil
}

func New(reader client.Reader, config Config) *Reporter {
	return &Reporter{reader: reader, config: config, certified: map[string]bool{}}
}

// Last returns what the latest successful Read returned, and false before any Read succeeded.
func (r *Reporter) Last() (Gateway, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last, r.read
}

// Gateway is what the worker's Gateway serves: the app domains with ready listeners and certificates, and
// the public addresses in its status.
type Gateway struct {
	Domains   []string
	Addresses []string
}

// Read returns what the Gateway serves; a missing Gateway serves nothing.
func (r *Reporter) Read(ctx context.Context) (Gateway, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	gateway := &gatewayv1.Gateway{}
	key := client.ObjectKey{Namespace: r.config.Namespace, Name: r.config.Gateway}
	err := r.reader.Get(ctx, key, gateway)
	if apierrors.IsNotFound(err) {
		r.last, r.read = Gateway{}, true
		return r.last, nil
	}
	if err != nil {
		return Gateway{}, fmt.Errorf("get gateway %s: %w", key, err)
	}
	certified, err := r.certifiedNames(ctx)
	if err != nil {
		return Gateway{}, err
	}
	var served []string
	for _, domain := range r.config.Domains {
		hostname := wildcardPrefix + domain
		if certified != nil && !slices.Contains(certified, hostname) {
			continue
		}
		if listenersReady(gateway, hostname) {
			served = append(served, domain)
		}
	}
	r.last, r.read = Gateway{Domains: served, Addresses: publicAddresses(gateway)}, true
	return r.last, nil
}

// publicAddresses returns the sorted IPs and hostnames in the Gateway's status; a named address is
// private to the implementation and has no DNS meaning.
func publicAddresses(gateway *gatewayv1.Gateway) []string {
	var addresses []string
	for _, address := range gateway.Status.Addresses {
		if address.Type != nil && !slices.Contains(dnsAddressTypes, *address.Type) {
			continue
		}
		addresses = append(addresses, address.Value)
	}
	slices.Sort(addresses)
	return slices.Compact(addresses)
}

// certifiedNames returns the DNS names of the ready Certificates, or nil when none are configured.
func (r *Reporter) certifiedNames(ctx context.Context) ([]string, error) {
	if len(r.config.Certificates) == 0 {
		return nil, nil
	}
	certified := []string{}
	for _, name := range r.config.Certificates {
		certificate := &unstructured.Unstructured{}
		certificate.SetGroupVersionKind(certificateKind)
		key := client.ObjectKey{Namespace: r.config.Namespace, Name: name}
		err := r.reader.Get(ctx, key, certificate)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("get certificate %s: %w", key, err)
		}
		names, _, err := unstructured.NestedStringSlice(certificate.Object, certificateSpec, certificateDNSNames)
		if err != nil {
			return nil, fmt.Errorf("read certificate %s dns names: %w", key, err)
		}
		ready := certificateIsReady(certificate)
		for _, name := range names {
			if ready {
				r.certified[name] = true
			}
			if r.certified[name] {
				certified = append(certified, name)
			}
		}
	}
	return certified, nil
}

func certificateIsReady(certificate *unstructured.Unstructured) bool {
	conditions, _, err := unstructured.NestedSlice(certificate.Object, certificateStatus, certificateCondition)
	if err != nil {
		return false
	}
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if condition["type"] != certificateReady {
			continue
		}
		observed, found, err := unstructured.NestedInt64(condition, "observedGeneration")
		if err != nil || !found {
			return false
		}
		return condition["status"] == string(metav1.ConditionTrue) && observed == certificate.GetGeneration()
	}
	return false
}

func listenersReady(gateway *gatewayv1.Gateway, hostname string) bool {
	matched := false
	for _, listener := range gateway.Spec.Listeners {
		if listener.Hostname == nil || string(*listener.Hostname) != hostname {
			continue
		}
		matched = true
		if !listenerReady(gateway, listener.Name) {
			return false
		}
	}
	return matched
}

func listenerReady(gateway *gatewayv1.Gateway, name gatewayv1.SectionName) bool {
	index := slices.IndexFunc(gateway.Status.Listeners, func(status gatewayv1.ListenerStatus) bool {
		return status.Name == name
	})
	if index < 0 {
		return false
	}
	conditions := gateway.Status.Listeners[index].Conditions
	for _, conditionType := range []gatewayv1.ListenerConditionType{
		gatewayv1.ListenerConditionAccepted,
		gatewayv1.ListenerConditionProgrammed,
	} {
		condition := meta.FindStatusCondition(conditions, string(conditionType))
		if condition == nil || condition.ObservedGeneration != gateway.Generation {
			return false
		}
		if condition.Status != metav1.ConditionTrue {
			return false
		}
	}
	return true
}
