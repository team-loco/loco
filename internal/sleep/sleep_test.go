package sleep

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestForReturnsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := For(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("For = %v, want %v", err, context.Canceled)
	}
}

func TestForWaitsTheDuration(t *testing.T) {
	if err := For(t.Context(), time.Millisecond); err != nil {
		t.Errorf("For = %v, want nil", err)
	}
}
