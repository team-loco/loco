package controller

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"
)

// chartBucketConfig is the JSON the worker chart renders from its default buckets values.
func chartBucketConfig(t interface{ Fatalf(string, ...any) }) string {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "charts", "loco-worker", "values.yaml"))
	if err != nil {
		t.Fatalf("read chart values: %v", err)
	}
	var values struct {
		Buckets map[string]any `json:"buckets"`
	}
	if err = yaml.Unmarshal(raw, &values); err != nil {
		t.Fatalf("parse chart values: %v", err)
	}
	encoded, err := json.Marshal(values.Buckets)
	if err != nil {
		t.Fatalf("encode buckets values: %v", err)
	}
	return string(encoded)
}

func TestBucketConfigReadsTheChartDefaults(t *testing.T) {
	config, err := ParseBucketConfig(chartBucketConfig(t))
	if err != nil {
		t.Fatalf("parse the chart's buckets values: %v", err)
	}
	if config.image() == "" || config.Resources.Limits.Memory().IsZero() || config.Route.StreamIdleTimeout == "" {
		t.Errorf("chart defaults parsed to %+v", config)
	}
}

func TestBucketConfigRejectsWhatTheServerCannotRun(t *testing.T) {
	for name, raw := range map[string]string{
		"missing":      "",
		"no image tag": `{"image":{"repository":"rustfs/rustfs"},"route":{"requestTimeout":"0s","streamIdleTimeout":"5m"}}`,
		"bad timeout": `{"image":{"repository":"rustfs/rustfs","tag":"1"},` +
			`"route":{"requestTimeout":"forever","streamIdleTimeout":"5m"}}`,
		"unknown field": `{"image":{"repository":"rustfs/rustfs","tag":"1"},"replicas":3,` +
			`"route":{"requestTimeout":"0s","streamIdleTimeout":"5m"}}`,
	} {
		if _, err := ParseBucketConfig(raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
