package tracing

import (
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apiserver/pkg/endpoints/request"
)

const (
	k8sVerbAttr        = "loco.k8s.verb"
	k8sGroupAttr       = "loco.k8s.group"
	k8sResourceAttr    = "loco.k8s.resource"
	k8sSubresourceAttr = "loco.k8s.subresource"
)

// k8sRequests reads API calls from request paths the way the API server does. It assumes
// rest.Config.Host carries no path prefix.
var k8sRequests = request.RequestInfoFactory{
	APIPrefixes:          sets.NewString("api", "apis"),
	GrouplessAPIPrefixes: sets.NewString("api"),
}

// k8sCall returns the Kubernetes API call r makes, reporting false for requests that name no resource,
// such as discovery.
func k8sCall(r *http.Request) (*request.RequestInfo, bool) {
	info, err := k8sRequests.NewRequestInfo(r)
	if err != nil || !info.IsResourceRequest {
		return nil, false
	}
	return info, true
}

// k8sSpanName names a span after the call, such as "k8s patch deployments/status".
func k8sSpanName(info *request.RequestInfo) string {
	resource := info.Resource
	if info.Subresource != "" {
		resource += "/" + info.Subresource
	}
	return "k8s " + info.Verb + " " + resource
}

func k8sAttributes(info *request.RequestInfo) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.String(k8sVerbAttr, info.Verb),
		attribute.String(k8sResourceAttr, info.Resource),
	}
	if info.APIGroup != "" {
		attrs = append(attrs, attribute.String(k8sGroupAttr, info.APIGroup))
	}
	if info.Subresource != "" {
		attrs = append(attrs, attribute.String(k8sSubresourceAttr, info.Subresource))
	}
	if info.Namespace != "" {
		attrs = append(attrs, semconv.K8SNamespaceName(info.Namespace))
	}
	if info.Name != "" {
		attrs = append(attrs, attribute.String(objectNameAttr, info.Name))
	}
	return attrs
}
