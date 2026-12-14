package configplan

import (
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
)

// PathExpire is the plan path of a bucket's expiry rules.
const PathExpire = "expire"

// PathRegion is the plan path of a bucket's region.
const PathRegion = "region"

// PathMaxSize is the plan path of a bucket's size limit.
const PathMaxSize = "maxSize"

var (
	ErrBucketRegionFixed = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"a bucket's region is fixed once it exists, as moving it would leave its objects behind; "+
			"keep the region, or declare a bucket under a new name",
	)
	ErrBucketNoEndpoint = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region's cluster serves no app domain, so a bucket there would have no endpoint",
	)
)

// Bucket is a bucket's region, expiry rules sorted by folder, and size limit in bytes, nil
// when the platform's limit applies.
type Bucket struct {
	Region       string
	Expire       []locofile.BucketExpiryRule
	MaxSizeBytes *int64
}

func bucketFileState(bucket locofile.Bucket) State {
	return State{Bucket: &Bucket{
		Region: bucket.Region, Expire: SortedExpiryRules(bucket.Expire), MaxSizeBytes: bucket.MaxSizeBytes(),
	}}
}

// SortedExpiryRules returns the rules ordered by folder, so two lists of the same rules compare equal.
func SortedExpiryRules(rules []locofile.BucketExpiryRule) []locofile.BucketExpiryRule {
	sorted := slices.Clone(rules)
	slices.SortFunc(sorted, func(a, b locofile.BucketExpiryRule) int { return strings.Compare(a.Folder, b.Folder) })
	return sorted
}

func flattenBucket(bucket *Bucket, fields map[string]string) {
	fields[PathRegion] = bucket.Region
	rules := make([]string, 0, len(bucket.Expire))
	for _, rule := range bucket.Expire {
		folder := rule.Folder
		if folder == "" {
			folder = "every object"
		}
		rules = append(rules, fmt.Sprintf("%s after %d days", folder, rule.Days))
	}
	fields[PathExpire] = formatList(rules)
	if bucket.MaxSizeBytes != nil {
		fields[PathMaxSize] = resource.NewQuantity(*bucket.MaxSizeBytes, resource.BinarySI).String()
	}
}

// movesBucket reports whether the file puts a bucket that exists in the environment in another region.
func movesBucket(current Service, desired State) bool {
	return current.State.Bucket != nil && desired.Bucket != nil && current.State.Bucket.Region != desired.Bucket.Region
}

// validateBucketRegion checks that the bucket's region has a cluster that can give it an endpoint.
func validateBucketRegion(name string, bucket *Bucket, clusters []appdomain.Cluster) []Error {
	index := slices.IndexFunc(clusters, func(cluster appdomain.Cluster) bool { return cluster.Region == bucket.Region })
	switch {
	case index < 0:
		return []Error{{Service: name, Path: PathRegion, Err: fmt.Errorf("%w: %s", ErrUnknownRegion, bucket.Region)}}
	case len(clusters[index].Domains) == 0:
		return []Error{{Service: name, Path: PathRegion, Err: ErrBucketNoEndpoint.Detail("%s", bucket.Region)}}
	}
	return nil
}

// bucketTarget is what references to a bucket of the file resolve against: the bucket the
// environment holds, or until the apply creates it, one with its slug and region and an
// endpoint, name and keys to come.
func bucketTarget(name string, bucket *Bucket, live varref.Target, exists bool) varref.Target {
	if exists && live.Bucket != nil {
		return live
	}
	return varref.Target{
		Bucket: &varref.Bucket{Name: name, Region: bucket.Region, SecretKeyName: "BUCKET_SECRET_ACCESS_KEY"},
	}
}
