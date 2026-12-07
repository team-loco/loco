// Package kubewatch stops a controller-runtime cache whose watches cannot recover.
package kubewatch

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	toolscache "k8s.io/client-go/tools/cache"
)

// ErrCannotRecover is the cause of a context StopOnDeadWatch canceled.
var ErrCannotRecover = errors.New("watch cannot recover")

// StopOnDeadWatch returns a context derived from ctx and a watch error handler for a
// controller-runtime cache. The handler cancels the context when a watch fails with an error no
// retry fixes: NotFound (a CRD was removed) or Forbidden (RBAC was revoked). context.Cause then
// returns that error. The cache never surfaces watch errors, so without this the reflector
// retries them forever while the cache serves what it last saw. Every other error keeps
// client-go's default handling, which logs it and retries with backoff.
func StopOnDeadWatch(ctx context.Context) (context.Context, toolscache.WatchErrorHandlerWithContext) {
	ctx, stop := context.WithCancelCause(ctx)
	handler := func(handlerCtx context.Context, r *toolscache.Reflector, err error) {
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			stop(fmt.Errorf("%w: %s: %w", ErrCannotRecover, r.TypeDescription(), err))
			return
		}
		toolscache.DefaultWatchErrorHandler(handlerCtx, r, err)
	}
	return ctx, handler
}
