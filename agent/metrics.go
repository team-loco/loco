package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/metric"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

const meterName = "github.com/team-loco/loco/agent"

// agentStats holds what the agent's own metrics report; its zero value records with no meter attached.
type agentStats struct {
	connected         atomic.Bool
	reconnects        atomic.Int64
	applySuccesses    atomic.Int64
	applyFailures     atomic.Int64
	lastApply         atomic.Int64
	heartbeatsLost    atomic.Int64
	inventoryFailures atomic.Int64
	capacityFailures  atomic.Int64
	queues            atomic.Pointer[syncQueues]
}

// syncQueues are the open sync stream's bounded queues.
type syncQueues struct {
	outbound chan *agentv1.SyncRequest
	builds   chan *agentv1.SyncResponse
}

func (s *agentStats) recordApplied(applied *agentv1.Applied) {
	if applied.GetError() != "" {
		s.applyFailures.Add(1)
		return
	}
	s.applySuccesses.Add(1)
	s.lastApply.Store(time.Now().UnixNano())
}

// register exports the stats as observable instruments on meter.
func (s *agentStats) register(meter metric.Meter) error {
	counters := []struct {
		name, description string
		value             *atomic.Int64
	}{
		{"loco.agent.sync.reconnects", "Sync streams reopened after one ended.", &s.reconnects},
		{"loco.agent.apply.successes", "Placement applies and deletions that succeeded.", &s.applySuccesses},
		{"loco.agent.apply.failures", "Placement applies and deletions that failed.", &s.applyFailures},
		{
			"loco.agent.heartbeats.lost",
			"Heartbeats dropped by a sync stream that ended before sending them.",
			&s.heartbeatsLost,
		},
		{"loco.agent.inventory.failures", "Inventory reads from the cluster that failed.", &s.inventoryFailures},
		{"loco.agent.capacity.failures", "Capacity reads from the cluster that failed.", &s.capacityFailures},
	}
	for _, c := range counters {
		if _, err := meter.Int64ObservableCounter(c.name, metric.WithDescription(c.description),
			metric.WithInt64Callback(observe(c.value.Load))); err != nil {
			return fmt.Errorf("register %s: %w", c.name, err)
		}
	}
	gauges := []struct {
		name, description, unit string
		value                   func() int64
	}{
		{
			"loco.agent.sync.connected",
			"1 while the sync stream is open and the API has answered on it.",
			"1",
			s.connectedValue,
		},
		{"loco.agent.sync.outbound.depth", "Messages waiting in the sync stream's outbound buffer.", "{message}",
			func() int64 { return s.depth(func(q *syncQueues) int { return len(q.outbound) }) }},
		{"loco.agent.build.queue.depth", "Build operations waiting for the agent to handle them.", "{operation}",
			func() int64 { return s.depth(func(q *syncQueues) int { return len(q.builds) }) }},
	}
	for _, g := range gauges {
		if _, err := meter.Int64ObservableGauge(g.name, metric.WithDescription(g.description), metric.WithUnit(g.unit),
			metric.WithInt64Callback(observe(g.value))); err != nil {
			return fmt.Errorf("register %s: %w", g.name, err)
		}
	}
	if _, err := meter.Float64ObservableGauge("loco.agent.apply.since_success",
		metric.WithDescription("Seconds since the last placement apply that succeeded."), metric.WithUnit("s"),
		metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error {
			if last := s.lastApply.Load(); last != 0 {
				o.Observe(time.Since(time.Unix(0, last)).Seconds())
			}
			return nil
		})); err != nil {
		return fmt.Errorf("register loco.agent.apply.since_success: %w", err)
	}
	return nil
}

func observe(value func() int64) metric.Int64Callback {
	return func(_ context.Context, o metric.Int64Observer) error {
		o.Observe(value())
		return nil
	}
}

func (s *agentStats) connectedValue() int64 {
	if s.connected.Load() {
		return 1
	}
	return 0
}

// depth measures one of the open stream's queues, which are empty while no stream is open.
func (s *agentStats) depth(measure func(*syncQueues) int) int64 {
	queues := s.queues.Load()
	if queues == nil {
		return 0
	}
	return int64(measure(queues))
}
