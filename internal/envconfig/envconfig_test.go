package envconfig

import (
	"errors"
	"testing"
	"time"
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

func TestString(t *testing.T) {
	t.Setenv(testEnvName, "")
	if got := String(testEnvName, "fallback"); got != "fallback" {
		t.Errorf("unset = %q, want the fallback", got)
	}
	t.Setenv(testEnvName, "value")
	if got := String(testEnvName, "fallback"); got != "value" {
		t.Errorf("set = %q, want value", got)
	}
}

func TestBool(t *testing.T) {
	t.Setenv(testEnvName, "")
	if !Bool(testEnvName, true) {
		t.Error("unset did not return the fallback")
	}
	t.Setenv(testEnvName, "false")
	if Bool(testEnvName, true) {
		t.Error("false parsed as true")
	}
	t.Setenv(testEnvName, "sometimes")
	err := panicValue(t, func() { Bool(testEnvName, true) })
	if !errors.Is(err, ErrInvalidBool) {
		t.Errorf("panic = %v, want %v", err, ErrInvalidBool)
	}
}

func TestInt32(t *testing.T) {
	t.Setenv(testEnvName, "")
	if got := Int32(testEnvName, testEnvFallback); got != testEnvFallback {
		t.Errorf("unset = %d, want the fallback", got)
	}
	t.Setenv(testEnvName, "-3")
	if got := Int32(testEnvName, testEnvFallback); got != -3 {
		t.Errorf("set = %d, want -3", got)
	}
	for _, value := range []string{"4294967296", "many"} {
		t.Setenv(testEnvName, value)
		err := panicValue(t, func() { Int32(testEnvName, testEnvFallback) })
		if !errors.Is(err, ErrInvalidInt32) {
			t.Errorf("%q panic = %v, want %v", value, err, ErrInvalidInt32)
		}
	}
}

func TestPositiveDuration(t *testing.T) {
	read := func() { PositiveDuration(testEnvName, time.Minute) }
	t.Setenv(testEnvName, "")
	if got := PositiveDuration(testEnvName, time.Minute); got != time.Minute {
		t.Errorf("unset = %s, want the fallback", got)
	}
	t.Setenv(testEnvName, "90s")
	if got := PositiveDuration(testEnvName, time.Minute); got != 90*time.Second {
		t.Errorf("set = %s, want 90s", got)
	}
	t.Setenv(testEnvName, "90")
	if err := panicValue(t, read); !errors.Is(err, ErrInvalidDuration) {
		t.Errorf("panic = %v, want %v", err, ErrInvalidDuration)
	}
	t.Setenv(testEnvName, "-1s")
	if err := panicValue(t, read); !errors.Is(err, ErrNotPositive) {
		t.Errorf("panic = %v, want %v", err, ErrNotPositive)
	}
}

func TestPositiveInt32(t *testing.T) {
	t.Setenv(testEnvName, "")
	if got := PositiveInt32(testEnvName, testEnvFallback); got != testEnvFallback {
		t.Errorf("unset = %d, want the fallback", got)
	}
	t.Setenv(testEnvName, "0")
	err := panicValue(t, func() { PositiveInt32(testEnvName, testEnvFallback) })
	if !errors.Is(err, ErrNotPositive) {
		t.Errorf("panic = %v, want %v", err, ErrNotPositive)
	}
}

func TestPositiveInt64(t *testing.T) {
	read := func() { PositiveInt64(testEnvName, testEnvFallback) }
	t.Setenv(testEnvName, "")
	if got := PositiveInt64(testEnvName, testEnvFallback); got != testEnvFallback {
		t.Errorf("unset = %d, want the fallback", got)
	}
	t.Setenv(testEnvName, "4294967296")
	if got := PositiveInt64(testEnvName, testEnvFallback); got != 1<<32 {
		t.Errorf("set = %d, want 4294967296", got)
	}
	for value, want := range map[string]error{"0": ErrNotPositive, "-1": ErrNotPositive, "many": ErrInvalidInt} {
		t.Setenv(testEnvName, value)
		if err := panicValue(t, read); !errors.Is(err, want) {
			t.Errorf("%q panic = %v, want %v", value, err, want)
		}
	}
}

func TestRequiredInt(t *testing.T) {
	read := func() { RequiredInt(testEnvName) }
	t.Setenv(testEnvName, "8080")
	if got := RequiredInt(testEnvName); got != 8080 {
		t.Errorf("set = %d, want 8080", got)
	}
	for value, want := range map[string]error{"": ErrMissing, "port": ErrInvalidInt} {
		t.Setenv(testEnvName, value)
		if err := panicValue(t, read); !errors.Is(err, want) {
			t.Errorf("%q panic = %v, want %v", value, err, want)
		}
	}
}

func TestFraction(t *testing.T) {
	t.Setenv(testEnvName, "")
	if got := Fraction(testEnvName, 0.25); got != 0.25 {
		t.Errorf("unset = %v, want the fallback", got)
	}
	t.Setenv(testEnvName, "1")
	if got := Fraction(testEnvName, 0.25); got != 1 {
		t.Errorf("1 = %v, want 1", got)
	}
	for _, raw := range []string{"1.5", "-0.1", "half"} {
		t.Setenv(testEnvName, raw)
		if err := panicValue(t, func() { Fraction(testEnvName, 0.25) }); !errors.Is(err, ErrNotFraction) {
			t.Errorf("%q: %v, want ErrNotFraction", raw, err)
		}
	}
}
