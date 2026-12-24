package bucket

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect/v2"
)

func TestRetryStartsNoStepAfterCtrlC(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := retry(ctx, func() error {
		t.Error("the step ran")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("retry = %v, want %v", err, context.Canceled)
	}
}

func TestAnUploadRetriesFailuresThatCanPass(t *testing.T) {
	unavailable := connect.NewError(connect.CodeUnavailable, "down")
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{"the store's answer", errNotRegularFile, true},
		{"unavailable", unavailable, true},
		{"internal", connect.NewError(connect.CodeInternal, "broken"), true},
		{"deadline", connect.NewError(connect.CodeDeadlineExceeded, "slow"), true},
		{"refused", connect.NewError(connect.CodeFailedPrecondition, "paused"), false},
		{"sign-in", finalError{unavailable}, false},
	} {
		if got := transient(test.err); got != test.want {
			t.Errorf("%s: transient = %t, want %t", test.name, got, test.want)
		}
	}
}
