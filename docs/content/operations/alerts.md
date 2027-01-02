---
title: "Installation alerts"
---

Installation alerts tell operators when the Loco installation itself is in trouble: a filling ClickHouse disk, a collector that cannot export, telemetry that stopped arriving, a volume without a backup. The API checks a fixed list of rules once a minute and records an `alert.firing` event when an alert starts and an `alert.resolved` event when it ends. [Install webhooks](webhooks.md) deliver those events to any receiver, which forwards them to a notifier such as ntfy or Slack.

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

`cluster.silent` and `cluster.recovered` are the alert for a disconnected agent: the API records `cluster.silent` once an active cluster's agent misses three heartbeats, or sends none for as long after it enrolls, and `cluster.recovered` when it reports again. See [cluster events](webhooks.md#cluster-events).

## How an alert moves

Each rule returns every instance of its condition that holds, one per label set: one per cluster, per pod or per disk. An instance is one alert, identified by the `fingerprint` of its labels.

1. The first evaluation that finds the condition makes the alert **pending**. Nothing is sent.
2. Once the condition has held on every evaluation for `api.alerts.pendingFor` (5 minutes by default), the alert **fires** and the API records `alert.firing`, once. Later evaluations update its value and send nothing.
3. Once a firing alert's condition has been gone for `pendingFor`, the alert **resolves** and the API records `alert.resolved`, once. A condition that returns within that time keeps the alert firing without a second `alert.firing`. A pending alert whose condition clears ends without a notification, and starts pending again if the condition returns.

Each rule runs under its own 20-second deadline. A rule that fails or times out, for example because ClickHouse is unreachable, keeps its firing alerts as they are, and the other rules still fire and resolve. Its pending alerts end, and start their pending time again when the condition is next found. The alert's state change and its event commit in one transaction, and one API replica evaluates at a time, so each change sends one event however many replicas run.

