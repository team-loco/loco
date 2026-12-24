package locofile

import (
	"net/http"
	"regexp"
	"slices"
	"strconv"
)

// Bucket bounds; proto BucketSpec holds the same, update both together.
const (
	MaxBucketExpiryRules = 100
	MaxBucketExpiryDays  = 9999
	maxBucketFolder      = 1024
	MaxBucketCORSRules   = 10
	MaxBucketOrigins     = 20
	MaxBucketHeaders     = 20
	MaxBucketCORSAge     = 86400
	maxBucketOrigin      = 255
)

// The proto BucketCorsRule holds the same patterns.
var (
	// bucketOriginPattern is scheme://host[:port] with at most one "*", or "*" alone.
	bucketOriginPattern = regexp.MustCompile(
		`^([*]|[a-z][a-z0-9+.-]*://([a-z0-9._-]+(:([0-9]{1,5}|[*]))?|[a-z0-9._-]*[*][a-z0-9._-]*(:[0-9]{1,5})?))$`,
	)
	bucketRequestHeaderPattern = regexp.MustCompile(`^([*]|[A-Za-z0-9._-]{1,100})$`)
	bucketExposedHeaderPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	bucketMethods              = []string{
		http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPost, http.MethodDelete,
	}
)

// bucketFolderPattern is a folder: names separated and ended by "/", without a leading "/".
var bucketFolderPattern = regexp.MustCompile(`^([^/]+/)+$`)

// Bucket is S3-compatible object storage in one region. Its region is fixed once it exists.
type Bucket struct {
	Region       string                    `json:"region"`
	Expire       []BucketExpiryRule        `json:"expire,omitempty"`
	CORS         []BucketCORSRule          `json:"cors,omitempty"`
	Environments map[string]BucketOverride `json:"environments,omitempty"`
}

// BucketOverride is the part of a bucket that one environment changes.
type BucketOverride struct {
	Region string             `json:"region,omitempty"`
	Expire []BucketExpiryRule `json:"expire,omitempty"`
	CORS   []BucketCORSRule   `json:"cors,omitempty"`
}

// BucketExpiryRule deletes the objects under Folder, or every object when Folder is empty, Days
// days after they were written.
type BucketExpiryRule struct {
	Folder string `json:"folder,omitempty"`
	Days   int32  `json:"days"`
}

// BucketCORSRule lets pages of Origins use the bucket from the browser; the API fills the other fields.
type BucketCORSRule struct {
	Origins        []string `json:"origins"`
	Methods        []string `json:"methods,omitempty"`
	RequestHeaders []string `json:"requestHeaders,omitempty"`
	ExposedHeaders []string `json:"exposedHeaders,omitempty"`
	MaxAgeSeconds  *int32   `json:"maxAgeSeconds,omitempty"`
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
	if len(bucket.CORS) > MaxBucketCORSRules {
		errs = append(errs, &FieldError{Path: path + ".cors", Err: ErrBucketCORSRules})
	}
	for i, rule := range bucket.CORS {
		errs = append(errs, validateCORSRule(path+".cors."+strconv.Itoa(i+1), rule)...)
	}
	return errs
}

func validateCORSRule(path string, rule BucketCORSRule) []error {
	var errs []error
	check := func(field string, valid bool, err error) {
		if !valid {
			errs = append(errs, &FieldError{Path: path + "." + field, Err: err})
		}
	}
	every := func(values []string, valid func(string) bool) bool {
		return !slices.ContainsFunc(values, func(value string) bool { return !valid(value) })
	}
	check("origins", len(rule.Origins) > 0 && len(rule.Origins) <= MaxBucketOrigins, ErrBucketOrigins)
	check("origins", every(rule.Origins, validOrigin), ErrBucketOrigin)
	check("methods", len(rule.Methods) <= len(bucketMethods) && every(rule.Methods, func(method string) bool {
		return slices.Contains(bucketMethods, method)
	}), ErrBucketMethod)
	check("requestHeaders", len(rule.RequestHeaders) <= MaxBucketHeaders, ErrBucketHeaders)
	check("requestHeaders", every(rule.RequestHeaders, bucketRequestHeaderPattern.MatchString), ErrBucketRequestHeader)
	check("exposedHeaders", len(rule.ExposedHeaders) <= MaxBucketHeaders, ErrBucketHeaders)
	check("exposedHeaders", every(rule.ExposedHeaders, bucketExposedHeaderPattern.MatchString), ErrBucketExposedHeader)
	if age := rule.MaxAgeSeconds; age != nil {
		check("maxAgeSeconds", *age >= 0 && *age <= MaxBucketCORSAge, ErrBucketCORSAge)
	}
	return errs
}

func validOrigin(origin string) bool {
	return len(origin) <= maxBucketOrigin && bucketOriginPattern.MatchString(origin)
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
