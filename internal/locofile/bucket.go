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

// bucketMaxSizePattern is a size in whole mebibytes, gibibytes or tebibytes, such as 500Mi, 10Gi
// or 2Ti; six digits keep the largest within int64 bytes.
var bucketMaxSizePattern = regexp.MustCompile(`^([1-9][0-9]{0,5})(Mi|Gi|Ti)$`)

var bucketSizeShifts = map[string]int{"Mi": 20, "Gi": 30, "Ti": 40}

// bucketFolderPattern is a folder: names separated and ended by "/", without a leading "/".
var bucketFolderPattern = regexp.MustCompile(`^([^/]+/)+$`)

// Bucket is S3-compatible object storage in one region. Its region is fixed once it exists.
type Bucket struct {
	Region       string                    `json:"region"`
	Expire       []BucketExpiryRule        `json:"expire,omitempty"`
	MaxSize      string                    `json:"maxSize,omitempty"`
	Environments map[string]BucketOverride `json:"environments,omitempty"`
}

// BucketOverride is the part of a bucket that one environment changes.
type BucketOverride struct {
	Region  string             `json:"region,omitempty"`
	Expire  []BucketExpiryRule `json:"expire,omitempty"`
	MaxSize string             `json:"maxSize,omitempty"`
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

// MaxSizeBytes is the bucket's size limit in bytes, or nil when the file sets none. It reads a
// bucket ResolveBuckets has validated.
func (b Bucket) MaxSizeBytes() *int64 {
	if b.MaxSize == "" {
		return nil
	}
	match := bucketMaxSizePattern.FindStringSubmatch(b.MaxSize)
	if match == nil {
		panic("locofile: unvalidated bucket maxSize " + b.MaxSize)
	}
	count, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		panic(err)
	}
	return new(count << bucketSizeShifts[match[2]])
}

func validateBucket(path string, bucket Bucket) []error {
	var errs []error
	if bucket.Region == "" {
		errs = append(errs, &FieldError{Path: path + ".region", Err: ErrBucketRegion})
	}
	if bucket.MaxSize != "" && !bucketMaxSizePattern.MatchString(bucket.MaxSize) {
		errs = append(errs, &FieldError{Path: path + ".maxSize", Err: ErrBucketMaxSize})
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
