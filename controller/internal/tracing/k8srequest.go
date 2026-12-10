package tracing

import (
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

const (
	k8sVerbAttr        = "loco.k8s.verb"
	k8sGroupAttr       = "loco.k8s.group"
	k8sResourceAttr    = "loco.k8s.resource"
	k8sSubresourceAttr = "loco.k8s.subresource"
)

// namespaceSubresources are the paths under /namespaces/{name} that are not namespaced resources.
var namespaceSubresources = map[string]bool{"status": true, "finalize": true}

// k8sRequest is the Kubernetes API call an HTTP request makes.
type k8sRequest struct {
	verb, group, resource, subresource, namespace, name string
}

// parseK8sRequest reads the API call from r's path the way the API server's request info does,
// reporting false for paths outside /api and /apis. It assumes rest.Config.Host carries no path prefix.
func parseK8sRequest(r *http.Request) (k8sRequest, bool) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	var req k8sRequest
	switch {
	case len(parts) >= 3 && parts[0] == "api":
		parts = parts[2:]
	case len(parts) >= 4 && parts[0] == "apis":
		req.group = parts[1]
		parts = parts[3:]
	default:
		return k8sRequest{}, false
	}
	watchParam := r.URL.Query().Get("watch")
	watch := watchParam == "true" || watchParam == "1"
	if parts[0] == "watch" && len(parts) > 1 {
		watch = true
		parts = parts[1:]
	}
	if parts[0] == "namespaces" && len(parts) > 1 {
		req.namespace = parts[1]
		if len(parts) > 2 && !namespaceSubresources[parts[2]] {
			parts = parts[2:]
		}
	}
	req.resource = parts[0]
	if len(parts) > 1 {
		req.name = parts[1]
	}
	if len(parts) > 2 {
		req.subresource = parts[2]
	}
	req.verb = k8sVerb(r.Method, req.name != "", watch)
	return req, true
}

func k8sVerb(method string, named, watch bool) string {
	switch method {
	case http.MethodGet:
		switch {
		case watch:
			return "watch"
		case named:
			return "get"
		}
		return "list"
	case http.MethodPost:
		return "create"
	case http.MethodPut:
		return "update"
	case http.MethodPatch:
		return "patch"
	case http.MethodDelete:
		if named {
			return "delete"
		}
		return "deletecollection"
	}
	return strings.ToLower(method)
}

// spanName names the span after the call, such as "k8s patch deployments/status".
func (req k8sRequest) spanName() string {
	resource := req.resource
	if req.subresource != "" {
		resource += "/" + req.subresource
	}
	return "k8s " + req.verb + " " + resource
}

func (req k8sRequest) attributes() []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.String(k8sVerbAttr, req.verb),
		attribute.String(k8sResourceAttr, req.resource),
	}
	if req.group != "" {
		attrs = append(attrs, attribute.String(k8sGroupAttr, req.group))
	}
	if req.subresource != "" {
		attrs = append(attrs, attribute.String(k8sSubresourceAttr, req.subresource))
	}
	if req.namespace != "" {
		attrs = append(attrs, semconv.K8SNamespaceName(req.namespace))
	}
	if req.name != "" {
		attrs = append(attrs, attribute.String(objectNameAttr, req.name))
	}
	return attrs
}
