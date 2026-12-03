// Package contextcause names cancellation reasons while preserving standard context error semantics.
package contextcause

import (
	"context"
	"fmt"
	"time"
)

// WithTimeout names the operation whose time budget expired. The cause preserves
// net.Error timeout classification when HTTP transports return context.Cause directly.
func WithTimeout(ctx context.Context, timeout time.Duration, operation string) (context.Context, context.CancelFunc) {
	cause := timeoutError{message: fmt.Sprintf("%s exceeded %s: %s", operation, timeout, context.DeadlineExceeded)}
	return context.WithTimeoutCause(ctx, timeout, cause)
}

type timeoutError struct{ message string }

func (e timeoutError) Error() string { return e.message }
func (timeoutError) Unwrap() error   { return context.DeadlineExceeded }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }
