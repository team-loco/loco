---
title: "Installation alerts"
---

Installation alerts tell operators when the Loco installation itself is in trouble: a disconnected agent, a filling ClickHouse disk, telemetry that stopped arriving. The API checks a fixed list of rules once a minute and records an `alert.firing` event when an alert starts and an `alert.resolved` event when it ends. [Install webhooks](webhooks.md) deliver those events to any receiver, which forwards them to a notifier such as ntfy or Slack.

## Receive alerts

Add an install webhook that subscribes to the two alert events in the API's `INSTALL_WEBHOOKS`:

```json
[
  {
    "url": "https://notifications.example.com/loco-alerts",
    "secret": "whsec_BASE64_SIGNING_KEY",
    "eventTypes": ["alert.firing", "alert.resolved"]
  }
]
```

An install webhook with an empty `eventTypes` receives alerts too. Workspace webhooks never do: alerts belong to the installation.

## How an alert moves

Each rule returns every instance of its condition that holds, one per label set: one per cluster, per pod or per disk. An instance is one alert, identified by the `fingerprint` of its labels.

1. The first evaluation that finds the condition makes the alert **pending**. Nothing is sent.
2. Once the condition has held on every evaluation for `api.alerts.pendingFor` (5 minutes by default), the alert **fires** and the API records `alert.firing`, once. Later evaluations update its value and send nothing.
3. The first evaluation that no longer finds the condition **resolves** a firing alert and records `alert.resolved`, once. A pending alert whose condition clears ends without a notification, and starts pending again if the condition returns.

A rule that cannot be evaluated, for example because ClickHouse is unreachable, leaves its alerts as they are. One API replica evaluates at a time; the alert's state change and its event commit in one transaction, so each change sends one event however many replicas run.

## Rules

| Alert | Severity | Holds when | Labels | Source |
| --- | --- | --- | --- | --- |
| `AgentDisconnected` | critical | An active cluster's agent has missed three heartbeats, as for [`cluster.silent`](webhooks.md#cluster-events) | `cluster` | PostgreSQL |
| `PostgresConnectionsNearMax` | critical | Connections open to the database server reach `postgresConnectionsPercent` of `max_connections` | none | PostgreSQL |
| `ClickHouseDiskNearFull` | critical | A local ClickHouse disk is `clickhouseDiskPercent` full | `disk` | ClickHouse |
| `TelemetryStale` | warning | Loco stored no system telemetry from a cluster or the control plane for three of its collection intervals, as `ListTelemetryFreshness` reports it | `cluster` | ClickHouse |
| `CollectorQueueBackingUp` | warning | A collector's export queue is `collectorQueuePercent` full | `cluster`, `pod` | Platform telemetry |
| `CollectorExportFailing` | warning | A cluster's collectors dropped records they failed to export in the last 5 minutes | `cluster` | Platform telemetry |
| `IngestRefused` | warning | The observability proxy refused export requests from a cluster in the last 5 minutes | `cluster` | Platform telemetry |
| `ServiceNearLimit` | warning | A Loco pod's newest CPU or memory use reaches `podLimitPercent` of its limit | `cluster`, `pod`, `resource` (`cpu` or `memory`) | Platform telemetry |
| `AgentReconnecting` | warning | An agent reconnected its sync stream `agentReconnects` times in the last 5 minutes | `cluster` | Platform telemetry |
| `ClickHouseInsertsFailing` | warning | ClickHouse counted failed inserts in the last 5 minutes | none | Platform telemetry |

The ClickHouse and platform telemetry rules run only when the API has a ClickHouse connection. The platform telemetry rules read what Loco's components export with [platform telemetry](platform-telemetry.md) on; without it they find nothing. A `cluster` label holds the cluster's ID, or `control-plane`.

## Thresholds

The `loco-control-plane` chart sets each threshold under `api.alerts`. A null value uses the API default.

| Value | Variable | Default |
| --- | --- | --- |
| `pendingFor` | `LOCO_ALERT_PENDING_FOR` | `5m` |
| `collectorQueuePercent` | `LOCO_ALERT_COLLECTOR_QUEUE_PERCENT` | `80` |
| `podLimitPercent` | `LOCO_ALERT_POD_LIMIT_PERCENT` | `90` |
| `agentReconnects` | `LOCO_ALERT_AGENT_RECONNECTS` | `3` |
| `clickhouseDiskPercent` | `LOCO_ALERT_CLICKHOUSE_DISK_PERCENT` | `85` |
| `postgresConnectionsPercent` | `LOCO_ALERT_POSTGRES_CONNECTIONS_PERCENT` | `80` |

## Payload

An alert event arrives in the same envelope as every other webhook event. Its `subject` is `{"type": "alert", "id": ...}`, an ID shared by the firing and resolved events of one alert, and its `message` is a one-line summary that names the cluster, pod or disk. Its `data` follows the alert object of Alertmanager's webhook payload, with the summary in `message` in place of `annotations.summary`:

| Field | Value |
| --- | --- |
| `status` | `firing` or `resolved` |
| `labels` | `alertname`, `severity` and the rule's labels |
| `startsAt` | When the alert fired, RFC 3339 |
| `endsAt` | When it resolved, RFC 3339; only on `alert.resolved` |
| `fingerprint` | 16 hexadecimal digits that identify the label set; the same across every firing of it |
| `value` | The value that crossed the threshold at the last evaluation: a share from 0 to 1 for the percentage rules, seconds since the last heartbeat or stored telemetry, or a count |

```json
{
  "type": "alert.firing",
  "subject": {"type": "alert", "id": "0197a3c2-5d1e-7f00-8a31-6c2b9e4d1a20"},
  "message": "ClickHouse disk default is 91% full",
  "data": {
    "status": "firing",
    "labels": {"alertname": "ClickHouseDiskNearFull", "severity": "critical", "disk": "default"},
    "startsAt": "2026-12-01T12:05:00Z",
    "fingerprint": "8f14e45fceea167a",
    "value": 0.91
  }
}
```
