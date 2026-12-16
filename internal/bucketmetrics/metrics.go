// Package bucketmetrics names the per-bucket gauges each worker's object store reports under the system
// tenant, for the queries and the ClickHouse migrations that read them.
package bucketmetrics

const (
	// UsageBytes is a bucket's stored bytes.
	UsageBytes = "rustfs_bucket_usage_usage_bytes"
	// Objects is a bucket's object count.
	Objects = "rustfs_bucket_usage_objects_total"
	// Attribute is the data point attribute that names the gauge's bucket.
	Attribute = "bucket"
)
