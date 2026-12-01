// Package observabilityconfig resolves resource and deployment observability settings.
package observabilityconfig

import deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"

type Config struct {
	InjectOtel bool
	// TraceSampling is the percent of traces kept, from 0 to 100.
	TraceSampling int32
}

func Defaults() Config {
	return Config{InjectOtel: true, TraceSampling: 100}
}

// Resolve applies an explicit deployment value over the resource setting and default.
func Resolve(resource, deployment *deploymentv1.ObservabilityConfig) Config {
	cfg := Defaults()
	for _, settings := range []*deploymentv1.ObservabilityConfig{resource, deployment} {
		if settings == nil {
			continue
		}
		if settings.InjectOtel != nil {
			cfg.InjectOtel = settings.GetInjectOtel()
		}
		if settings.TraceSampling != nil {
			cfg.TraceSampling = settings.GetTraceSampling()
		}
	}
	return cfg
}

func (c Config) Proto() *deploymentv1.ObservabilityConfig {
	return &deploymentv1.ObservabilityConfig{InjectOtel: new(c.InjectOtel), TraceSampling: new(c.TraceSampling)}
}
