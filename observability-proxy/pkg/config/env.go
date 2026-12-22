package config

import (
	"errors"
	"fmt"
	"time"

	"github.com/team-loco/loco/internal/clickhouse/migrations"
	"github.com/team-loco/loco/internal/envconfig"
)

var (
	errFractional  = errors.New("must be a whole number of seconds")
	errInvalidName = errors.New("is not a ClickHouse identifier")
)

func requiredStringEnv(name string) string {
	value := envconfig.String(name, "")
	if value == "" {
		panic(fmt.Errorf("%s %w", name, envconfig.ErrMissing))
	}
	return value
}

func requiredIdentifierEnv(name string) string {
	value := requiredStringEnv(name)
	if !migrations.IsIdentifier(value) {
		panic(fmt.Errorf("%s %q %w", name, value, errInvalidName))
	}
	return value
}

func ttlEnv(name string, fallback time.Duration) time.Duration {
	ttl := envconfig.PositiveDuration(name, fallback)
	if ttl%time.Second != 0 {
		panic(fmt.Errorf("%s %q %w", name, ttl, errFractional))
	}
	return ttl
}

const minSystemIngestTokenLength = 32

// systemIngestTokenEnv returns SYSTEM_INGEST_TOKEN, or "" when it is unset, which admits no system sender.
func systemIngestTokenEnv() string {
	token := envconfig.String("SYSTEM_INGEST_TOKEN", "")
	if token != "" && len(token) < minSystemIngestTokenLength {
		panic(fmt.Sprintf("SYSTEM_INGEST_TOKEN must be at least %d characters", minSystemIngestTokenLength))
	}
	return token
}
