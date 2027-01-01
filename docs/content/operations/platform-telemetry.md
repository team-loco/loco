---
title: "Platform telemetry"
---

Platform telemetry is the logs, metrics and traces Loco's own components produce: the API, the controllers and the Kubernetes clusters they run on. It is on by default, so the System view can watch the installation itself, across the control plane and every worker cluster. The control plane needs its region; see [Configure it](#configure-it).

## What is collected

| Source | Signals | Turned on by |
| --- | --- | --- |
| Control-plane gateway | Request traces linked to API spans, as `loco-gateway`; `gateway.tracing.samplingRate` defaults to 100 percent, and the ingest route traces 1 in 100 worker exports | `platformTelemetry.enabled` and `clusterCollector`, with the built-in system ingest |
| API | Traces of requests and RPCs, with a client span for each PostgreSQL and ClickHouse query; Go runtime metrics; `rpc.server.call.duration` for unary RPCs by method and status code; the PostgreSQL pool's `pgxpool.*` connection and wait metrics; [data store health](#watch-the-data-stores) | `loco-control-plane` value `platformTelemetry.enabled` |
| Observability proxy | Workload ingestion traces, including the storage write and record counts; telemetry purges, with a client span for each ClickHouse delete; ingest metrics by sending cluster; Go runtime metrics | `loco-control-plane` value `platformTelemetry.enabled` |
| Every Loco collector | Their own queue size and capacity, dropped and refused records, memory limiter refusals and uptime | `platformTelemetry.enabled` or `global.platformTelemetry.enabled` |
| Control-plane `nodeCollector` | API and observability proxy container stdout logs; node, pod and container usage from the kubelet | `platformTelemetry.enabled`; logs can be disabled separately |
| Control-plane `clusterCollector` | Kubernetes cluster state, node capacity and conditions, events, and the gateway's traces | `platformTelemetry.enabled` |
| Application and build controllers | Traces of reconciles and Kubernetes API calls, controller-runtime metrics (reconciles, work queues, client requests) without the Prometheus `go_*` and `process_*` families, Go runtime metrics | `loco-worker` value `global.platformTelemetry.enabled` |
| Agent | Sync stream state and reconnect attempts, placement apply successes and failures, outbound buffer and build queue depth, failed inventory and capacity reads, Go runtime metrics, as `loco-agent` | `loco-worker` value `global.platformTelemetry.enabled` |
| Cluster node collectors | Platform container stdout logs, node metrics, cluster state and Kubernetes events from the Loco, collector and `global.platformTelemetry.namespaces` namespaces | `loco-worker` value `global.platformTelemetry.enabled` |
| Worker capacity | Effective CPU and memory requests of assigned, nonterminal pods, including workspace builds | `loco-worker` value `global.platformTelemetry.enabled` |
| Worker object store | Each bucket's stored bytes and object count (`rustfs_bucket_usage_usage_bytes` and `rustfs_bucket_usage_objects_total`, by the `bucket` attribute) and the pool's drives online and offline, erasure-set health and capacity, as `loco-object-store`; RustFS's other metrics are dropped | `loco-worker` values `objectStore.enabled` and `global.platformTelemetry.enabled` |

The agent's metrics travel through its own cluster's collector. A cluster whose agent, collector or network is down sends none, or sends them late once its collector's queue drains. The live signal for such a cluster is the cluster list: its last heartbeat and the Not reporting state.

The API, controllers and observability proxy write structured logs to standard output. The `loco-worker` chart's collector DaemonSet tails container files on each node. With `global.platformTelemetry.enabled`, logs from allowed platform namespaces go to the system tenant, with Kubernetes identity, typed fields and trace/span correlation preserved. Workload namespaces use a separate log pipeline. Collector pods' own logs are excluded to prevent collection loops.

The control-plane chart installs `nodeCollector` and `clusterCollector` when `platformTelemetry.enabled` is true. The node collector runs once per node; the cluster collector runs one active instance for the whole cluster, and also forwards the gateway's traces. Gateway traces wait in memory, so they are dropped while that instance restarts or when 16 MiB of them are waiting. `platformTelemetry.logs.enabled` defaults to true; setting it to false stops stdout forwarding while preserving kubelet metrics, cluster state and events. The API and proxy export their SDK telemetry directly to the configured endpoint.

