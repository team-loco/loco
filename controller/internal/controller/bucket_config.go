package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// EnvBucketConfig holds the worker chart's buckets values as JSON.
const EnvBucketConfig = "LOCO_BUCKET_CONFIG"

var (
	errBucketConfigMissing = errors.New(EnvBucketConfig + " must be set")
	errBucketImage         = errors.New("buckets.image needs a repository and a tag")
	errBucketLogLevel      = errors.New("buckets.logLevel must be error, warn, info or debug")
	errBucketInterval      = errors.New("buckets.metricsIntervalSeconds must be positive")
	errBucketSampling      = errors.New("buckets.traceSamplingPercent must be between 0 and 100")
	errBucketDuration      = errors.New("must be a Gateway API duration such as 0s, 5m or 1h30m")
	// gatewayDuration is the Gateway API Duration pattern the route timeouts must match.
	gatewayDuration = regexp.MustCompile(`^([0-9]{1,5}(h|m|s|ms)){1,4}$`)
)

// BucketConfig is how every bucket's server runs: its image, size, volume class and route timeouts.
type BucketConfig struct {
	Image struct {
		Repository string `json:"repository"`
		Tag        string `json:"tag"`
	} `json:"image"`
	Resources corev1.ResourceRequirements `json:"resources"`
	// StorageClassName is the class of each bucket's volume; empty uses the cluster default.
	StorageClassName string `json:"storageClassName"`
	LogLevel         string `json:"logLevel"`
	// MetricsIntervalSeconds is how often the server exports its metrics.
	MetricsIntervalSeconds int32 `json:"metricsIntervalSeconds"`
	// TraceSamplingPercent is the share of requests the server traces.
	TraceSamplingPercent int32 `json:"traceSamplingPercent"`
	Route                struct {
		// RequestTimeout bounds a whole request; 0s lets a transfer run as long as it keeps moving.
		RequestTimeout string `json:"requestTimeout"`
		// StreamIdleTimeout ends a request that sends and receives nothing for this long.
		StreamIdleTimeout string `json:"streamIdleTimeout"`
	} `json:"route"`
}

// ParseBucketConfig reads and checks the JSON the chart renders into EnvBucketConfig.
func ParseBucketConfig(raw string) (BucketConfig, error) {
	if raw == "" {
		return BucketConfig{}, errBucketConfigMissing
	}
	var config BucketConfig
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return BucketConfig{}, fmt.Errorf("parse %s: %w", EnvBucketConfig, err)
	}
	if config.Image.Repository == "" || config.Image.Tag == "" {
		return BucketConfig{}, errBucketImage
	}
	if !slices.Contains([]string{"error", "warn", "info", "debug"}, config.LogLevel) {
		return BucketConfig{}, errBucketLogLevel
	}
	if config.MetricsIntervalSeconds <= 0 {
		return BucketConfig{}, errBucketInterval
	}
	if config.TraceSamplingPercent < 0 || config.TraceSamplingPercent > tracePercentBase {
		return BucketConfig{}, errBucketSampling
	}
	for name, value := range map[string]string{
		"route.requestTimeout":    config.Route.RequestTimeout,
		"route.streamIdleTimeout": config.Route.StreamIdleTimeout,
	} {
		if !gatewayDuration.MatchString(value) {
			return BucketConfig{}, fmt.Errorf("buckets.%s %q: %w", name, value, errBucketDuration)
		}
	}
	return config, nil
}

func (c BucketConfig) image() string {
	return c.Image.Repository + ":" + c.Image.Tag
}
