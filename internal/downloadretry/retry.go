// Package downloadretry retries transient tooling downloads.
package downloadretry

import (
	"context"
	"fmt"
	"os"
	"time"
)

// Do makes up to three attempts, waiting five and ten seconds between failures.
func Do(ctx context.Context, name string, download func() error) error {
	for attempt := 0; ; attempt++ {
		err := download()
		if err == nil || attempt == 2 {
			return err
		}
		delay := time.Duration(attempt+1) * 5 * time.Second
		fmt.Fprintf(os.Stderr, "helm pull %s failed; retrying in %s\n", name, delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}
