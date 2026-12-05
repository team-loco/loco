---
title: "Installation alerts"
---

Installation alerts tell operators when the Loco installation itself is in trouble: a filling ClickHouse disk, a collector that cannot export, telemetry that stopped arriving. The API checks a fixed list of rules once a minute and records an `alert.firing` event when an alert starts and an `alert.resolved` event when it ends. [Install webhooks](webhooks.md) deliver those events to any receiver, which forwards them to a notifier such as ntfy or Slack.

## Receive alerts

On **System → Webhooks**, create a webhook for your receiver and choose `alert.firing` and `alert.resolved`. Copy the signing secret shown after creation to your receiver. A system admin can also call `WebhookService.CreateWebhook` with:

```json
{
  "installation": true,
  "url": "https://notifications.example.com/loco-alerts",
  "eventTypes": ["alert.firing", "alert.resolved"]
}
```

An install webhook with an empty `eventTypes` receives alerts too. Workspace webhooks never do: alerts belong to the installation.

`cluster.silent` and `cluster.recovered` are the alert for a disconnected agent: the API records `cluster.silent` once an active cluster's agent misses three heartbeats and `cluster.recovered` when it reports again. See [cluster events](webhooks.md#cluster-events).

## How an alert moves

Each rule returns every instance of its condition that holds, one per label set: one per cluster, per pod or per disk. An instance is one alert, identified by the `fingerprint` of its labels.

1. The first evaluation that finds the condition makes the alert **pending**. Nothing is sent.
2. Once the condition has held on every evaluation for `api.alerts.pendingFor` (5 minutes by default), the alert **fires** and the API records `alert.firing`, once. Later evaluations update its value and send nothing.
3. Once a firing alert's condition has been gone for `pendingFor`, the alert **resolves** and the API records `alert.resolved`, once. A condition that returns within that time keeps the alert firing without a second `alert.firing`. A pending alert whose condition clears ends without a notification, and starts pending again if the condition returns.

Each rule runs under its own deadline, `LOCO_ALERT_RULE_TIMEOUT` (20 seconds by default). A rule that fails or times out, for example because ClickHouse is unreachable, keeps its firing alerts as they are, and the other rules still fire and resolve. Its pending alerts end, and start their pending time again when the condition is next found. The alert's state change and its event commit in one transaction, and one API replica evaluates at a time, so each change sends one event however many replicas run.

When a cluster's telemetry is stale, the firing alerts that read its platform telemetry stay as they are instead of resolving: their condition may be gone only because no data arrives. When more than three clusters are stale at once, `TelemetryStale` fires once for the installation, without a `cluster` label, instead of once per cluster, and holds every firing platform telemetry alert, its own per-cluster alerts included. When `TelemetryStale` itself cannot be evaluated, no platform telemetry alert resolves.

## Rules

| Alert | Severity | Holds when | Labels | Source |
| --- | --- | --- | --- | --- |
| `PostgresConnectionsNearMax` | critical | Connections open to the database server reach `postgresConnectionsPercent` of `max_connections` | none | PostgreSQL |
| `ClickHouseDiskNearFull` | critical | A local ClickHouse disk is `clickhouseDiskPercent` full | `disk` | ClickHouse |
| `ClickHouseInsertsFailing` | warning | ClickHouse counted failed inserts within the lookback | none | ClickHouse `system.metric_log` |
| `TelemetryStale` | warning | Loco stored no system telemetry from a cluster or the control plane for three of its collection intervals, as `ListTelemetryFreshness` reports it | `cluster`, or none fleet-wide | ClickHouse |
| `CollectorQueueBackingUp` | warning | One of a collector's export queues reaches `collectorQueuePercent` of its capacity | `cluster`, `pod` | Platform telemetry |
| `CollectorExportFailing` | warning | A cluster's collectors dropped records they failed to export within the lookback | `cluster` | Platform telemetry |
| `IngestRefused` | warning | The observability proxy refused export requests from a cluster within the lookback | `cluster` | Platform telemetry |
| `ServiceNearLimit` | warning | A Loco pod's newest CPU or memory use reaches `podLimitPercent` of its limit | `cluster`, `pod`, `resource` (`cpu` or `memory`) | Platform telemetry |
| `AgentReconnecting` | warning | An agent reconnected its sync stream `agentReconnects` times within the lookback | `cluster` | Platform telemetry |

The ClickHouse and platform telemetry rules run only when the API has a ClickHouse connection. The platform telemetry rules read what Loco's components export with [platform telemetry](platform-telemetry.md) on; without it they find nothing. The lookback is `LOCO_ALERT_LOOKBACK`, 5 minutes by default. A gauge rule compares each series' newest value within it. A counter rule counts a series' growth since its previous sample, taken from at most one lookback before the window; a lower value or a new start time is a restart, and the sample counts whole. A `cluster` label holds the cluster's ID, or `control-plane`.

The ClickHouse user the API reads with needs `SELECT` on `system.metric_log` for `ClickHouseInsertsFailing`. The chart grants it to its built-in reader user; with an external ClickHouse, grant it to the user in `api.clickhouse.existingSecret`.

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

An alert event arrives in the same envelope as every other webhook event. Its `subject` is `{"type": "alert", "id": ...}`, an ID shared by the firing and resolved events of one alert, and its `message` repeats the summary. Its `data` is the alert object of Alertmanager's webhook payload:

| Field | Value |
| --- | --- |
| `status` | `firing` or `resolved` |
| `labels` | `alertname`, `severity` and the rule's labels |
| `annotations` | `summary`, one line that names the cluster, pod or disk |
| `startsAt` | When the alert fired, RFC 3339 |
| `endsAt` | When it resolved, RFC 3339; only on `alert.resolved` |
| `fingerprint` | 16 hexadecimal digits that identify the label set; the same across every firing of it |
| `value` | The value at the last evaluation that found the condition: a share from 0 to 1 for the percentage rules, seconds since the last stored telemetry, or a count |

Deliveries are retried independently, so a receiver can get an alert's `alert.resolved` before its `alert.firing`. Order the events of one `fingerprint` by `startsAt` and `endsAt`, as Alertmanager receivers do: a `resolved` event whose `endsAt` is after a `firing` event's `startsAt` ends it, and a `firing` event with a later `startsAt` starts the alert again. The Events view grades a `critical` alert as an error and a `warning` alert as a warning.

```json
{
  "type": "alert.firing",
  "subject": {"type": "alert", "id": "0197a3c2-5d1e-7f00-8a31-6c2b9e4d1a20"},
  "message": "ClickHouse disk default is 91% full",
  "data": {
    "status": "firing",
    "labels": {"alertname": "ClickHouseDiskNearFull", "severity": "critical", "disk": "default"},
    "annotations": {"summary": "ClickHouse disk default is 91% full"},
    "startsAt": "2026-12-01T12:05:00Z",
    "fingerprint": "8f14e45fceea167a",
    "value": 0.91
  }
}
```
