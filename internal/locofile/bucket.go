package locofile

import (
	"fmt"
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

// MaxSizeBytes is the bucket's size limit in bytes, or nil when the file sets none.
func (b Bucket) MaxSizeBytes() (*int64, error) {
	if b.MaxSize == "" {
		return nil, nil
	}
	match := bucketMaxSizePattern.FindStringSubmatch(b.MaxSize)
	if match == nil {
		return nil, fmt.Errorf("maxSize %q: %w", b.MaxSize, ErrBucketMaxSize)
	}
	count, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("maxSize %q: %w", b.MaxSize, err)
	}
	return new(count << bucketSizeShifts[match[2]]), nil
}

// SizeLabel writes a byte count the way loco.yaml writes sizes, such as 10Gi, or rounded, such as
// 953.7 MiB, when it is no whole number of a binary unit.
func SizeLabel(bytes int64) string {
	for _, unit := range []struct {
		suffix string
		shift  int
	}{{"Ti", 40}, {"Gi", 30}, {"Mi", 20}, {"Ki", 10}} {
		if size := int64(1) << unit.shift; bytes >= size && bytes%size == 0 {
			return strconv.FormatInt(bytes/size, 10) + unit.suffix
		}
	}
	names := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	value := float64(bytes)
	unit := 0
	for value >= 1024 && unit < len(names)-1 {
		value /= 1024
		unit++
	}
	return strconv.FormatFloat(value, 'f', 1, 64) + " " + names[unit]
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