Each node collector reads the kubelet once per collection interval, and on workers that one receiver feeds both the application and platform metrics pipelines. Pod network metrics cover each pod's default interface. The collectors leave out `k8s.pod.network.errors`, `k8s.replicaset.desired` and `k8s.replicaset.available`.

The control-plane gateway writes no access log for a successful request to `obsProxy.ingest.hostname`. A request to that host that fails with a 4xx or 5xx status, and every request to another host, keeps its access log.

The worker chart uses the same role names with its own configuration. `workloadCollector` receives application and Envoy OTLP telemetry, and of the metrics and logs it stores only Envoy's; it is enabled independently of platform telemetry. The controllers, the agent and the object store send their telemetry to `clusterCollector`. `global.platformTelemetry.logs.enabled: false` disables only platform stdout forwarding; customer logs and traces, and the metrics Loco measures for customer workloads, remain enabled.

The proxy traces admitted, decoded batches that retain at least one non-system record after tenancy filtering. HTTP and gRPC use the same ingestion path. A batch that arrives through the control-plane gateway follows the gateway's sampling decision, so the proxy traces 1 in 100 of them; a batch sent straight to the ingest Service is always traced. It starts a root span rather than adopting a span from the submitted telemetry; attributes report accepted and rejected record counts, and a storage failure marks the span as an error. Health checks, authentication failures and decoding failures do not produce proxy spans. A telemetry purge the API requests continues the API's trace: the proxy records a server span for the call and a client span for the delete on each telemetry table. A purge call without a valid purge token records no span. Proxy logs remain on standard output; the setting does not enable a proxy OTLP log exporter.

System-only batches produce no proxy spans, whether authenticated with the system ingest token or sent through a worker's platform pipelines. A mixed batch produces one ingestion span when it retains workload records. When that span returns to the proxy as system telemetry, ingestion stores it without generating another span. Loco's own SDK resources always carry `loco.telemetry.scope=platform`, even when operator resource attributes try to replace it. External collectors forwarding these signals back with a worker token must preserve that platform resource marker; arbitrary identity rewriting is outside this guarantee. With the marker preserved, self-ingestion suppresses the next generation of spans. The ClickHouse exporter's internal instrumentation and the proxy's authorization/export HTTP clients remain uninstrumented, so they cannot create another export cycle.

Ingestion failure diagnostics stay visible on proxy stdout with `loco.telemetry.internal=true`. Node collectors exclude those internal diagnostics from forwarding, so an unavailable backend cannot produce another generation of logs. Other proxy diagnostics remain collected.

The proxy stops its trace provider before stopping ingestion listeners so it can flush telemetry to itself. Requests that finish after the provider has stopped do not export a final ingestion span.

## Trace object store requests

On a worker with `objectStore.enabled` and `global.platformTelemetry.enabled`, set `objectStore.traceSamplingPercent` to an integer from 1 to 100. The default of 0 disables trace export. The setting applies to new traces. RustFS follows a valid W3C `traceparent` sampling decision, so sampled callers can raise the exported volume above the selected percentage.

The cluster collector receives RustFS traces on a separate OTLP/HTTP port, 4319. It keeps HTTP request timing, trace and parent IDs, method and response status. It drops health probes, connection spans, linked spans, span events, object paths, query strings, user agents, status text and vendor trace state. Raw requests can contain sensitive data on the hop from RustFS to the collector. Keep this port private to the pool.

Look for `loco-object-store` in the platform trace destination. With Loco ingest these spans belong to the system workspace. Sharing a trace ID with a caller does not grant its workspace access. The worker enables INFO instrumentation in RustFS’s HTTP module when needed. OTLP log export stays off. Tracing explicitly disables the RustFS JSON stdout mirror, which can include raw request spans even for unsampled requests. This keeps an older node collector from forwarding them during upgrades. The node collector strips current and ancestor spans and top-level request fields (URI, peer address, user agent, bucket, object, version and account) from RustFS JSON logs before platform export. Restrict direct access to pod logs.

## Excluding platform stdout

When the control-plane chart installs ClickHouse, its collector automatically excludes that service's stdout. The rule uses the ClickHouse chart's service identity, including `clickhouse.nameOverride`. The bundled ClickHouse pods carry the `loco.io/platform-log-owner: control-plane` label so a worker in the same cluster skips their stdout too. External ClickHouse instances need an explicit exclusion. Forwarding storage errors back into the same database can amplify an outage. Excluded records remain in the container logs; metrics and traces keep their existing collection paths.

