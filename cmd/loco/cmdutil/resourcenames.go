package cmdutil

import (
	"context"
	"fmt"

	"connectrpc.com/connect/v2"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// ResourceNames looks up the slugs of the resources telemetry names by ID, asking the API once per ID.
type ResourceNames struct {
	target Target
	slugs  map[string]string
}

// ResourceNames starts a lookup that already knows the given resources.
func (t Target) ResourceNames(known []*resourcev1.Resource) *ResourceNames {
	slugs := make(map[string]string, len(known))
	for _, resource := range known {
		slugs[resource.GetId()] = resource.GetSlug()
	}
	return &ResourceNames{target: t, slugs: slugs}
}

// Slug returns the slug of the resource with the given ID, the ID itself for a deleted resource,
// and "-" for telemetry from no resource.
func (n *ResourceNames) Slug(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "-", nil
	}
	if slug, ok := n.slugs[id]; ok {
		return slug, nil
	}
	req := &resourcev1.GetResourceRequest{Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: id}}
	resp, err := n.target.Clients.Resource.GetResource(ctx, req)
	switch {
	case connect.CodeOf(err) == connect.CodeNotFound:
		n.slugs[id] = id
	case err != nil:
		return "", fmt.Errorf("get resource %s: %w", id, err)
	default:
		n.slugs[id] = resp.GetResource().GetSlug()
	}
	return n.slugs[id], nil
}
