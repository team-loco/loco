// Package downloadretry retries transient tooling downloads.
package downloadretry

import (
	"context"
	"log/slog"
	"time"
)

// Do makes up to three attempts, waiting five and ten seconds between failures.
func Do(ctx context.Context, download func() error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := download()
		if err == nil || attempt == 2 {
			return err
		}
		delay := time.Duration(attempt+1) * 5 * time.Second
		slog.WarnContext(ctx, "download failed; retrying", "delay", delay, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}