Set `platformTelemetry.logs.exclude` for the control plane or `global.platformTelemetry.logs.exclude` for workers. Each entry is an [OTTL filter condition](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/processor/filterprocessor); any matching condition drops the platform log record after Kubernetes identity and structured fields are attached. Workload log pipelines are separate.

Both lists default to empty. Host rules are added to the internal feedback protections and the automatic in-cluster ClickHouse exclusion:

```yaml
# loco-control-plane
platformTelemetry:
  logs:
    exclude:
      - 'resource.attributes["service.name"] == "noisy-platform-service"'
```

```yaml
# loco-worker
global:
  platformTelemetry:
    logs:
      exclude:
        - 'resource.attributes["service.name"] == "noisy-platform-service"'
```

Inspect ClickHouse stdout directly with the default installation names:

```sh
kubectl logs --namespace loco-system --selector clickhouse.altinity.com/chi=loco-clickhouse --container clickhouse --tail=100
```

Use the control-plane namespace and ClickHouse installation name you configured if they differ from these defaults.

## Where it goes

By default, everything goes to the control plane's observability proxy, which stores it in ClickHouse under the **system tenant**: rows whose `WorkspaceId` is `00000000-0000-0000-0000-000000000001`. No workspace has that ID, so no customer query returns these rows. Each row names its sender in `ResourceAttributes['loco.cluster.id']`: the collecting cluster's ID for node-collected logs, or `control-plane` for directly exported API and proxy traces and metrics. The proxy's own ingest metrics also name, on each data point, the cluster that sent the records they count. On rows whose resource names `control-plane`, the materialized `ClusterId` column of the metric tables holds that data-point value; every other row keeps its resource's cluster. `ServiceName` names the component, such as `loco-api`.

With platform pipelines sending to the cluster's own exporter, a worker stores node, cluster and platform-namespace metrics once, under the system tenant; its application pipelines carry only the workload namespaces' kubelet and cluster metrics.

The proxy accepts system telemetry only from Loco's own senders:

- The API, proxy and control-plane node and cluster collectors present the token in the Secret `<release>-system-ingest-token`. `locoadm init` generates it, with a copy in the release namespace and in each collector namespace.
- A worker's collectors present the cluster's ingest token, as they do for application telemetry, and mark platform records with `loco.telemetry.scope=platform`. The collectors delete that marker from anything workloads send, and the proxy rejects a platform record that names a workspace.

System rows keep 30 days of every signal. Set `platformTelemetry.retentionDays` to change it. Both components read that one chart value: the proxy as `SYSTEM_RETENTION_DAYS`, which sets how long system rows are kept, and the API as `LOCO_SYSTEM_RETENTION_DAYS`, which sets where installation-scope queries start:

```yaml
platformTelemetry:
  retentionDays: 14
```

## Watch the pipeline

Each collector reads its own metrics every `collectionInterval` and sends them through its own platform pipeline and persistent queue, as `service.name` `node-collector`, `workload-collector` or `cluster-collector` with `loco.replica` set to its pod name. It keeps `otelcol_exporter_queue_size`, `otelcol_exporter_queue_capacity`, `otelcol_exporter_send_failed_*`, `otelcol_receiver_refused_*`, `otelcol_processor_memory_limiter_refused_*` and `otelcol_process_uptime`. Exporters with a persistent queue retry until they succeed, so their `otelcol_exporter_send_failed_*` counts only records a permanent error dropped. The gateway's traces are retried for five minutes, then dropped and counted there.

The observability proxy exports these metrics over OTLP, each naming the sending cluster in the data point's `loco.cluster.id`. A request refused before a token's signature named a cluster, such as one without a valid token, is named `unauthenticated`:

| Metric | Attributes |
| --- | --- |
| `loco.ingest.records`, `loco.ingest.bytes` | `signal`: records and protobuf bytes written |
| `loco.ingest.rejected_records` | `reason`: records ingest drops |
| `loco.ingest.failed_requests` | `reason`: `unauthenticated`, `cluster_revoked`, `token_expired`, `auth_unavailable`, `too_large`, `invalid`, `storage_unavailable`, `busy`, `body_timeout` or `unsupported_content_type`; the HTTP 503 answers are `token_expired`, `auth_unavailable`, `storage_unavailable`, `busy` and `body_timeout` |
| `loco.ingest.write.duration`, `loco.ingest.insert.errors` | `signal`: seconds from handing one request's records to the writer until the ClickHouse insert holding them finished, the wait for its batch included, and the requests whose insert failed |

