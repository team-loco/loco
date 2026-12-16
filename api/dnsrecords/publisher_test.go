package dnsrecords

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const testNamespace = "loco-system"

var (
	appsRecord   = Record{Name: testAppsWildcard, Type: TypeA, Targets: []string{testIP}}
	bucketRecord = Record{Name: testBucketWildcard, Type: TypeA, Targets: []string{testIP}}
)

func testPublisher(kube client.Client) *Publisher {
	return NewPublisher(nil, kube, testNamespace)
}

func fakeClient(objects ...client.Object) client.WithWatch {
	return fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithObjects(objects...).Build()
}

func endpointObject(name string, labels map[string]string) *unstructured.Unstructured {
	endpoint := &unstructured.Unstructured{}
	endpoint.SetGroupVersionKind(endpointKind)
	endpoint.SetNamespace(testNamespace)
	endpoint.SetName(name)
	endpoint.SetLabels(labels)
	endpoint.Object["spec"] = map[string]any{"endpoints": []any{}}
	return endpoint
}

func endpointNames(t *testing.T, kube client.Client) []string {
	t.Helper()
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(endpointKind.GroupVersion().WithKind(endpointKind.Kind + "List"))
	if err := kube.List(t.Context(), list, client.InNamespace(testNamespace)); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		names = append(names, item.GetName())
	}
	slices.Sort(names)
	return names
}

func endpointsOf(t *testing.T, kube client.Client, name string) []any {
	t.Helper()
	endpoint := endpointObject(name, nil)
	if err := kube.Get(t.Context(), client.ObjectKeyFromObject(endpoint), endpoint); err != nil {
		t.Fatal(err)
	}
	if endpoint.GetLabels()[managedByLabel] != managedByLoco {
		t.Fatalf("%s labels = %v, want %s=%s", name, endpoint.GetLabels(), managedByLabel, managedByLoco)
	}
	endpoints, _, err := unstructured.NestedSlice(endpoint.Object, "spec", "endpoints")
	if err != nil {
		t.Fatal(err)
	}
	return endpoints
}

func publish(t *testing.T, p *Publisher, records ...Record) published {
	t.Helper()
	result, err := p.publish(t.Context(), records)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPublishWritesOneLabelledObjectPerName(t *testing.T) {
	kube := fakeClient()
	aaaa := Record{Name: testAppsWildcard, Type: TypeAAAA, Targets: []string{testIPv6}}
	if result := publish(t, testPublisher(kube), appsRecord, aaaa, bucketRecord); result.applied != 2 {
		t.Fatalf("applied %d objects, want 2", result.applied)
	}
	if got, want := endpointNames(
		t,
		kube,
	), []string{
		testAppsObject,
		testBucketObject,
	}; !slices.Equal(
		got,
		want,
	) {
		t.Fatalf("objects = %v, want %v", got, want)
	}
	endpoints := endpointsOf(t, kube, testAppsObject)
	want := []any{
		map[string]any{dnsNameField: testAppsWildcard, recordTypeField: "A", targetsField: []any{testIP}},
		map[string]any{dnsNameField: testAppsWildcard, recordTypeField: "AAAA", targetsField: []any{testIPv6}},
	}
	if !reflect.DeepEqual(endpoints, want) {
		t.Fatalf("endpoints = %v, want %v", endpoints, want)
	}
}

func TestPublishLeavesAnUnchangedObjectAlone(t *testing.T) {
	kube := fakeClient()
	p := testPublisher(kube)
	publish(t, p, appsRecord)
	if result := publish(t, p, appsRecord); result.applied != 0 || result.deleted != 0 {
		t.Fatalf("second run applied %d and deleted %d, want neither", result.applied, result.deleted)
	}
}

func TestPublishChangesARecordsTypeInItsObject(t *testing.T) {
	kube := fakeClient()
	p := testPublisher(kube)
	publish(t, p, appsRecord)
	cname := Record{Name: testAppsWildcard, Type: TypeCNAME, Targets: []string{testHostname}}
	if result := publish(t, p, cname); result.applied != 1 || result.deleted != 0 {
		t.Fatalf("applied %d and deleted %d, want one update in place", result.applied, result.deleted)
	}
	want := []any{
		map[string]any{dnsNameField: testAppsWildcard, recordTypeField: "CNAME", targetsField: []any{testHostname}},
	}
	if got := endpointsOf(t, kube, testAppsObject); !reflect.DeepEqual(got, want) {
		t.Fatalf("endpoints = %v, want only the CNAME %v", got, want)
	}
}

func TestPublishDeletesOnlyItsOwnObjectsNoRecordNeeds(t *testing.T) {
	foreign := endpointObject("someone-else", map[string]string{managedByLabel: "helm"})
	unlabelled := endpointObject("hand-made", nil)
	kube := fakeClient(foreign, unlabelled)
	p := testPublisher(kube)
	publish(t, p, appsRecord, bucketRecord)
	if result := publish(t, p, appsRecord); result.deleted != 1 {
		t.Fatalf("deleted %d objects, want the bucket wildcard's", result.deleted)
	}
	if got, want := endpointNames(
		t,
		kube,
	), []string{
		"hand-made",
		"someone-else",
		testAppsObject,
	}; !slices.Equal(
		got,
		want,
	) {
		t.Fatalf("objects = %v, want %v", got, want)
	}
	if result := publish(t, p); result.deleted != 1 {
		t.Fatalf("deleted %d objects with no records, want 1", result.deleted)
	}
	if got, want := endpointNames(t, kube), []string{"hand-made", "someone-else"}; !slices.Equal(got, want) {
		t.Fatalf("objects = %v, want %v", got, want)
	}
}

func TestPublishKeepsGoingPastAnObjectItCannotApply(t *testing.T) {
	refused := errors.New("refused")
	kube := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithInterceptorFuncs(interceptor.Funcs{
		Apply: func(
			ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption,
		) error {
			if u, ok := obj.(interface{ GetName() string }); ok && u.GetName() == testAppsObject {
				return refused
			}
			return c.Apply(ctx, obj, opts...)
		},
	}).Build()
	result, err := testPublisher(kube).publish(t.Context(), []Record{appsRecord, bucketRecord})
	if !errors.Is(err, refused) {
		t.Fatalf("publish error = %v, want the refusal", err)
	}
	if result.applied != 1 {
		t.Fatalf("applied %d objects, want the bucket wildcard's", result.applied)
	}
	if got := endpointNames(t, kube); !slices.Equal(got, []string{testBucketObject}) {
		t.Fatalf("objects = %v, want the bucket wildcard's", got)
	}
}

func TestConfigValidateRejectsANamespaceKubernetesRefuses(t *testing.T) {
	for _, namespace := range []string{"Loco", "loco_system", "-loco"} {
		if err := (Config{Namespace: namespace}).Validate(); !errors.Is(err, errInvalidNamespace) {
			t.Errorf("Validate(%q) = %v, want %v", namespace, err, errInvalidNamespace)
		}
	}
	if err := (Config{Namespace: testNamespace}).Validate(); err != nil {
		t.Fatalf("Validate(%q) = %v", testNamespace, err)
	}
}
