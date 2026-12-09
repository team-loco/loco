package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// EnvBucketConfig holds the worker chart's buckets values as JSON.
const EnvBucketConfig = "LOCO_BUCKET_CONFIG"

var (
	errBucketConfigMissing = errors.New(EnvBucketConfig + " must be set")
	errBucketImage         = errors.New("buckets.image needs a repository and a tag")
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
	Route            struct {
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
	for name, value := range map[string]string{
		"route.requestTimeout":    config.Route.RequestTimeout,
		"route.streamIdleTimeout": config.Route.StreamIdleTimeout,
	} {
		if _, err := time.ParseDuration(value); err != nil {
			return BucketConfig{}, fmt.Errorf("buckets.%s: %w", name, err)
		}
	}
	return config, nil
}

func (c BucketConfig) image() string {
	return c.Image.Repository + ":" + c.Image.Tag
}
