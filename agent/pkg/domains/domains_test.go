package domains

import (
	"maps"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const (
	testNamespace    = "platform"
	testGateway      = "ingress"
	testCertificate  = "wildcard"
	testOtherCert    = "other-wildcard"
	testDomain       = "apps.test"
	testOtherDomain  = "other.test"
	testGeneration   = 3
	testHTTPSListen  = "https-apps-0"
	testHTTPListener = "http-apps-0"
	testAddress      = "203.0.113.7"
)

type listenerState struct {
	accepted   metav1.ConditionStatus
	programmed metav1.ConditionStatus
	generation int64
}

var readyListener = listenerState{
	accepted:   metav1.ConditionTrue,
	programmed: metav1.ConditionTrue,
	generation: testGeneration,
}

func gatewayWith(listeners map[gatewayv1.SectionName]listenerState) *gatewayv1.Gateway {
	return gatewayFor(map[string]map[gatewayv1.SectionName]listenerState{testDomain: listeners})
}

func gatewayFor(domains map[string]map[gatewayv1.SectionName]listenerState) *gatewayv1.Gateway {
	gateway := &gatewayv1.Gateway{Name: testGateway, Namespace: testNamespace, Generation: testGeneration}
	for _, domain := range slices.Sorted(maps.Keys(domains)) {
		addListeners(gateway, domain, domains[domain])
	}
	return gateway
}

func addListeners(gateway *gatewayv1.Gateway, domain string, listeners map[gatewayv1.SectionName]listenerState) {
	host := gatewayv1.Hostname("*." + domain)
	for _, name := range slices.Sorted(maps.Keys(listeners)) {
		gateway.Spec.Listeners = append(gateway.Spec.Listeners, gatewayv1.Listener{Name: name, Hostname: &host})
		state := listeners[name]
		gateway.Status.Listeners = append(gateway.Status.Listeners, gatewayv1.ListenerStatus{
			Name: name,
			Conditions: []metav1.Condition{
				{
					Type:               string(gatewayv1.ListenerConditionAccepted),
					Status:             state.accepted,
					ObservedGeneration: state.generation,
				},
				{
					Type:               string(gatewayv1.ListenerConditionProgrammed),
					Status:             state.programmed,
					ObservedGeneration: state.generation,
				},
			},
		})
	}
}

func certificate(ready metav1.ConditionStatus, names ...string) *unstructured.Unstructured {
	return namedCertificate(testCertificate, ready, names...)
}

func namedCertificate(name string, ready metav1.ConditionStatus, names ...string) *unstructured.Unstructured {
	cert := &unstructured.Unstructured{}
	cert.SetGroupVersionKind(certificateKind)
	cert.SetNamespace(testNamespace)
	cert.SetName(name)
	cert.SetGeneration(testGeneration)
	dnsNames := make([]any, 0, len(names))
	for _, name := range names {
		dnsNames = append(dnsNames, name)
	}
	cert.Object["spec"] = map[string]any{"dnsNames": dnsNames}
	cert.Object["status"] = map[string]any{"conditions": []any{map[string]any{
		"type": "Ready", "status": string(ready), "observedGeneration": int64(testGeneration),
	}}}
	return cert
}

func reporter(t *testing.T, certificates []string, objects ...client.Object) *Reporter {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := gatewayv1.Install(scheme); err != nil {
		t.Fatal(err)
	}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	return New(reader, Config{
		Namespace:    testNamespace,
		Gateway:      testGateway,
		Certificates: certificates,
		Domains:      []string{testDomain, testOtherDomain},
	})
}

func served(t *testing.T, r *Reporter) []string {
	t.Helper()
	gateway, err := r.Read(t.Context())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return gateway.Domains
}

func bothListeners(https, http listenerState) map[gatewayv1.SectionName]listenerState {
	return map[gatewayv1.SectionName]listenerState{testHTTPSListen: https, testHTTPListener: http}
}

func TestServedReportsADomainWhoseListenersAndCertificateAreReady(t *testing.T) {
	gateway := gatewayWith(bothListeners(readyListener, readyListener))
	cert := certificate(metav1.ConditionTrue, "*."+testDomain, "*."+testOtherDomain)
	got := served(t, reporter(t, []string{testCertificate}, gateway, cert))
	if !slices.Equal(got, []string{testDomain}) {
		t.Fatalf("served = %v, want [%s] and not the domain with no listener", got, testDomain)
	}
}

func TestServedReportsEachDomainCoveredByItsOwnReadyCertificate(t *testing.T) {
	gateway := gatewayFor(map[string]map[gatewayv1.SectionName]listenerState{
		testDomain:      bothListeners(readyListener, readyListener),
		testOtherDomain: {"https-apps-1": readyListener, "http-apps-1": readyListener},
	})
	certificates := []string{testCertificate, testOtherCert}
	ready := reporter(t, certificates, gateway,
		certificate(metav1.ConditionTrue, "*."+testDomain),
		namedCertificate(testOtherCert, metav1.ConditionTrue, "*."+testOtherDomain))
	if got := served(t, ready); !slices.Equal(got, []string{testDomain, testOtherDomain}) {
		t.Fatalf("served = %v, want [%s %s]", got, testDomain, testOtherDomain)
	}
	oneMissing := reporter(t, certificates, gateway, certificate(metav1.ConditionTrue, "*."+testDomain))
	if got := served(t, oneMissing); !slices.Equal(got, []string{testDomain}) {
		t.Fatalf("served = %v, want [%s] without the other domain's Certificate", got, testDomain)
	}
}

func TestServedSkipsADomainWithAListenerThatIsNotReady(t *testing.T) {
	notAccepted := readyListener
	notAccepted.accepted = metav1.ConditionFalse
	notProgrammed := readyListener
	notProgrammed.programmed = metav1.ConditionFalse
	stale := readyListener
	stale.generation = testGeneration - 1
	for name, state := range map[string]listenerState{
		"not accepted":   notAccepted,
		"not programmed": notProgrammed,
		"stale":          stale,
	} {
		t.Run(name, func(t *testing.T) {
			gateway := gatewayWith(bothListeners(readyListener, state))
			cert := certificate(metav1.ConditionTrue, "*."+testDomain)
			if got := served(t, reporter(t, []string{testCertificate}, gateway, cert)); len(got) != 0 {
				t.Fatalf("served = %v, want none", got)
			}
		})
	}
}

func TestServedSkipsADomainWhoseCertificateIsNotReady(t *testing.T) {
	gateway := gatewayWith(bothListeners(readyListener, readyListener))
	cases := map[string]*Reporter{
		"not ready": reporter(
			t,
			[]string{testCertificate},
			gateway,
			certificate(metav1.ConditionFalse, "*."+testDomain),
		),
		"missing": reporter(t, []string{testCertificate}, gateway),
		"name not included": reporter(
			t,
			[]string{testCertificate},
			gateway,
			certificate(metav1.ConditionTrue, "*."+testOtherDomain),
		),
	}
	for name, r := range cases {
		t.Run(name, func(t *testing.T) {
			if got := served(t, r); len(got) != 0 {
				t.Fatalf("served = %v, want none", got)
			}
		})
	}
}

func TestServedWithoutAManagedCertificateReliesOnTheListeners(t *testing.T) {
	gateway := gatewayWith(bothListeners(readyListener, readyListener))
	if got := served(t, reporter(t, nil, gateway)); !slices.Equal(got, []string{testDomain}) {
		t.Fatalf("served = %v, want [%s]", got, testDomain)
	}
}

func TestServedIsEmptyWithoutAGateway(t *testing.T) {
	if got := served(t, reporter(t, []string{testCertificate})); len(got) != 0 {
		t.Fatalf("served = %v, want none", got)
	}
}

func TestReadReportsTheGatewaysPublicAddressesSorted(t *testing.T) {
	gateway := gatewayWith(bothListeners(readyListener, readyListener))
	ip, hostname, named := gatewayv1.IPAddressType, gatewayv1.HostnameAddressType, gatewayv1.NamedAddressType
	gateway.Status.Addresses = []gatewayv1.GatewayStatusAddress{
		{Type: &hostname, Value: "lb.example.net"},
		{Type: &ip, Value: testAddress},
		{Value: "2001:db8::7"},
		{Type: &named, Value: "internal-pool"},
		{Type: &ip, Value: testAddress},
	}
	got, err := reporter(t, nil, gateway).Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2001:db8::7", testAddress, "lb.example.net"}
	if !slices.Equal(got.Addresses, want) {
		t.Fatalf("addresses = %v, want %v without the named address", got.Addresses, want)
	}
}

func TestReadReportsNoAddressBeforeTheGatewayHasOne(t *testing.T) {
	gateway := gatewayWith(bothListeners(readyListener, readyListener))
	got, err := reporter(t, nil, gateway).Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Addresses) != 0 {
		t.Fatalf("addresses = %v, want none", got.Addresses)
	}
}

