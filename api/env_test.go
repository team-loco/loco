package main

import (
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/team-loco/loco/internal/loglevel"
)

const (
	testEnvName     = "LOCO_TEST_ENV_VALUE"
	testEnvFallback = 7
)

func panicValue(t *testing.T, fn func()) error {
	t.Helper()
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		fn()
	}()
	if recovered == nil {
		t.Fatal("expected a panic")
	}
	err, ok := recovered.(error)
	if !ok {
		t.Fatalf("panic value %v is not an error", recovered)
	}
	return err
}

func TestListEnv(t *testing.T) {
	t.Setenv(testEnvName, "")
	if got := listEnv(testEnvName); len(got) != 0 {
		t.Errorf("unset = %v, want empty", got)
	}
	t.Setenv(testEnvName, "a, b ,c")
	if got := listEnv(testEnvName); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("list = %v, want [a b c]", got)
	}
}

func TestNonNegativeInt32Env(t *testing.T) {
	t.Setenv(testEnvName, "0")
	if got := nonNegativeInt32Env(testEnvName, testEnvFallback); got != 0 {
		t.Errorf("non-negative 0 = %d, want 0", got)
	}
	t.Setenv(testEnvName, "-1")
	if err := panicValue(
		t,
		func() { nonNegativeInt32Env(testEnvName, testEnvFallback) },
	); !errors.Is(
		err,
		errNegative,
	) {
		t.Errorf("panic = %v, want %v", err, errNegative)
	}
}

func TestLogLevelEnv(t *testing.T) {
	t.Setenv(testEnvName, "")
	if _, ok := logLevelEnv(testEnvName); ok {
		t.Error("unset reported a level")
	}
	t.Setenv(testEnvName, "debug")
	if got, ok := logLevelEnv(testEnvName); !ok || got != slog.LevelDebug {
		t.Errorf("debug = %v, %v, want debug", got, ok)
	}
	t.Setenv(testEnvName, "-4")
	defer func() {
		recovered, ok := recover().(error)
		if !ok || !errors.Is(recovered, loglevel.ErrUnknown) {
			t.Errorf("-4 panicked with %v, want loglevel.ErrUnknown", recovered)
		}
	}()
	logLevelEnv(testEnvName)
	t.Error("-4 did not panic")
}