Each stored log line, span and data point carries its own copy of the resource attributes and names its request sends once. The proxy limits the memory a request's rows take, copies included, to 80 MiB. It counts 1,100 bytes for each row, 48 bytes for each attribute, event, link, exemplar and bucket, the text a row shares with others once per row, and its own text twice. It counts list and map values at their size as JSON. Past the limit it drops all records of one workspace after another until the rest fits, first those that grow the most when stored: the workspace whose rows take the most memory for each byte it sent. It stores the rest, counts the dropped records in `loco.ingest.rejected_records` with the reason `expanded_size_exceeded`, and reports them to the sender, which does not send them again. A request with messages nested more than 100 deep, or with a protobuf group, is `invalid`. A request whose body takes more than 10 seconds to arrive is refused as `body_timeout`, and the collector sends it again.

A proxy pod reads 16 requests at a time, keeps up to 16 open on each gRPC connection, holds up to 128 MiB of decoded requests, and writes up to 80 MiB of rows, across logs, traces and metrics. Further requests wait in order, up to 5 seconds for each step, and are then refused as `busy`, and the collector sends them again. A small request can wait behind a large one, and one workspace that sends a lot can make others wait. Loco's own telemetry has the same limits.

When a cluster's pipeline is stuck, its own metrics wait in the same queue. `ClusterAdminService.ListTelemetryFreshness` reads, for the control plane and every cluster not removed, the time of the newest system metric stored from it, ignoring times more than five minutes ahead of the API's clock, and marks a cluster stale when that metric is older than three of its collection intervals. The System dashboard shows how long ago that was as Last telemetry on the cluster list and cluster page. `ClusterAdminService.ListCollectorFreshness` reads each collector's own `otelcol_exporter_queue_size` metric over the last ten of the cluster's collection intervals, ignoring points stamped more than five minutes ahead of the API's clock. A collector reports when that metric arrived within the last three intervals and is stale when it did not. Node collectors count once per node: a quiet node collector is not stale while another node collector on its node reports, nor when the agent no longer lists its node. A node the agent lists that has been Ready for more than three intervals, with no node collector seen in the ten intervals, is missing its collector. The control plane has no agent node list, so it reports no missing nodes. The agent's node list holds only the nodes Loco can schedule onto, so a cordoned, tainted or NotReady node is not expected: a stuck node collector on it is neither stale nor missing once its last metric leaves the window. A collector whose clock runs behind the API's by more than three intervals shows as stale, and one running more than five minutes ahead is not counted. Each cluster carries the count of reporting collectors, the counts of stale collectors and missing nodes, and up to ten names of each. System metrics has a Telemetry pipeline section with the same times, the collector counts and the names of collectors not reporting, and charts per cluster of collector queue fill, send failures and refused records, and the proxy's ingested records, refused requests and write latency. The proxy's metrics carry the control plane's region, so `region:` keeps them only in that region.

The cluster list opens with a Control plane entry. Its page reads only the telemetry the control plane stores: its nodes from `ClusterAdminService.ListClusterNodes` with `cluster_id` `control-plane`, with each node's ready state and CPU and memory use; the API, observability proxy and dashboard's CPU and memory against their limits, and their restarts; and its collectors' queue fill. It has no pause, remove or join token. While Loco stores no control-plane telemetry, the page says platform telemetry is off; when its newest metric is stale, a notice above the charts names that metric's time.

## Watch the data stores

Every minute, one API instance at a time reads the health of PostgreSQL and ClickHouse and exports it as `loco-api` metrics. These samples leave out `loco.replica`, `service.instance.id` and `service.version`, so each metric stays one series whichever instance or release took it.

| Metric | What it measures |
| --- | --- |
| `loco.postgres.database.size` | Bytes the API's database takes |
| `loco.postgres.connections`, `loco.postgres.connections.max` | Backends connected to any database on the PostgreSQL server (`numbackends` in `pg_stat_database`), and its `max_connections` |
| `loco.clickhouse.disk.used`, `loco.clickhouse.disk.free` | Bytes used and free on each of the ClickHouse server's local disks, by `clickhouse.disk`; object storage disks are left out |
| `loco.clickhouse.parts.active` | Active parts of the tables in Loco's telemetry database |
| `loco.clickhouse.parts.max_per_partition` | Most active parts in any one partition of those tables; ClickHouse refuses inserts into a partition with too many |
| `loco.clickhouse.merges.running` | Merges running in Loco's telemetry database |
| `loco.clickhouse.inserts.failed` | Inserts into any database on the server that failed, counted by ClickHouse since it started |

