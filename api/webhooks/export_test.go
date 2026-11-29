package webhooks

import "time"

var Blocked = blocked

func Lease(cfg Config) time.Duration { return cfg.lease() }

var DeleteExpired = deleteExpired

const RetentionBatch = retentionBatch
