package configplan

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"connectrpc.com/connect/v2"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/pkg/varref"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
)

// PathExpire is the plan path of a bucket's expiry rules.
const PathExpire = "expire"

// PathRegion is the plan path of a bucket's region.
const PathRegion = "region"

// PathMaxSize is the plan path of a bucket's size limit.
const PathMaxSize = "maxSize"

// BucketSecretKeyBytes is the length of a bucket's secret access key, which the API makes.
const BucketSecretKeyBytes = 40

// plannedBucketKeyRow is the secrets row a reference to a bucket the apply has yet to create resolves
// to in the plan. It lacks the LOCO_BUCKET_ prefix of a real bucket key's row, so no check reads
// it as one.
const plannedBucketKeyRow = "LOCO_PLANNED_BUCKET_KEY"

var (
	ErrBucketRegionFixed = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"a bucket's region is fixed once it exists, as moving it would leave its objects behind; "+
			"keep the region, or declare a bucket under a new name",
	)
	ErrBucketNoAppDomain = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region's cluster serves no app domain for the bucket's endpoint",
	)
	ErrBucketRegionNotDNS = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region's code is not a DNS label, which its S3 endpoint's host needs",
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

// flattenBucket writes the bucket's fields as the plan shows them. An expiry rule reads like
// "tmp/ after 7 days", as loco resource status (cmd/loco/resource/bucket.go expiryLabel) prints it.
func flattenBucket(bucket *Bucket, fields map[string]string) {
	fields[PathRegion] = bucket.Region
	rules := make([]string, 0, len(bucket.Expire))
	for _, rule := range bucket.Expire {
		rules = append(rules, ruleFolder(rule.Folder)+" after "+daysLabel(rule.Days))
	}
	fields[PathExpire] = formatList(rules)
	if bucket.MaxSizeBytes != nil {
		fields[PathMaxSize] = SizeLabel(*bucket.MaxSizeBytes)
	}
}

// ruleFolder names the objects an expiry rule covers: its folder, or every object.
func ruleFolder(folder string) string {
	if folder == "" {
		return "every object"
	}
	return folder
}

// SizeLabel is a byte count as loco.yaml writes it, such as 10Gi, or, when it is no whole number
// of a binary unit, rounded, such as 953.7 MiB. loco resource status (cmd/loco/resource/bucket.go
// maxSizeLabel) prints sizes the same way.
func SizeLabel(bytes int64) string {
	if quantity := resource.NewQuantity(bytes, resource.BinarySI).String(); strings.HasSuffix(quantity, "i") {
		return quantity
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	value := float64(bytes)
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	return strconv.FormatFloat(value, 'f', 1, 64) + " " + units[unit]
}

// bucketWarnings says what a change of a bucket's expiry rules or size limit does to its objects,
// and reports whether it deletes objects sooner than the bucket does now: a declared rule with
// fewer days than every live rule that covers its folder, or a rule where none did. A bucket the
// environment does not hold yet is empty, so its rules delete nothing.
func bucketWarnings(live, declared *Bucket) ([]string, bool) {
	if live == nil || declared == nil {
		return nil, false
	}
	var warnings []string
	for _, rule := range declared.Expire {
		if before, covered := expiryAge(live.Expire, rule.Folder); covered && before <= rule.Days {
			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"deletes %s older than %s; they cannot be recovered", expiredObjects(rule.Folder), daysLabel(rule.Days),
		))
	}
	deletesSooner := len(warnings) > 0
	if lowersMaxSize(live.MaxSizeBytes, declared.MaxSizeBytes) {
		warnings = append(warnings, fmt.Sprintf(
			"refuses writes while the bucket holds more than %s", SizeLabel(*declared.MaxSizeBytes),
		))
	}
	return warnings, deletesSooner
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

func daysLabel(days int32) string {
	if days == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", days)
}

// expiredObjects names the objects an expiry rule deletes.
func expiredObjects(folder string) string {
	if folder == "" {
		return "every object"
	}
	return "the objects under " + folder
}

// lowersMaxSize reports whether declared sets a lower limit than live, where nil is the platform's
// limit, the highest a bucket may set.
func lowersMaxSize(live, declared *int64) bool {
	if declared == nil {
		return false
	}
	return live == nil || *declared < *live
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

// validateBucketRegion checks that the bucket's region has a cluster that can give it an endpoint.
func validateBucketRegion(name string, bucket *Bucket, clusters []appdomain.Cluster) []Error {
	index := slices.IndexFunc(clusters, func(cluster appdomain.Cluster) bool { return cluster.Region == bucket.Region })
	switch {
	case index < 0:
		return []Error{{Service: name, Path: PathRegion, Err: fmt.Errorf("%w: %s", ErrUnknownRegion, bucket.Region)}}
	case len(clusters[index].Domains) == 0:
		return []Error{{Service: name, Path: PathRegion, Err: ErrBucketNoAppDomain.Detail("%s", bucket.Region)}}
	case len(validation.IsDNS1123Label(bucket.Region)) > 0:
		return []Error{{Service: name, Path: PathRegion, Err: ErrBucketRegionNotDNS.Detail("%s", bucket.Region)}}
	}
	return nil
}

// withPlannedBucketSecret returns sizes with the planned bucket secret at a secret key's length,
// so a service that refers to a bucket the apply creates counts the key it will get.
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
