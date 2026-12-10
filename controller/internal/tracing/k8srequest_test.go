package tracing

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"k8s.io/client-go/rest"
)

const testNamespace = "env-a"

func TestParseK8sRequest(t *testing.T) {
	tests := []struct {
		method, path string
		want         k8sRequest
	}{
		{
			http.MethodGet, "/apis/networking.k8s.io/v1/namespaces/env-a/networkpolicies/deny",
			k8sRequest{
				verb: "get", group: "networking.k8s.io", resource: "networkpolicies",
				namespace: testNamespace, name: "deny",
			},
		},
		{
			http.MethodGet, "/api/v1/namespaces/env-a/secrets",
			k8sRequest{verb: "list", resource: "secrets", namespace: testNamespace},
		},
		{
			http.MethodGet, "/api/v1/namespaces/env-a/services?watch=true",
			k8sRequest{verb: "watch", resource: "services", namespace: testNamespace},
		},
		{
			http.MethodGet, "/api/v1/watch/namespaces/env-a/pods",
			k8sRequest{verb: "watch", resource: "pods", namespace: testNamespace},
		},
		{
			http.MethodPatch, "/apis/apps/v1/namespaces/env-a/deployments/web/status",
			k8sRequest{
				verb: "patch", group: "apps", resource: "deployments", subresource: "status",
				namespace: testNamespace, name: "web",
			},
		},
		{
			http.MethodGet, "/api/v1/namespaces/env-a",
			k8sRequest{verb: "get", resource: "namespaces", namespace: testNamespace, name: testNamespace},
		},
		{
			http.MethodPut, "/api/v1/namespaces/env-a/finalize",
			k8sRequest{
				verb: "update", resource: "namespaces", subresource: "finalize",
				namespace: testNamespace, name: testNamespace,
			},
		},
		{
			http.MethodPost, "/apis/rbac.authorization.k8s.io/v1/clusterroles",
			k8sRequest{verb: "create", group: "rbac.authorization.k8s.io", resource: "clusterroles"},
		},
		{
			http.MethodDelete, "/api/v1/namespaces/env-a/pods",
			k8sRequest{verb: "deletecollection", resource: "pods", namespace: testNamespace},
		},
	}
	for _, tt := range tests {
		r := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil)
		got, ok := parseK8sRequest(r)
		if !ok || got != tt.want {
			t.Errorf("%s %s = %+v, %v; want %+v", tt.method, tt.path, got, ok, tt.want)
		}
	}
	for _, path := range []string{"/version", "/apis/apps/v1"} {
		if _, ok := parseK8sRequest(httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)); ok {
			t.Errorf("%s parsed as a Kubernetes API call", path)
		}
	}
}

func TestTraceRequestsLabelsClientSpans(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)
	cfg := &rest.Config{Host: server.URL}
	TraceRequests(cfg)
	client, err := rest.HTTPClientFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPatch, server.URL+"/apis/apps/v1/namespaces/env-a/deployments/web/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}
	if spans[0].Name() != "k8s patch deployments/status" {
		t.Errorf("span name = %q", spans[0].Name())
	}
	attrs := attribute.NewSet(spans[0].Attributes()...)
	for key, want := range map[attribute.Key]string{
		k8sVerbAttr: "patch", k8sResourceAttr: "deployments", k8sSubresourceAttr: "status",
		"k8s.namespace.name": testNamespace, objectNameAttr: "web",
	} {
		if got, _ := attrs.Value(key); got.AsString() != want {
			t.Errorf("%s = %q, want %q", key, got.AsString(), want)
		}
	}
}
