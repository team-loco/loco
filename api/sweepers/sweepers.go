// Package sweepers holds the periodic jobs that reclaim build sources, images, registry credentials
// and placement windows, and the one that reports silent clusters.
package sweepers

import (
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
)

// scheduler is the producer of the events the sweepers record.
var scheduler = events.Producer{Type: genDb.ProducerTypeScheduler}
