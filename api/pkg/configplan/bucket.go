package configplan

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
)

// PathExpire is the plan path of a bucket's expiry rules.
const PathExpire = "expire"

// PathCORS is the plan path of a bucket's CORS rules; each rule's fields follow it by its number, such as
// cors.1.origins.
const PathCORS = "cors"

// PathRegion is the plan path of a bucket's region.
const PathRegion = "region"

// BucketSecretKeyBytes is the length of a bucket's secret access key, which the API makes.
const BucketSecretKeyBytes = 40

// plannedBucketKeyRow is the secrets row a reference to a bucket the apply has yet to create resolves
// to in the plan. Unlike a real bucket key's row, it has no LOCO_BUCKET_ prefix.
const plannedBucketKeyRow = "LOCO_PLANNED_BUCKET_KEY"

var (
	ErrBucketRegionFixed = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"a bucket's region is fixed once it exists; keep the region, or declare a bucket under a new name",
	)
	ErrBucketNoAppDomain = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region's cluster serves no app domain for the bucket's endpoint",
	)
	ErrBucketNoObjectStore = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region's cluster runs no object store to hold buckets",
	)
	ErrBucketRegionNotDNS = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region's code is not a DNS label, which its S3 endpoint's host needs",
	)
)

// Bucket is a bucket's region, expiry rules sorted by folder, and CORS rules with every field set.
type Bucket struct {
	Region string
	Expire []locofile.BucketExpiryRule
	CORS   []*deploymentv1.BucketCorsRule
}

func bucketFileState(bucket locofile.Bucket) State {
	cors := make([]*deploymentv1.BucketCorsRule, 0, len(bucket.CORS))
	for _, rule := range bucket.CORS {
		cors = append(cors, &deploymentv1.BucketCorsRule{
			Origins:        rule.Origins,
			Methods:        rule.Methods,
			RequestHeaders: rule.RequestHeaders,
			ExposedHeaders: rule.ExposedHeaders,
			MaxAgeSeconds:  rule.MaxAgeSeconds,
		})
	}
	servicedefaults.FillBucketCORS(cors)
	return State{Bucket: &Bucket{Region: bucket.Region, Expire: SortedExpiryRules(bucket.Expire), CORS: cors}}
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
		rules = append(rules, locofile.ExpiryRuleLabel(rule))
	}
	fields[PathExpire] = formatList(rules)
	for i, rule := range bucket.CORS {
		prefix := fmt.Sprintf("%s.%d.", PathCORS, i+1)
		fields[prefix+"origins"] = formatList(rule.GetOrigins())
		fields[prefix+"methods"] = formatList(rule.GetMethods())
		fields[prefix+"requestHeaders"] = formatList(rule.GetRequestHeaders())
		fields[prefix+"exposedHeaders"] = formatList(rule.GetExposedHeaders())
		fields[prefix+"maxAgeSeconds"] = formatInt(rule.GetMaxAgeSeconds())
	}
}

// bucketWarnings says which objects a change of a bucket's expiry rules deletes sooner than the
// bucket does now: a declared rule with fewer days than every live rule that covers its folder, or a
// rule where none did. A bucket the environment does not hold yet gets no warnings.
func bucketWarnings(live, declared *Bucket) []string {
	if live == nil || declared == nil {
		return nil
	}
	var warnings []string
	for _, rule := range declared.Expire {
		if before, covered := expiryAge(live.Expire, rule.Folder); covered && before <= rule.Days {
			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"deletes %s older than %s; they cannot be recovered",
			expiredObjects(rule.Folder),
			locofile.DaysLabel(rule.Days),
		))
	}
	return warnings
}

// expiryAge is the fewest days after which rules delete the objects under folder, from the rules
// for that folder or a folder that holds it; covered is false when no rule does.
func expiryAge(rules []locofile.BucketExpiryRule, folder string) (days int32, covered bool) {
	for _, rule := range rules {
		if !strings.HasPrefix(folder, rule.Folder) {
			continue
		}
		if !covered || rule.Days < days {
			days, covered = rule.Days, true
		}
	}
	return days, covered
}

// expiredObjects names the objects an expiry rule deletes.
func expiredObjects(folder string) string {
	if folder == "" {
		return "every object"
	}
	return "the objects under " + folder
}

// deleteWarnings says what deleting service does to its data: a bucket's objects go with it.
func deleteWarnings(service Service) []string {
	if service.Type != resourcev1.ResourceType_RESOURCE_TYPE_BUCKET {
		return nil
	}
	return []string{"deletes every object in the bucket; they cannot be recovered"}
}

// movesBucket reports whether the file puts a bucket that exists in the environment in another region.
func movesBucket(current Service, desired State) bool {
	live, declared := current.State.Bucket, desired.Bucket
	if live == nil || declared == nil {
		return false
	}
	return live.Region != declared.Region
}

// validateBucketRegion checks that a new bucket's region has a cluster that can hold it and give it
// an endpoint.
func validateBucketRegion(name string, bucket *Bucket, clusters []appdomain.Cluster) []Error {
	index := slices.IndexFunc(clusters, func(cluster appdomain.Cluster) bool { return cluster.Region == bucket.Region })
	switch {
	case index < 0:
		return []Error{{Service: name, Path: PathRegion, Err: fmt.Errorf("%w: %s", ErrUnknownRegion, bucket.Region)}}
	case !clusters[index].ObjectStore:
		return []Error{{Service: name, Path: PathRegion, Err: ErrBucketNoObjectStore.Detail("%s", bucket.Region)}}
	case len(clusters[index].Domains) == 0:
		return []Error{{Service: name, Path: PathRegion, Err: ErrBucketNoAppDomain.Detail("%s", bucket.Region)}}
	case len(validation.IsDNS1123Label(bucket.Region)) > 0:
		return []Error{{Service: name, Path: PathRegion, Err: ErrBucketRegionNotDNS.Detail("%s", bucket.Region)}}
	}
	return nil
}

// withPlannedBucketSecret returns sizes with the planned bucket secret at a secret key's length,
// the size a service that refers to a bucket the apply creates counts for its key.
func withPlannedBucketSecret(sizes map[string]int64) map[string]int64 {
	planned := maps.Clone(sizes)
	if planned == nil {
		planned = map[string]int64{}
	}
	planned[plannedBucketKeyRow] = BucketSecretKeyBytes
	return planned
}

// bucketTarget is what references to a bucket of the file resolve against: the bucket the
// environment holds, or until the apply creates it, one with its slug and region and an
// endpoint, name and keys to come.
func bucketTarget(name string, bucket *Bucket, live varref.Target, exists bool) varref.Target {
	if exists && live.Bucket != nil {
		return live
	}
	return varref.Target{
		Bucket: &varref.Bucket{Name: name, Region: bucket.Region, SecretKeyName: plannedBucketKeyRow},
	}
}