The ClickHouse user the API reads with needs `SELECT` on `system.disks`, `system.parts`, `system.merges` and `system.events`. The chart grants them to its built-in reader user; with an external ClickHouse, grant them to the user in `api.clickhouse.existingSecret`. System metrics charts these in a Data stores section; its disk charts draw the most used and the least free bytes on any one disk.

The Data stores section also lists the 20 organizations whose logs, metrics and traces take the most ClickHouse disk, with each one's share of the disk all telemetry tables take, from `ClusterAdminService.ListOrgTelemetryStorage`. Telemetry no organization owns, Loco's own and its clusters', is one row. ClickHouse keeps the tenants of a day in the same parts, so the disk is estimated: a materialized view on every telemetry table adds the rows and uncompressed bytes of each insert to `otel_storage`, by day, organization, workspace, resource and table, and each table's bytes on disk are split across organizations by those bytes. Every organization therefore pays its table's shared compression ratio: an organization whose telemetry compresses better than the rest shows more disk than it takes, and one whose telemetry compresses worse shows less. The rows of `otel_storage` expire a day after the telemetry they count, and a purge deletes them with it. A purged or expired row keeps its disk until a merge rewrites its part; the share of each table's disk those rows hold, by row count, shows as an Unattributed row until then.

## Read it through the API

A user with the system read or system admin role reads the system tenant through `loco.admin.v1.ObservabilityAdminService`, which has the calls the dashboard uses for a workspace: logs, log buckets, live tail, metrics, traces, trace buckets and a single trace. Each request carries the same `params` as its `loco.observability.v1.ObservabilityService` counterpart and no `scope`, and each call returns the same response. Metrics requests also take `group_by` and `top_groups`. The system tenant's ID is not a workspace ID, so a workspace request that names it gets `permission_denied`. Anyone else, including a workspace or organization admin, gets `permission_denied`. Grant the role with `locoadm admin`.

In the installation scope:

