package cmdutil

import (
	"context"
	"errors"
	"fmt"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

var (
	ErrNotBucket = errors.New("is not a bucket")
	errIsBucket  = errors.New(
		"is a bucket; Loco runs it and it has no replicas, deployments or runs of its own to act on",
	)
	errIsVolume = errors.New("is a volume; it has no replicas, deployments or runs of its own to act on")
)

// Bucket returns the workspace's bucket called name.
func (t Target) Bucket(ctx context.Context, name string) (*resourcev1.Resource, error) {
	resource, err := t.resource(ctx, "bucket", name)
	if err != nil {
		return nil, err
	}
	if !IsBucket(resource) {
		return nil, fmt.Errorf("%s %w", name, ErrNotBucket)
	}
	return resource, nil
}

// CheckRuns refuses a bucket or volume, which have no replicas, deployments or runs.
func CheckRuns(resource *resourcev1.Resource) error {
	switch {
	case IsBucket(resource):
		return fmt.Errorf("%s %w", resource.GetSlug(), errIsBucket)
	case IsVolume(resource):
		return fmt.Errorf("%s %w", resource.GetSlug(), errIsVolume)
	default:
		return nil
	}
}

// IsBucket reports whether resource is a bucket.
func IsBucket(resource *resourcev1.Resource) bool {
	return resource.GetType() == resourcev1.ResourceType_RESOURCE_TYPE_BUCKET
}