While a cluster is [silent](webhooks.md#cluster-events), the firing alerts that read its agent's reports stay as they are, and no new one starts.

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
| [`VolumeLost`](#volumelost) | critical | A volume had a disk and the cluster reports none | `cluster` | Agent reports |
| [`VolumeNotCreated`](#volumenotcreated) | warning | A new volume gets no disk | `cluster` | Agent reports |
| [`VolumeNotUpdated`](#volumenotupdated) | warning | A volume's disk does not grow or take another change | `cluster` | Agent reports |
| [`VolumeUnreachable`](#volumeunreachable) | warning | No server can run the service that uses a volume | `cluster` | Agent reports |
| [`VolumeRestoreFailing`](#volumerestorefailing) | warning | A new volume cannot be filled from a backup | `cluster` | Agent reports |
| [`VolumeBackupFailing`](#volumebackupfailing) | warning | A volume's backup failed, or left temporary disks behind | `cluster` | Agent reports |
| [`VolumeBackupOverdue`](#volumebackupoverdue) | warning | A volume with files has had no daily backup for two days, and no failure is reported | `cluster` | Agent reports |
| [`VolumeBackupsOff`](#volumebackupsoff) | warning | A cluster holds volumes and makes no backups | `cluster` | Agent reports |
| [`VolumePoolNearFull`](#volumepoolnearfull) | critical | The files in a server's volume pool reach `volumePoolPercent` of its size | `cluster` | Agent reports |
| [`VolumePoolOverpromised`](#volumepooloverpromised) | warning | The sizes of the volumes in a server's pool add up to more than the pool holds outside its reserve | `cluster` | Agent reports |
| [`VolumePoolMissing`](#volumepoolmissing) | warning | A server with a volume group of the storage class reports no pool, or no server has such a volume group | `cluster` | Agent reports |
| [`StorageCountStale`](#storagecountstale) | warning | Loco has not counted a cluster's volumes and buckets for ten minutes | `cluster` | PostgreSQL |
| [`BucketNotReady`](#bucketnotready) | warning | A bucket or its keys cannot be set up or changed | `cluster` | Agent reports |
| [`ObjectStoreDown`](#objectstoredown) | critical | No pod of a cluster's object store is ready, or the store has too few disks to store an object | `cluster` | Platform telemetry |
| [`ObjectStoreDegraded`](#objectstoredegraded) | warning | A cluster's object store works without some of its pods or disks | `cluster` | Platform telemetry |
| [`ObjectStoreNearFull`](#objectstorenearfull) | critical | A cluster's object store is `objectStorePercent` full | `cluster` | Platform telemetry |

The ClickHouse and platform telemetry rules run only when the API has a ClickHouse connection. The platform telemetry rules read what Loco's components export with [platform telemetry](platform-telemetry.md) on; without it they find nothing. The lookback is 5 minutes, and three hours for what the object store reports about itself. A gauge rule compares each series' newest value within it. A counter rule counts a series' growth since its previous sample, taken from at most one lookback before the window; a lower value or a new start time is a restart, and the sample counts whole. A `cluster` label holds the cluster's ID, or `control-plane`.

The ClickHouse user the API reads with needs `SELECT` on `system.metric_log` for `ClickHouseInsertsFailing`. The chart grants it to its built-in reader user; with an external ClickHouse, grant it to the user in `api.clickhouse.existingSecret`.

The volume and bucket rules raise one alert per cluster, however many volumes have the problem. The alert's value is their number, and its summary names up to two. They leave out volumes that are being deleted and suspended organizations. One API replica counts each cluster once a minute. When a cluster's last count is older than ten minutes, these alerts neither start nor end there, and [`StorageCountStale`](#storagecountstale) fires. `VolumeBackupsOff` names only the cluster, and its value is always 1.

`VolumePoolNearFull` and `VolumePoolOverpromised` give the number of servers and name the worst pool. Their value is that pool's share. The value of `VolumePoolMissing` is the number of servers without a pool, 0 when no server can hold one.

`loco.admin.v1.StorageAdminService.ListStorageProblems` lists every volume and bucket with a problem, and `ListClusterStorage` the totals of each cluster, which one API replica counts once a minute, with a warning while the condition of a pool, object store or backups-off rule holds. A warning can differ from its alert while the cluster is silent: the alert does not change until the cluster reports again. Both need the system read role.

## Volume and bucket alerts

Run these steps with `kubectl` against the cluster in the alert's summary. This lists every placement with its problem and its last backup failure. A volume's placement is named `resource-<volume ID>`, its disk's claim `volume-<volume ID>` in the same namespace:

```sh
kubectl get placements.infra.loco.io --all-namespaces --output custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,PROBLEM:.status.rollout.problem.detail,BACKUP:.status.backups.failure.reason'
```

### VolumeLost

The disk of a volume is gone, and its service cannot start. Loco makes no empty disk in its place.

1. Look for the volume's claim and disk with `kubectl get pvc --namespace <namespace>` and `kubectl get pv`.
2. If the disk still exists in your storage, bring its server or storage back.
3. If it is gone, the owner can make a new volume [from a backup](volumes.md#backups).

### VolumeNotCreated

The storage class makes no disk for a new volume. The placement's problem says why.

1. Run `kubectl describe pvc --namespace <namespace> volume-<volume ID>` and read its events.
2. For a missing or wrong StorageClass, fix [`volumes.storageClassName`](../reference/installation.md#volumes).
3. For no free space, add disks or servers.

### VolumeNotUpdated

The volume has its disk, and a change to it fails, most often growing it. The files stay usable at the disk's present size.

1. Read the events of the claim with `kubectl describe pvc`.
2. Free space on the disk's server, or ask the owner to set the size back.

### VolumeUnreachable

A volume's disk can be on one server only, so its service runs there or nowhere. That server is down, takes no new pods or has no CPU or memory free.

1. Run `kubectl get nodes` and bring a server that is not ready back.
2. Run `kubectl uncordon <server>` on one that takes no new pods.
3. Run `kubectl describe node <server>` to see whether its CPU and memory are all requested.

### VolumeRestoreFailing

A new volume waits for the files of a backup, and the copy fails. Loco tries again. The list above shows the reason; the causes and fixes are those of [`VolumeBackupFailing`](#volumebackupfailing).

### VolumeBackupFailing

The last backup of a volume failed, or it succeeded and its temporary disk could not be removed. The reason says which. The backups the volume lists can still be restored. Loco tries again after an hour or at the next daily time.

1. Read the reason in the list above.
2. Check that the cluster reaches the backup bucket, and that the keys in the Secret of `volumes.backups.secretName` still work.
3. For a temporary disk, look at the claims, snapshots and jobs left in the namespace `loco-volume-copies`, and find out from their events why the storage driver does not delete them. The volume cannot grow until they are gone.
4. Check the [needs of volume backups](https://github.com/team-loco/loco/blob/main/charts/loco-worker/README.md#volume-backups), such as the snapshot class and free space in the pool.

### VolumeBackupOverdue

Loco backs up every volume with files once a day. This volume has had no daily backup for two days, and the cluster reports no failure. Backups made by hand do not count.

1. Check that the controller runs: `kubectl get pods --namespace loco-system`.
2. Look at the backups that run or wait: `kubectl get jobs --namespace loco-volume-copies`.
3. If many volumes wait, raise `volumes.backups.maxConcurrent` in the worker values.

### VolumeBackupsOff

The cluster holds volumes, and losing a disk loses its files. Set [`volumes.backups`](../reference/installation.md#volumes) in the worker values.

### VolumePoolNearFull

Volumes take space from a server's pool as files are written. When the pool is full, every volume on that server fails to write.

1. Add a disk to the pool's volume group and extend the pool on each server that is nearly full. The alert names the worst one.
2. Until then, ask the owners of large volumes on that server to delete files they do not need.

### VolumePoolOverpromised

Every volume in the pool has space now, and the pool fills up before all of them reach their size. Extend the pool, or watch for [`VolumePoolNearFull`](#volumepoolnearfull).

### VolumePoolMissing

Loco places no volume on a server that reports no pool, and none in a cluster without a server that has the storage class's volume group.

1. Check that the storage driver is OpenEBS LVM 1.8.0 or later. Older versions report no pool, even when it exists.
2. Run `lvs` on the server the alert names. When the pool is not there, create it in the volume group. Its name is `<volume group>/<volume group>_thinpool`.
3. When no server has the volume group, check the storage class's `volgroup` or `vgpattern` against the output of `vgs`.

### StorageCountStale

While the count is old, the alerts on the cluster's volumes, backups and buckets neither start nor end. This alert fires about 15 minutes after the last count: ten minutes until the count is old, and the [pending time](#thresholds) of five.

1. Search the API's log for `failed to count a cluster's storage`. The entry has the cluster and the error.
2. When the error is a statement timeout, compare the database's load with its usual load. A count has as long as every other query, [`DATABASE_STATEMENT_TIMEOUT`](../reference/api-environment.md) (15 seconds). In a benchmark, one cluster with a million volumes took 1.4 seconds, and 5.4 seconds with every backup failing.

### BucketNotReady

The object store refuses to create or change a bucket or its keys. A bucket that was ready keeps working.

1. Check the object store: `kubectl get pods --namespace loco-system --selector app.kubernetes.io/name=loco-object-store`.
2. Read the placement's problem in the list above, and the log of the controller.

### ObjectStoreDown

Uploads to every bucket of the cluster fail.

1. Run `kubectl get pods --namespace loco-system --selector app.kubernetes.io/name=loco-object-store` and `kubectl describe pod` on a pod that is not ready.
2. Bring back the servers and disks its pods need. The store takes uploads again once enough disks are back.

### ObjectStoreDegraded

Buckets work, and losing another pod or disk can stop uploads. Find the pod that is not ready as for [`ObjectStoreDown`](#objectstoredown), or the failed disk in the pods' logs.

### ObjectStoreNearFull

Uploads fail once the store is full. The share is of the space left for objects after the copies the store keeps.

1. Ask the owners of large buckets to delete objects or set expiry rules.
2. To grow the store, its StorageClass needs `allowVolumeExpansion: true`. Raise the size of every claim of the store, one command per pod and disk:

   ```sh
   kubectl patch pvc --namespace loco-system data0-loco-object-store-0 --patch '{"spec":{"resources":{"requests":{"storage":"200Gi"}}}}'
   ```

3. Kubernetes refuses to change the disk size of a StatefulSet. Delete it and leave its pods running, set `objectStore.diskSize` in the worker values to the same size, and upgrade the worker:

   ```sh
   kubectl delete statefulset --namespace loco-system loco-object-store --cascade=orphan
   ```

## Thresholds

The `loco-control-plane` chart sets each threshold under `api.alerts`. A null value uses the API default.

| Value | Variable | Default |
| --- | --- | --- |
| `pendingFor` | `LOCO_ALERT_PENDING_FOR` | `5m` |
| `collectorQueuePercent` | `LOCO_ALERT_COLLECTOR_QUEUE_PERCENT` | `80` |
| `podLimitPercent` | `LOCO_ALERT_POD_LIMIT_PERCENT` | `90` |
| `agentReconnects` | `LOCO_ALERT_AGENT_RECONNECTS` | `3` |
| `clickhouseDiskPercent` | `LOCO_ALERT_CLICKHOUSE_DISK_PERCENT` | `85` |
| `objectStorePercent` | `LOCO_ALERT_OBJECT_STORE_PERCENT` | `80` |
| `postgresConnectionsPercent` | `LOCO_ALERT_POSTGRES_CONNECTIONS_PERCENT` | `80` |
| `volumePoolPercent` | `LOCO_ALERT_VOLUME_POOL_PERCENT` | `80` |

## Payload

An alert event arrives in the same envelope as every other webhook event. Its `subject` is `{"type": "alert", "id": ...}`, an ID shared by the firing and resolved events of one alert, and its `message` repeats the summary. Its `data` is the alert object of Alertmanager's webhook payload:

| Field | Value |
| --- | --- |
| `status` | `firing` or `resolved` |
| `labels` | `alertname`, `severity` and the rule's labels |
| `annotations` | `summary`, one line that names the cluster, pod, disk or volumes |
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