- Queries accept `component:` (the sending component, such as `loco-api` or `loco-controller`), `cluster:` (the worker cluster's ID, or `control-plane`) and `node:` (the Kubernetes node name), next to `level:`, `region:`, `replica:`, text search and the other [query syntax](../reference/log-queries.md). Metrics queries accept the same fields except `level:` and text, and `component:`, `cluster:` and `node:` take no number comparisons. In metrics requests, `attributes` accepts the keys `component`, `cluster` and `node`. The `node` key matches `ResourceAttributes['k8s.node.name']`, together with `cluster` to distinguish equal node names in different clusters.
- A query that uses `resource:`, `build:` or `run:` fails with `invalid_argument`; those fields belong to workspaces.
- Metrics cover what the senders export: the API's runtime, stream, RPC and database pool metrics, the controllers' runtime and controller-runtime metrics, the agent's runtime and sync metrics, and the collectors' platform metrics. The collectors name each Loco pod's kubelet and cluster-state metrics, and the Deployments of the API, proxy, dashboard and controllers and the proxy's HorizontalPodAutoscaler, by component, so `component:` also selects their limits, restarts and replicas.
- A `rate` over a histogram, such as `rpc.server.call.duration`, counts its observations per second. `attribute_in` keeps data points whose attribute holds any of the listed values, such as the server-fault status codes of an RPC.

To read the rows directly, query ClickHouse as an admin:

```sql
SELECT Timestamp, ServiceName, SeverityText, Body
FROM loco_obs.otel_logs
WHERE WorkspaceId = '00000000-0000-0000-0000-000000000001'
ORDER BY Timestamp DESC
LIMIT 100
```

## Configure it

Cluster capacity totals in the System dashboard come from each agent's heartbeat report, the same report the API uses to decide whether a deployment fits. Node lists, reservation treemaps and workspace allocations come from ClickHouse. Worker platform telemetry, on by default, populates them while its destination points at the control plane. A custom platform exporter sends those observations to that backend instead; the control plane cannot display data it does not receive. No metrics-server installation is required.

The agent reports reservations through a private endpoint scraped by the cluster collector, from the same pod watch as its heartbeat capacity report. Native allocatable capacity and node usage are sampled separately. The dashboard distinguishes missing observations from zero and marks observations stale after three collection intervals. Capacity reads consider the most recent 24 hours; this operational window is independent of telemetry retention. An inspector pins its reservation collection while paging or searching. Refresh it when that collection is no longer available.

In System, open a cluster to select a node and inspect its CPU or memory reservations and usage. The treemap groups the node's reservations by Kubernetes namespace, counting builds in the namespace they run in, and lets you inspect the exact remaining namespaces. A workspace's namespace opens that workspace's resources on the node. Open an organization to rank its workspaces by allocated CPU or memory, then use the existing Resources list. Configured size remains the desired per-replica size. Runtime reservations follow the selected environment; builds belong to the workspace and remain visible across environments. Partial cluster coverage is shown explicitly.

On the control plane, set its physical region. The chart refuses to render without it while platform telemetry is on, with `platformTelemetry.region is required when platform telemetry is enabled`. It is independent of the default region for new services. `locoadm init` sets it to the `--region` it is given:

```yaml
platformTelemetry:
  region: us-ca-1
```

`platformTelemetry.collectionInterval` defaults to 60s for kubelet and cluster metrics and accepts at most 5m. Events use a watch. The node collector measures actual resource usage; the cluster collector reads Kubernetes object state, such as replicas, allocatable capacity and node conditions. API runtime metrics describe the API process and do not replace these infrastructure metrics.

Each control-plane role follows `platformTelemetry.enabled` by default. Setting `nodeCollector.enabled: false` or `clusterCollector.enabled: false` delegates that role while retaining SDK export. Without the control plane's `clusterCollector`, its gateway records no traces. When both installation charts share a cluster, as `locoadm init --single-cluster` sets up, each release runs its own node and cluster collectors under its own names. The control-plane collectors send the API, proxy and dashboard pods with the control-plane token, so they appear as `control-plane` with their component names, and the worker's node collector skips logs the control plane owns. Node metrics and node and cluster state are stored once per release, under both cluster IDs. Turning the control-plane roles off hands their collection to the worker, which stores the control-plane pods under the worker's cluster ID instead. Collector deployment settings, including `namespaceOverride`, belong under the role values.

Each worker stamps its records with `global.region`, which the worker chart always requires. `installation`, `cluster` and `environment` are optional; each set value is added as `loco.installation.id`, `k8s.cluster.name` and `deployment.environment.name`:

```yaml
global:
  platformTelemetry:
    installation: production
    cluster: us-ca-1-a
    environment: production
```

## Turn it off

Set `platformTelemetry.enabled: false` on the control plane, or `global.platformTelemetry.enabled: false` on a worker. The control plane then needs no region, and the System view gets nothing from that chart. Turning off `obsProxy` on the control plane requires turning platform telemetry off or setting `platformTelemetry.exporter.endpoint`.

## Send it somewhere else

Control-plane gateway tracing goes through the control plane's `clusterCollector` to the built-in system ingest. An external gateway tracing destination needs a separate OTLP/gRPC configuration.

Each chart takes an OTLP/HTTP endpoint and headers for an operator's own collector or backend. With an endpoint set, that chart's platform telemetry goes only there and nothing of it reaches the observability proxy; customer telemetry still does.

```yaml
# loco-control-plane
platformTelemetry:
  region: us-ca-1
  exporter:
    endpoint: https://otel.example.com
    headers:
      Authorization: Bearer EXAMPLE_TOKEN
```

```yaml
# loco-worker
global:
  platformTelemetry:
    exporter:
      endpoint: https://otel.example.com
      headers:
        Authorization: Bearer EXAMPLE_TOKEN
```

The API exports traces to `<endpoint>/v1/traces` and metrics to `/v1/metrics`. Controllers send traces and metrics, and the agent and the object store metrics, to the cluster collector. Control-plane collectors use `platformTelemetry.exporter`; worker platform collectors use `global.platformTelemetry.exporter`. Collectors forward their records with persistent queues and retries. See the [`loco-control-plane`](https://github.com/team-loco/loco/blob/main/charts/loco-control-plane/README.md#platform-telemetry) and [`loco-worker`](https://github.com/team-loco/loco/blob/main/charts/loco-worker/README.md#kubernetes-platform-telemetry) chart READMEs for the details.