func TestServedKeepsADomainWhileItsCertificateRenews(t *testing.T) {
	gateway := gatewayWith(bothListeners(readyListener, readyListener))
	cert := certificate(metav1.ConditionTrue, "*."+testDomain)
	scheme := runtime.NewScheme()
	if err := gatewayv1.Install(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(gateway, cert).Build()
	r := New(kube, Config{
		Namespace: testNamespace, Gateway: testGateway, Certificates: []string{testCertificate},
		Domains: []string{testDomain},
	})
	if got := served(t, r); !slices.Equal(got, []string{testDomain}) {
		t.Fatalf("served = %v, want [%s] with a ready certificate", got, testDomain)
	}
	renewing := certificate(metav1.ConditionFalse, "*."+testDomain)
	renewing.SetResourceVersion(cert.GetResourceVersion())
	if err := kube.Update(t.Context(), renewing); err != nil {
		t.Fatal(err)
	}
	if got := served(t, r); !slices.Equal(got, []string{testDomain}) {
		t.Fatalf("served = %v, want [%s] while the certificate renews", got, testDomain)
	}
	if err := kube.Delete(t.Context(), renewing); err != nil {
		t.Fatal(err)
	}
	if got := served(t, r); len(got) != 0 {
		t.Fatalf("served = %v, want none once the certificate is gone", got)
	}
}
