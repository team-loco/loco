package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/team-loco/loco/agent/pkg/domains"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

func (a *Agent) sendHeartbeats(ctx context.Context, enqueue func(*agentv1.SyncRequest)) {
	ticker := time.NewTicker(a.heartbeatInterval)
	defer ticker.Stop()
	for {
		heartbeat := a.heartbeat(ctx)
		enqueue(&agentv1.SyncRequest{Message: &agentv1.SyncRequest_Heartbeat{Heartbeat: heartbeat}})
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *Agent) heartbeat(ctx context.Context) *agentv1.Heartbeat {
	capacity := a.getCapacity(ctx)
	health := a.getHealth(ctx)
	gateway, read := a.readGateway(ctx)
	return &agentv1.Heartbeat{
		Capacity:            capacity,
		Health:              health,
		Role:                a.cfg.Role,
		Domains:             gateway.Domains,
		ObjectStore:         a.cfg.ObjectStore,
		ObjectStoreHostname: a.cfg.ObjectStoreHostname,
		GatewayAddresses:    gateway.Addresses,
		GatewayUnread:       !read,
	}
}

// readGateway returns the app domains and public addresses the gateway serves, and false when the agent
// has never read them. A failed read reports the last successful one, so a passing API error moves no
// domain or DNS record.
func (a *Agent) readGateway(ctx context.Context) (domains.Gateway, bool) {
	gateway, err := a.domains.Read(ctx)
	if err == nil {
		return gateway, true
	}
	slog.WarnContext(ctx, "failed to read the gateway's domains and addresses; reporting the last read", "error", err)
	return a.domains.Last()
}

func (a *Agent) getCapacity(ctx context.Context) *agentv1.AgentCapacity {
	capacity, err := a.inspector.Capacity(ctx)
	if err != nil {
		if ctx.Err() == nil {
			a.stats.capacityFailures.Add(1)
		}
		slog.WarnContext(ctx, "failed to read cluster capacity", "error", err)
		return nil
	}
	return capacity
}

func (a *Agent) getHealth(ctx context.Context) *agentv1.AgentHealth {
	health := a.inspector.Health(ctx)
	if !health.GetKubernetesHealthy() || !health.GetControllerHealthy() {
		slog.WarnContext(ctx, "cluster unhealthy", "message", health.GetMessage())
	}
	return health
}
