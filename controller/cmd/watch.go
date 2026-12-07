package main

import (
	"context"
	"errors"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/team-loco/loco/internal/kubewatch"
)

// startManager runs mgr until ctx ends. A context that a dead watch canceled is an error, while
// a shutdown signal is not. It returns a dead watch's error without waiting for mgr: while its
// caches have not synced, mgr.Start ignores a canceled context and never returns.
func startManager(ctx context.Context, mgr ctrl.Manager) error {
	started := make(chan error, 1)
	go func() { started <- mgr.Start(ctx) }()
	select {
	case err := <-started:
		return err
	case <-ctx.Done():
	}
	if cause := context.Cause(ctx); errors.Is(cause, kubewatch.ErrCannotRecover) {
		return cause
	}
	return <-started
}
