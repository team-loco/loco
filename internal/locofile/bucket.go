package locofile

import (
	"regexp"
	"strconv"
)

// Bucket bounds; proto BucketSpec holds the same, update both together.
const (
	MaxBucketExpiryRules = 100
	MaxBucketExpiryDays  = 9999
	maxBucketFolder      = 1024
)

// bucketFolderPattern is a folder: names separated and ended by "/", without a leading "/".
var bucketFolderPattern = regexp.MustCompile(`^([^/]+/)+$`)

// Bucket is S3-compatible object storage in one region. Its region is fixed once it exists.
type Bucket struct {
	Region       string                    `json:"region"`
	Expire       []BucketExpiryRule        `json:"expire,omitempty"`
	Environments map[string]BucketOverride `json:"environments,omitempty"`
}

// BucketOverride is the part of a bucket that one environment changes.
type BucketOverride struct {
	Region string             `json:"region,omitempty"`
	Expire []BucketExpiryRule `json:"expire,omitempty"`
}

// BucketExpiryRule deletes the objects under Folder, or every object when Folder is empty, Days
// days after they were written.
type BucketExpiryRule struct {
	Folder string `json:"folder,omitempty"`
	Days   int32  `json:"days"`
}

// ResolveBuckets returns every bucket as it applies to env, like Resolve does for services.
func ResolveBuckets(file *File, env string) (map[string]Bucket, error) {
	return resolve(file, env, keyBuckets, validateBucket)
}

// ExpiryRuleLabel reads like "tmp/ after 7 days" or "every object after 1 day".
func ExpiryRuleLabel(rule BucketExpiryRule) string {
	return ruleScope(rule.Folder) + " after " + DaysLabel(rule.Days)
}

// ruleScope names the objects a rule for folder covers: the folder, or every object.
func ruleScope(folder string) string {
	if folder == "" {
		return "every object"
	}
	return folder
}

// DaysLabel reads like "1 day" or "7 days".
func DaysLabel(days int32) string {
	if days == 1 {
		return "1 day"
	}
	return strconv.FormatInt(int64(days), 10) + " days"
}

func validateBucket(path string, bucket Bucket) []error {
	var errs []error
	if bucket.Region == "" {
		errs = append(errs, &FieldError{Path: path + ".region", Err: ErrBucketRegion})
	}
	if len(bucket.Expire) > MaxBucketExpiryRules {
		errs = append(errs, &FieldError{Path: path + ".expire", Err: ErrBucketExpiryRules})
	}
	folders := make(map[string]bool, len(bucket.Expire))
	for _, rule := range bucket.Expire {
		rulePath := path + ".expire." + ruleName(rule.Folder)
		if !validFolder(rule.Folder) {
			errs = append(errs, &FieldError{Path: rulePath + ".folder", Err: ErrBucketFolder})
		}
		if rule.Days < 1 || rule.Days > MaxBucketExpiryDays {
			errs = append(errs, &FieldError{Path: rulePath + ".days", Err: ErrBucketExpiryDays})
		}
		if folders[rule.Folder] {
			errs = append(errs, &FieldError{Path: rulePath, Err: ErrBucketFolderRepeated})
		}
		folders[rule.Folder] = true
	}
	return errs
}

// validFolder reports whether folder is empty, for every object, or a folder within the length limit.
func validFolder(folder string) bool {
	if folder == "" {
		return true
	}
	return len(folder) <= maxBucketFolder && bucketFolderPattern.MatchString(folder)
}

// ruleName names an expiry rule in an error path: its folder, or "*" for every object.
func ruleName(folder string) string {
	if folder == "" {
		return "*"
	}
	return folder
}
