// Package envconfig reads typed values from environment variables for the
// services' startup configuration. An unset or empty variable yields the
// fallback; an invalid value panics so that bad configuration stops startup.
package envconfig

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

var (
	ErrMissing         = errors.New("is required")
	ErrInvalidBool     = errors.New("is not a boolean")
	ErrInvalidInt      = errors.New("is not an integer")
	ErrInvalidInt32    = errors.New("is not a 32-bit integer")
	ErrInvalidDuration = errors.New("is not a duration")
	ErrNotPositive     = errors.New("must be positive")
	ErrNotFraction     = errors.New("is not a number from 0 to 1")
)

func String(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func Bool(name string, fallback bool) bool {
	raw := String(name, "")
	if raw == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		panic(fmt.Errorf("%s %q %w", name, raw, ErrInvalidBool))
	}
	return parsed
}

func Int32(name string, fallback int32) int32 {
	raw := String(name, "")
	if raw == "" {
		return fallback
	}
	parsed, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		panic(fmt.Errorf("%s %q %w", name, raw, ErrInvalidInt32))
	}
	return int32(parsed)
}

func PositiveInt32(name string, fallback int32) int32 {
	return positive(name, Int32(name, fallback))
}

func PositiveInt64(name string, fallback int64) int64 {
	raw := String(name, "")
	if raw == "" {
		return positive(name, fallback)
	}
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		panic(fmt.Errorf("%s %q %w", name, raw, ErrInvalidInt))
	}
	return positive(name, parsed)
}

// Fraction reads a number from 0 to 1.
func Fraction(name string, fallback float64) float64 {
	raw := String(name, "")
	if raw == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(raw, 64)
	if err != nil || parsed < 0 || parsed > 1 {
		panic(fmt.Errorf("%s %q %w", name, raw, ErrNotFraction))
	}
	return parsed
}

func RequiredInt(name string) int {
	raw := String(name, "")
	if raw == "" {
		panic(fmt.Errorf("%s %w", name, ErrMissing))
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		panic(fmt.Errorf("%s %q %w", name, raw, ErrInvalidInt))
	}
	return parsed
}

func positive[T int32 | int64](name string, value T) T {
	if value <= 0 {
		panic(fmt.Errorf("%s %d %w", name, value, ErrNotPositive))
	}
	return value
}

func PositiveDuration(name string, fallback time.Duration) time.Duration {
	raw := String(name, "")
	if raw == "" {
		return fallback
	}
	return ParsePositiveDuration(name, raw)
}

// ParsePositiveDuration parses one raw value of the variable name, for readers
// that split a variable into several durations.
func ParsePositiveDuration(name, raw string) time.Duration {
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		panic(fmt.Errorf("%s %q %w", name, raw, ErrInvalidDuration))
	}
	if parsed <= 0 {
		panic(fmt.Errorf("%s %q %w", name, raw, ErrNotPositive))
	}
	return parsed
}
