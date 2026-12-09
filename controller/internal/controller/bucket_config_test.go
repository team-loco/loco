package controller

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
	const valid = `{"image":{"repository":"rustfs/rustfs","tag":"1"},"logLevel":"warn",` +
		`"metricsIntervalSeconds":60,"traceSamplingPercent":1,` +
		`"route":{"requestTimeout":"0s","streamIdleTimeout":"5m"}}`
	if _, err := ParseBucketConfig(valid); err != nil {
		t.Fatalf("valid configuration rejected: %v", err)
	}
	for name, raw := range map[string]string{
		"missing":          "",
		"no image tag":     strings.Replace(valid, `,"tag":"1"`, "", 1),
		"bad timeout":      strings.Replace(valid, `"requestTimeout":"0s"`, `"requestTimeout":"forever"`, 1),
		"unknown field":    strings.Replace(valid, `"logLevel"`, `"replicas":3,"logLevel"`, 1),
		"unknown level":    strings.Replace(valid, `"warn"`, `"loud"`, 1),
		"no metrics cycle": strings.Replace(valid, `:60`, `:0`, 1),
		"over 100 percent": strings.Replace(valid, `"traceSamplingPercent":1`, `"traceSamplingPercent":101`, 1),
		"Go-only duration": strings.Replace(valid, `"5m"`, `"1.5h"`, 1),
	} {
		if _, err := ParseBucketConfig(raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
