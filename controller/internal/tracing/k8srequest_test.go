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

func TestTraceRequestsLabelsClientSpans(t *testing.T) {
	tests := []struct {
		name, method, path, span string
		attrs                    map[attribute.Key]string
	}{
		{
			name: "resource", method: http.MethodPatch, path: "/apis/apps/v1/namespaces/env-a/deployments/web/status",
			span: "k8s patch deployments/status",
			attrs: map[attribute.Key]string{
				k8sVerbAttr:          "patch",
				k8sGroupAttr:         "apps",
				k8sResourceAttr:      "deployments",
				k8sSubresourceAttr:   "status",
				"k8s.namespace.name": "env-a",
				objectNameAttr:       "web",
			},
		},
		{
			name: "discovery", method: http.MethodGet, path: "/apis/apps/v1",
			span: http.MethodGet,
			attrs: map[attribute.Key]string{
				k8sVerbAttr: "", k8sResourceAttr: "", "k8s.namespace.name": "", objectNameAttr: "",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			span := tracedRequest(t, tt.method, tt.path)
			if span.Name() != tt.span {
				t.Errorf("span name = %q, want %q", span.Name(), tt.span)
			}
			attrs := attribute.NewSet(span.Attributes()...)
			// An empty want means the span must not carry the attribute.
			for key, want := range tt.attrs {
				got, ok := attrs.Value(key)
				if ok != (want != "") || got.AsString() != want {
					t.Errorf("%s = %q (set %v), want %q", key, got.AsString(), ok, want)
				}
			}
		})
	}
}

// tracedRequest sends one request through a client TraceRequests wraps and returns its span.
func tracedRequest(t *testing.T, method, path string) sdktrace.ReadOnlySpan {
	t.Helper()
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
	req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, nil)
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
	return spans[0]
}
