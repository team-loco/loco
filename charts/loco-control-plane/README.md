# loco-control-plane

`loco-control-plane` installs one region's dashboard, API, observability proxy, Gateway, OpenBao and, optionally, ClickHouse. The API serves ordinary RPCs and the observability RPCs at the same public API address, reading ClickHouse directly with a read-only user; the observability proxy ingests OTLP and deletes telemetry when the API asks it to. Agents enroll with a single-use join token and connect with their persisted identity; user authentication uses the configured identity provider.

Provide these dependencies before installing the chart:

| Dependency | Configuration |
| --- | --- |
| PostgreSQL | `DATABASE_URL` in the API environment Secret; use a direct connection for startup migrations. Set `DATABASE_POOL_ADDRESS` to route ordinary queries through a transaction pooler. Or `postgres.enabled: true` runs it on CloudNativePG; see [Bundled PostgreSQL](#bundled-postgresql). |
| Identity provider | `AUTH_ISSUERS` in the API environment Secret, with the issuer, the audience and the `web` client people sign in with. Everyone signs in through the first issuer that has `web`. |
| Source object storage | Existing S3-compatible bucket and `LOCO_SOURCE_BUCKET*` API environment settings. Without a bucket, source builds are disabled. |
| Application image registry | Existing registry and `LOCO_REGISTRY_*` API environment settings. Builders and worker nodes must also reach this registry. Or `registry.enabled: true` runs one; see [Bundled registry](#bundled-registry). |
| Regional ClickHouse | `clickhouse.enabled: true` runs it in the release namespace, or provide an external ClickHouse with Keeper and supply the API reader, proxy migrator and proxy ingest DSNs through existing Secrets. |
| cert-manager | The cert-manager controller, which also issues OpenBao's serving certificate. The chart issues one Certificate per Gateway listener with the Issuer set in `certManager.issuer`, the same options as `loco-worker`: `type: acme` needs `certManager.issuer.email` and `certManager.issuer.solvers`, cert-manager's own solver list, which the chart renders verbatim; create any Secret a solver references yourself. `selfSigned` needs neither. `certManager.issuer.create: false` uses an existing issuer by `name` and `kind`. `gateway.tlsSecretName` serves your own Secret on every listener without Gateway Certificates, which limits a Gateway with several listeners to HTTP/1.1, as described below; `certManager.enabled: false` serves plain HTTP on port 80. A self-signed ClusterIssuer with `certManager.issuer.create: true` is created independently of the Gateway Certificates, so workers on the same cluster can reference it. |
| Envoy Gateway | The Envoy Gateway controller in `gatewayNamespace`. The chart creates its own GatewayClass, EnvoyProxy and Gateway; `gateway.create: false` attaches the routes to the existing Gateway `gateway.name` instead. |

Create the API environment Secret outside Helm. The chart reads environment-variable keys directly from that Secret, so credentials do not enter Helm values or the release manifest. A complete installation configures `DATABASE_URL`, `AUTH_ISSUERS`, the source bucket and the registry.

```sh
kubectl -n loco-system create secret generic regional-api-env \
  --from-env-file=/secure/loco-api.env
```

`api.systemAdmins` and `api.systemReaders` list the emails the API makes system admins and system readers on their first verified sign-in, as `LOCO_SYSTEM_ADMINS` and `LOCO_SYSTEM_READERS`; see [installation roles](../../docs/content/operations/self-hosting.md#installation-roles).

`api.invitationTtl` sets `INVITATION_TTL`. Core sends no email; the inviter copies and shares the invitation link. Installations that want email consume `invitation.created` and `invitation.resent` through [installation webhooks](../../docs/content/operations/webhooks.md) configured in **System → Webhooks**.

Typed settings under `api.limits` expose every install count limit, including resource and membership caps, history counts and telemetry retention days. `api.defaults` exposes service CPU, memory, replicas, autoscaling, health and deployment defaults, and `disk`, the local disk cap of every service and job container, which no service or job can change. `api.retention.events` sets `EVENTS_RETENTION`; `api.retention.audit` sets `AUDIT_RETENTION`; `api.retention.images` sets `LOCO_IMAGE_RETENTION`. `api.joinToken.ttl` and `api.joinToken.maxTtl` set the default and maximum join-token lifetimes. `api.alerts` sets the [installation alert](../../docs/content/operations/alerts.md) thresholds: `pendingFor`, `collectorQueuePercent`, `podLimitPercent`, `agentReconnects`, `clickhouseDiskPercent`, `objectStorePercent`, `postgresConnectionsPercent` and `volumePoolPercent`. Null numeric settings and empty strings preserve the API's defaults. Both chart schemas validate value types and bounds. A typed setting and its corresponding `api.env` entry cannot both be supplied.

```yaml
api:
  limits:
    resourcesPerWorkspace: 200
    logRetentionDays: 30
  defaults:
    cpu: 200m
    minReplicas: 2
    maxReplicas: 4
  retention:
    events: 2160h
  joinToken:
    maxTtl: 168h
```

`api.github` turns on deploying from GitHub through a GitHub App. Set `appId`, `appSlug` and `clientId`, and name the Secret that holds the app's PEM private key and its OAuth client secret in `existingSecret` (keys `private-key` and `client-secret` by default). `locoadm github-app create` creates the app, writes its credentials to an environment file and prints these values; see [API environment](../../docs/content/reference/api-environment.md#github). For an app created by hand, on GitHub set both the app's setup URL and its callback URL to `<dashboard URL>/github/setup`, and give the app the **Members** organization permission (read), which checks that the user connecting it is an admin of the account.

```yaml
api:
  github:
    appId: 123456
    appSlug: loco-deploys
    clientId: Iv23liExample
    existingSecret:
      name: loco-github-app
      webhookSecretKey: webhook-secret
```

`existingSecret.webhookSecretKey` turns on push-to-deploy: it names the Secret key that holds the app's webhook secret, which the chart passes to the API as `LOCO_GITHUB_WEBHOOK_SECRET`. For an app created by hand, on GitHub set the app's webhook URL to `<API URL>/github/webhook`, set its content type to `application/json` and its webhook secret to the same value, and subscribe the app to the **Push** event, and to the **Pull request** event with the **Pull requests** (read and write) permission for pull request previews. [API environment](../../docs/content/reference/api-environment.md#github) describes what a push deploys.

Set other nonsecret API options through `api.env`; [API environment](../../docs/content/reference/api-environment.md) lists every variable the API reads. The chart supplies `APP_PORT` and, while `obsProxy.enabled` is true, `CLICKHOUSE_URL`, `CLICKHOUSE_DB` and `LOCO_OBS_PROXY_URL`, the proxy's Service on `obsProxy.ingest.port`; `api.env` cannot override them.

Open log tails and deployment watches periodically recheck access. Set these optional API settings through `api.env` or the API environment Secret:

| Variable | Default | Meaning |
| --- | --- | --- |
| `LOCO_STREAM_AUTH_INTERVAL` | `5s` | Positive duration between credential and permission checks, including idle streams. |
| `LOCO_STREAM_AUTH_TIMEOUT` | `2s` | Positive timeout for each check and the write grace before aborting a blocked HTTP stream; at most `LOCO_STREAM_AUTH_INTERVAL`. |

See [open streams and access changes](../../docs/content/operations/access.md#open-streams-and-access-changes) for revocation timing.

Each API replica holds at most `api.streams.maxPerReplica` streams open (500 by default) and `api.streams.maxPerCaller` for one caller (50); past either it refuses the stream with `ResourceExhausted` and counts it in the `loco.api.streams.refused` metric, beside `loco.api.streams.open`. The gateway's circuit breaker for the API counts per Envoy proxy pod: each Envoy proxy allows `api.replicaCount` × (`api.streams.maxPerReplica` + 1024) requests at once, so open streams through one proxy leave it 1,024 unary requests per API replica before it answers 503.

`LOCO_TARGET_PLATFORM` selects the installation's application processor: `linux/amd64` (default) or `linux/arm64`. Set it through `api.env` or the API environment Secret. The API rejects other values at startup. Workers report the platforms their actual Kubernetes nodes support. New deployments and builds require a compatible worker. Builds run on native matching nodes, pass the explicit target to BuildKit and validate the resulting image configuration before publishing. Application Pods select only nodes matching the target. The API machine's processor does not choose this value.

The target is saved with every build and deployment. Changing the installation target requires rebuilding source images for new deployments; it does not rewrite the target of a retained deployment or rollback. A multi-architecture worker can run both old and new snapshots on their matching nodes.

`LOCO_PUBLIC_IMAGE_MAX_BYTES` sets the API's prebuilt public-image budget in bytes, defaulting to `1073741824` (1 GiB). Set it through `api.env` or the API environment Secret; it must be a positive integer. The API sums manifest-declared sizes of unique compressed layer blobs and the image config for each variant eligible for the installation target, counting a repeated digest once within each variant. Each variant must fit independently because workers choose the variant from the pinned index, including CPU-specific variants, entries with an omitted platform and nested indexes. Other platforms and manifest JSON are excluded. Invalid or conflicting blob sizes are rejected. An over-budget image fails during resolution, before deployment or placement writes, with the measured size and limit in bytes. Images remain pinned to the immutable digest of the original image or index, and the selected variant must support the installation target.

Source-built images use the worker chart's `builds.maxImageSize` budget (default `1Gi`), enforced by the builder before pushing. That budget counts the actual unique blobs in the OCI output layout, including manifest blobs. Neither budget limits the decompressed filesystem size. Configure the two budgets separately for the installation's pull and storage capacity.

```yaml
controlPlaneHostname: api.region.example.com
ui:
  hostname: app.region.example.com
  image:
    tag: sha-COMMIT@sha256:DIGEST
gatewayNamespace: loco-system
certManager:
  issuer:
    email: ops@region.example.com
    solvers:
      - dns01:
          cloudflare:
            apiTokenSecretRef:
              name: cloudflare-api-token
              key: api-token
api:
  image:
    tag: sha-COMMIT@sha256:DIGEST
  existingSecret: regional-api-env
  env:
    APP_ENV: PRODUCTION
    WEB_URL: https://app.region.example.com
obsProxy:
  image:
    tag: sha-COMMIT@sha256:DIGEST
openbao:
  seal:
    static:
      existingSecret:
        name: openbao-seal
  snapshots:
    s3:
      endpoint: https://s3.region.example.com
      bucket: region-openbao-snapshots
      existingSecret:
        name: openbao-snapshots-s3
clickhouse:
  enabled: true
```

The chart runs OpenBao for the API's secrets key and the `ed25519` keys `openbao.transit.ingestKey` and `openbao.transit.registryKey` that sign ingest and registry access tokens, and sets the API's `LOCO_SECRETS_TRANSIT_*` and `LOCO_INGEST_TRANSIT_KEY` settings. `api.registry.auth: token` also sets `LOCO_REGISTRY_AUTH=token`, `LOCO_REGISTRY_TRANSIT_KEY` and `LOCO_REGISTRY_TRANSIT_KEY_VERSION` from `api.registry.transitKeyVersion` (1 by default) and `LOCO_REGISTRY_TOKEN_SERVICE` from `api.registry.service`, which token mode requires; the default `static` sets none of them; the API logs in to OpenBao with its ServiceAccount `<release>-api`. Create its seal key Secret, named in `openbao.seal.static.existingSecret.name`, before installing; OpenBao serves TLS from a CA the chart issues with cert-manager, so the cert-manager controller is required even with `certManager.enabled: false`. [The secrets key provider](../../docs/content/operations/secrets-key-provider.md#openbao-in-the-control-plane-chart) describes the seal options, the setup Job, the recovery keys it writes to `<release>-openbao-init` for you to move offline, and an external OpenBao.

```sh
openssl rand -base64 32 | tr -d '\n' |
  kubectl -n loco-system create secret generic openbao-seal --from-file=key=/dev/stdin
```

The chart also uploads hourly raft snapshots to the region's object storage; set `openbao.snapshots.s3.endpoint`, `openbao.snapshots.s3.bucket` and the Secret `openbao.snapshots.s3.existingSecret` with the `access-key-id` and `secret-access-key` keys, or `openbao.snapshots.enabled: false`.

For in-cluster ClickHouse, create the Secrets named by `clickhouse.clickhouse.users[].password_secret_name` in the release namespace. Each holds `password` and `url` keys; the URL is `clickhouse://USER:PASSWORD@clickhouse-CHI_NAME.NAMESPACE.svc:9000`, where `CHI_NAME` is `clickhouse.fullnameOverride`. The operator Secret, named by `clickhouse.operator.fullnameOverride`, holds `username` and `password`. `locoadm init` generates these Secrets with 64-character hex passwords. The chart references them by name: an install or upgrade fails and names the Secret when one is missing, and `helm template` renders without a cluster.

`openbao.setup.ttlSecondsAfterFinished` cleans the completed OpenBao setup Job after 3600 seconds by default; `null` keeps the Job. `openbao.setup.annotations` adds annotations to it. `openbao.setup.timeoutSeconds` bounds setup. Flux drift detection ignores the Job so TTL cleanup does not cause another run.

The API requests 100m CPU and 256Mi memory and is limited to 2 CPUs and 1Gi. `gateway.autoscaling.targetCPU` and `obsProxy.ingest.autoscaling.targetCPU` set the average CPU per pod at which Envoy and the ingest proxy add a replica, as a CPU amount such as `140m` or `0.5`. The Go runtime sets `GOMAXPROCS` from the CPU limit, rounding a limit below 2 up to 2. Every Go container (the API, the ingest proxy and OpenBao) has a CPU limit of at least 2. The chart sets the API's `GOMEMLIMIT` from its container memory limit unless `api.env` sets it. OpenBao gets `GOMEMLIMIT` equal to its memory limit. `obsProxy.ingest.env.GOMEMLIMIT` is 600MiB; keep it at about 60% of `obsProxy.ingest.resources.limits.memory`, which leaves room for the rows being written. ClickHouse requests 1 CPU and 4Gi and is limited to 4 CPUs and 4Gi.

With an external ClickHouse, leave `clickhouse.enabled: false` and name Secrets holding each user's URL in `api.clickhouse.existingSecret` (read-only), `obsProxy.ingest.clickhouse.migratorExistingSecret` and `obsProxy.ingest.clickhouse.existingSecret`. The ingest user needs `INSERT, SHOW COLUMNS` on the database and `ALTER UPDATE, ALTER DELETE` on each telemetry table the proxy purges, as `clickhouse.clickhouse.users` grants `loco_ingest`. The API's reader user needs `SELECT` on the database and on `system.disks`, `system.parts`, `system.merges` and `system.events`, as the chart grants `loco_reader`.

Install from the checked-out release or its published chart artifact with these values:

```sh
helm upgrade --install regional ./charts/loco-control-plane \
  --namespace loco-system --create-namespace \
  --values /secure/regional-values.yaml --wait --wait-for-jobs --timeout 10m
```

The Gateway has one listener per hostname: `ui.hostname`, `controlPlaneHostname`, `obsProxy.ingest.hostname` when ingest is published, and each `hostname` in `gateway.extraListeners`. HTTPS on 443 with a Secret from cert-manager or `gateway.tlsSecretName`, HTTP on port 80 when `certManager.enabled` is false. The chart's own listeners admit HTTPRoutes from the release namespace. An extra listener admits HTTPRoutes from the namespaces in its `namespaces` list, or from the release namespace when the list is empty, and gets a Certificate of its own, so services outside the chart get HTTPS on the control-plane Gateway:

```yaml
gateway:
  extraListeners:
    - hostname: auth.example.com
      namespaces: [sign-in]
```

With cert-manager, each listener gets its own Certificate, `<release>-<listener>`, covering only that listener's hostname, and serves the Secret `<release>-<listener>-tls`; the listener is `ui`, `api`, `ingest`, or the hostname of an extra listener. A hostname the issuer cannot prove blocks HTTPS only on its own listener. Each listener serves no HTTPS until its Certificate issues. No two listeners' certificates cover the same hostname, so Envoy Gateway negotiates HTTP/2 on each, which worker agents need for their Sync stream to the API, and browsers do not reuse one connection across hostnames.

A Secret named in `gateway.tlsSecretName` serves every listener and must cover every hostname. When the Gateway has more than one listener, their certificates overlap, and Envoy Gateway serves them HTTP/1.1 only to stop browsers reusing one connection across hostnames, so worker agents cannot connect to the API. Use cert-manager for a Gateway with agents, or set `gateway.create: false` and attach the routes to a Gateway that gives each listener its own Secret. The NetworkPolicies in a namespace behind an extra listener must admit the Envoy pods in `gatewayNamespace`. Hostnames must be unique across the chart's listeners and `gateway.extraListeners`; the chart fails on a repeat.

`dns.enabled: true` fills the Gateway Service's `external-dns.kubernetes.io/hostname` annotation with every listener's hostname, turns on the API's DNS records (`LOCO_DNS_NAMESPACE` set to the release namespace, `LOCO_DNS_DOMAINS` from the required `dns.domains`), mounts the API's ServiceAccount token and grants it a Role over `DNSEndpoint` objects in the release namespace. The render fails when `gateway.service.annotations` sets the hostname annotation itself. `externalDns.enabled: true` installs the [external-dns chart](https://github.com/kubernetes-sigs/external-dns/tree/master/charts/external-dns) with the `service` and `crd` sources, the `txt` registry and `policy: sync`; the rest of `externalDns`, such as `provider`, `env` and `txtOwnerId`, passes through. It requires `dns.enabled`, and `externalDns.domainFilters` must list every `dns.domains` entry. [DNS records](../../docs/content/reference/installation.md#dns-records) describes the records and the move from another external-dns.

`gateway.service` takes the same Envoy Service settings as `loco-worker`'s `envoyProxy.service`. `gateway.tls.minVersion` and `gateway.envoyHeaders` render one ClientTrafficPolicy on the Gateway. `gateway.envoyHeaders: true` sets `headers.enableEnvoyHeaders`, so Envoy adds its `x-envoy-*` headers to responses, among them `x-envoy-upstream-service-time`, the milliseconds the upstream took. Every client then sees per-request upstream timing, which sharpens timing attacks. It is off by default; keep it off in production. Worker collectors export to the ingest hostname; the API reader and proxy migrator DSNs use the regional ClickHouse, and no cross-region replication is configured.

`gateway.proxyProtocol` makes Envoy read the client's address from the PROXY header a TCP load balancer sends, and pass it on in `X-Forwarded-For`. `mode: required` refuses a connection without the header; `optional` accepts both. Either needs `trustedCIDRs`, the addresses the load balancer connects from, and `externalTrafficPolicy: Local` on the Service. The chart's NetworkPolicy on the Envoy pods admits only the Gateway's listener port, from any address or, with a `mode`, from the `trustedCIDRs`. To scrape Envoy's metrics on port 19001, add a NetworkPolicy that admits your Prometheus. [Client addresses](../../docs/content/reference/installation.md#client-addresses) describes the load balancer's side and the order to turn both on.

The API runs database migrations during normal startup while holding a PostgreSQL migration lock. There is no migration Job or separate migration command. Its startup probe allows five minutes before liveness checks begin; adjust `api.startupProbe` for larger databases. The operator owns the Secrets the chart reads. After rotating their values, restart the corresponding Deployment so it reads the new environment.

The dashboard serves its API at `/api` on the dashboard's own origin. Its HTTPRoute removes that prefix before forwarding to the API, including observability RPCs. A mounted public runtime configuration overrides the released UI image's compiled API address, so the same published image works at arbitrary installation hostnames. `ui.docsURL` sets the documentation address the dashboard links to, `https://docs.loco.build` by default. The dashboard serves the loco.yaml JSON Schema at `/schemas/loco.v1.json`, and the chart sets the API's `LOCO_SCHEMA_URL` to that address unless `api.env` sets it. The separate `controlPlaneHostname` serves CLI and agent traffic at its root. When both hostnames are equal, use `https://HOST/api` as the CLI/agent API base address; the chart suppresses the competing root API route. Set `ui.enabled=false` for a headless installation. When `AUTH_ISSUERS` configures a dashboard client, set `api.env.WEB_URL` to the dashboard origin and register that origin's `/auth/callback` with the identity provider. Set `web.clientId` and, for a confidential client, `web.clientSecret` in the API environment Secret. The API keeps sign-in state in PostgreSQL, so a sign-in can start and finish on different API replicas.

API routes retry once when a connection fails before the upstream handles the request (`connect-failure`, `reset-before-request`, or `refused-stream`). This allows an available alternate API replica to handle the request during endpoint withdrawal. Handled HTTP errors are not retried. The policy targets only named API rules, including the dashboard’s `/api` rule; dashboard routes and streaming timeouts are outside it. The retry is bounded and can fail, even when a healthy alternate replica exists.

The dashboard and the API run `ui.replicaCount` and `api.replicaCount` replicas, 2 by default. The ingest proxy and the Gateway's Envoy proxies each scale on CPU between `minReplicas` and `maxReplicas` of `obsProxy.ingest.autoscaling` and `gateway.autoscaling`, 2 to 6 by default. The autoscalers read CPU use from the `metrics.k8s.io` API, which the loco-worker chart's metrics server provides; on a cluster without it they hold `minReplicas` and report `FailedGetResourceMetric` until set to `enabled: false`. With `enabled: false` they run `obsProxy.ingest.replicaCount` and `gateway.replicaCount`, 2 by default. The API, the dashboard, the ingest proxy, OpenBao and the Gateway's Envoy proxies each have a PodDisruptionBudget that lets one pod go at a time, whatever their replica count, and spread their pods across nodes by hostname with `whenUnsatisfiable: ScheduleAnyway`, so a one-node cluster still schedules them. ClickHouse has neither.

The observability proxy runs as the Deployment `<release>-obs-proxy-ingest`, using `obsProxy.image` and `obsProxy.imagePullPolicy` and configured under `obsProxy.ingest`, with an OTLP Service reachable from pods in the release namespace. Before it ingests, it runs the ClickHouse schema migrations as the migrator user, and it checks ingest tokens through the chart's private API Service. Setting `obsProxy.ingest.hostname` publishes `/v1/` and `GET /readyz` on that hostname through the Gateway. The readiness endpoint answers `200` after ingestion starts and ClickHouse responds, or `503` otherwise. The hostname has no default. `obsProxy.ingest.env` sets the proxy's optional settings, each described with its default in [the architecture reference](../../docs/content/reference/architecture.md): `MIGRATION_RETRY_BUDGET`, `MIGRATION_LOCK_TTL`, `MIGRATION_LOCK_RETRY_PERIOD`, `OTLP_MAX_REQUEST_BYTES`, `INGEST_JWKS_REFRESH_INTERVAL`, `INGEST_RETRY_AFTER`, `INGEST_PLACEMENT_CACHE_TTL`, `INGEST_RETENTION_CACHE_TTL`, `INGEST_PLACEMENT_REFETCH_INTERVAL`, `INGEST_CLOCK_SKEW` and `INGEST_MAX_RECORD_LATENESS`. The chart supplies `PORT`, `CONTROL_PLANE_URL`, `OTLP_HTTP_PORT`, `CLICKHOUSE_DB`, `CLICKHOUSE_INGEST_URL`, `CLICKHOUSE_MIGRATOR_URL`, `SYSTEM_INGEST_TOKEN` and `SYSTEM_RETENTION_DAYS`, the last from `platformTelemetry.retentionDays` (30), which also sets the API's `LOCO_SYSTEM_RETENTION_DAYS`; `obsProxy.ingest.env` cannot override them. The Service also exposes `obsProxy.ingest.port` (8080), where the proxy serves its health checks and `TelemetryService.Purge`; the proxy's network policy admits the API pods and, when ingest is public, the managed Gateway pods to that port. The public route exposes only `GET /readyz` on this port; telemetry purge remains private. `obsProxy.enabled: false` renders no proxy and leaves the API's `CLICKHOUSE_URL` unset, so the API answers observability requests with `Unavailable`. ClickHouse's network policy admits the proxy and the API pods on port 9000.

Validate rendering and a Kubernetes installation with:

```sh
mise run test:charts
mise run test:platform-render
mise run e2e controlplane TestControlPlane
```

The E2E suite builds the dashboard, API and proxy images, installs the CloudNativePG operator and the Envoy Gateway controller in a fresh kind cluster, and installs this chart with its own Gateway, a one-instance bundled PostgreSQL, the bundled registry in token mode, in-cluster ClickHouse, a one-node OpenBao, published ingest and two API replicas against an empty database. It checks that an API pod that restarted before the setup Job created the Transit keys logged why, the Gateway's listeners, the registry's Bearer challenge naming the API's token endpoint, startup migrations, the dashboard and runtime configuration, Config RPCs through the dashboard origin, an observability request the API refuses for an invalid token, an OTLP/HTTP log sent to the ingest hostname that lands in ClickHouse, an ingest token the API signs with the chart OpenBao's Transit key, secrets the API encrypts with the chart's OpenBao before and after an upgrade reruns its setup Job, and a raft snapshot from the snapshot CronJob restored into a reinstalled OpenBao. It then renders all three API/dashboard hostname layouts against the Gateway, measures the reduction in failed connections to a mixed healthy/closed endpoint set, checks that handled HTTP 500/503 responses execute once, and compares intact 8 KiB and 2 MiB request bodies. `--keep` keeps the cluster; `--skip-build` reuses the images on a subsequent run.

## Platform telemetry

`platformTelemetry.enabled`, true by default, makes the API export its own traces and Go runtime metrics over OTLP/HTTP, and makes the observability proxy export workload-ingestion traces, Go runtime metrics and its ingest metrics by sending cluster (see [platform telemetry](../../docs/content/operations/platform-telemetry.md#watch-the-pipeline)). These SDK exporters send directly to the configured endpoint. System-only ingestion produces no proxy spans, so storing those traces cannot create an export loop.

The chart installs two roles from the upstream OpenTelemetry collector chart:

| Chart value | Workload | Collects |
| --- | --- | --- |
| `nodeCollector` | `node-collector-agent` DaemonSet, one pod per node | API and proxy container logs, and node, pod and container usage from each kubelet |
| `clusterCollector` | `cluster-collector` StatefulSet, one active replica | Kubernetes cluster state, node capacity and conditions, events, and the gateway's traces |

The node collector, and the cluster collector for pods in the release namespace, name a pod's metrics after its `app.kubernetes.io/name` label in `service.name` (`loco-api`, `loco-obs-proxy`, `loco-ui`), and the cluster collector names the API, proxy and dashboard Deployments and the proxy's HorizontalPodAutoscaler the same way, so `component:` selects their restarts, replicas and autoscaler limits.

Both export through `platformTelemetry.exporter` with region and Kubernetes identity. `platformTelemetry.collectionInterval` controls metric collection, 60s by default, as whole seconds or minutes; Kubernetes events use a watch. Each collector also sends its own queue, failure, refusal and uptime metrics at that interval. The installer selects the API runtime mode through `api.env.APP_ENV` or the API environment Secret. Set `APP_ENV=PRODUCTION` to write structured JSON to stdout; it also enables the API's production CORS checks. The observability proxy always writes JSON to stdout. The node collector excludes ingestion failure diagnostics marked `loco.telemetry.internal=true` from forwarding to prevent collection loops; they remain visible on stdout.

`platformTelemetry.logs.enabled` defaults to true. Set it to false to stop automatic platform stdout forwarding while retaining infrastructure metrics, Kubernetes events and SDK telemetry. The node collector stays installed to scrape kubelet metrics. Authenticated OTLP log ingestion remains available.

Disabling `platformTelemetry.enabled` disables SDK telemetry and the default control-plane collectors. Each role follows that master switch unless its `enabled` value is explicitly false. `nodeCollector.enabled: false` and `clusterCollector.enabled: false` delegate their collection to another installation while retaining SDK telemetry; `clusterCollector.enabled: false` also turns gateway tracing off. Enabling a role explicitly while platform telemetry is off is refused.

The node collector runs in `loco-obs-control-plane`; change `nodeCollector.namespaceOverride` to use another namespace. That namespace permits the host log mounts, while the control-plane namespace can retain its restricted Pod Security policy. The cluster collector runs in `loco-obs-control-plane-cluster`, configured through `clusterCollector.namespaceOverride`. Images, resources, scheduling and persistent storage belong to these role values rather than the stdout collection switch.

Create both collector namespaces before installing the chart. The node collector's needs the Pod Security label `pod-security.kubernetes.io/enforce: privileged` for its host mounts; the cluster collector runs under `restricted`. `locoadm init` writes both. The namespaces belong to the operator, so disabling a role or uninstalling the release keeps the cluster collector's queued exports. Re-enabling the same role reuses its queue claims. Drain queued exports before explicitly deleting a collector namespace.

`platformTelemetry.region` is required while platform telemetry is on, and the chart refuses to render without it. It identifies the control plane’s physical region as `loco.region` on every signal. It is independent of `defaultRegion`, which selects where new services deploy. Each API and proxy pod sets `service.instance.id` to its pod UID and `loco.replica` to its pod name through `OTEL_RESOURCE_ATTRIBUTES`, which `api.env` and `obsProxy.ingest.env` then cannot set.

```yaml
platformTelemetry:
  region: us-ca-1
```

When the worker and control-plane charts share a Kubernetes cluster, each release runs its own collectors. The control-plane collectors' ClusterRoles and ClusterRoleBindings are named `loco-control-plane-node-collector` and `loco-control-plane-cluster-collector`, apart from the worker's. The control-plane collectors send the API, proxy and dashboard pods as `control-plane`, and the worker's node collector skips logs the control plane owns. Node metrics and node and cluster state are stored once per release, under both cluster IDs. Setting both control-plane roles' `enabled` values to false hands that collection to the worker, which stores the control-plane pods under the worker's cluster ID; include the control-plane namespace in the worker's `global.platformTelemetry.namespaces` when it differs from the worker release namespace.

Without `platformTelemetry.exporter.endpoint`, the API and proxy send to `<release>-obs-proxy-ingest` on `obsProxy.ingest.httpPort`, which needs `obsProxy.enabled`. The node and cluster collectors use the internal `<release>-system-ingest` Service. They authenticate with the `token` key of the Secret `<release>-system-ingest-token`. The token must be at least 32 characters. Create that Secret with the same value in the release namespace and in each enabled collector's namespace; `locoadm init` generates it for the release name `loco-control-plane`, and an install or upgrade fails when a copy is missing. The proxy receives it as `SYSTEM_INGEST_TOKEN`; the SDKs and collectors authenticate their exports with it. The proxy stores everything that token sends under the system tenant; see [platform telemetry](../../docs/content/operations/platform-telemetry.md).

The chart's gateway also traces requests, as `loco-gateway`, and sends its spans to `clusterCollector` over OTLP/gRPC. The collector adds the system token and exports them to the system ingest. The gateway removes trace headers clients send, and the API and proxy continue the gateway's trace. `gateway.tracing.samplingRate` defaults to 100 percent. A BackendTrafficPolicy on the ingest route traces 1 in 100 worker exports, and the gateway writes no access log for a successful request to `obsProxy.ingest.hostname`. The collector's NetworkPolicy admits only the managed gateway's pods, on `clusterCollector.ports.otlp`. The gateway reaches it through a Backend with the DNS name of the collector's Service, which needs `extensionApis.enableBackend: true` in Envoy Gateway's configuration; a restart of the collector leaves the gateway's listeners and connections alone. The collector exports straight to the internal ingest Service, so its exports do not pass through the gateway.

Requests never wait for tracing. The collector queues up to 16 MiB of gateway traces in memory, apart from the persistent queue that holds cluster state and events. Spans are dropped while that queue is full or the collector restarts.

Gateway tracing is on only with the built-in system ingest and `clusterCollector` enabled; without it the API and proxy start their own traces. With an external endpoint, configure gateway tracing separately against an OTLP/gRPC collector; `platformTelemetry.exporter.endpoint` configures OTLP/HTTP SDK exporters.

With an endpoint, the API, proxy, node collector and cluster collector send only there, with `platformTelemetry.exporter.headers` on every request, and the chart needs no token Secret:

```yaml
platformTelemetry:
  enabled: true
  region: us-ca-1
  exporter:
    endpoint: https://otel.example.com
    headers:
      Authorization: Bearer EXAMPLE_TOKEN
```

The chart sets `OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_EXPORTER_OTLP_HEADERS` for the API. `api.env` cannot set them, nor their per-signal forms such as `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`, which would send that signal elsewhere.

## Bundled PostgreSQL

`postgres.enabled: true` runs the API database on a [CloudNativePG](https://cloudnative-pg.io) `Cluster` named `<release>-postgres` in the release namespace. It needs the CloudNativePG operator and its CRDs first; `locoadm install` installs them, and `postgres.operatorNamespace` (`cnpg-system`) names the namespace it runs in. The cluster runs `postgres.instances` instances (2), one primary and streaming replicas, each on its own PersistentVolumeClaim of `postgres.storage.size` (10Gi) in `postgres.storage.storageClass`, the cluster default when empty. The StorageClass needs `ReadWriteOnce` volumes. `postgres.resources` sets each instance's requests and limits. The image is `postgres.image`, a CloudNativePG `minimal` image.

CloudNativePG updates one instance at a time, replicas first, then promotes an updated replica and updates the former primary. Connections drop for a few seconds during the promotion. With `postgres.instances: 1` the database is down while its only instance restarts.

The bundled PostgreSQL has no backups yet: losing its volumes loses the database. Back it up yourself, for example with `pg_dump` against `<release>-postgres-rw`, until the chart supports backups to object storage.

CloudNativePG initializes the database `loco`, owned by the role `loco`, and writes its connection details to the Secret `<release>-postgres-app`. The API reads `DATABASE_URL` from that Secret's `uri` key, which points at the read-write Service `<release>-postgres-rw` on port 5432, and runs its migrations on startup as the database owner. `api.env.DATABASE_URL` is refused while `postgres.enabled` is true; a `DATABASE_URL` in the API environment Secret is overridden. The API pods wait in `CreateContainerConfigError` until the cluster's first instance has initialized and the Secret exists.

`postgres.pooler.enabled` defaults to `true`. A CloudNativePG `Pooler` named `<release>-postgres-pooler` runs `postgres.pooler.instances` PgBouncer replicas (2), each limited to `postgres.pooler.maxConnections` PostgreSQL backends per database (5). The API's ordinary queries use this transaction pool through `DATABASE_POOL_ADDRESS`; migrations and notification listeners connect directly. Thus the default poolers use at most 10 query backends across both replicas, plus direct listeners, migrations and operator connections. Protocol prepared statements remain enabled. The API configures its role's `statement_timeout` default only in the API database, and pooled connections omit that startup parameter because PgBouncer 1.26.1 has an [upstream tracking bug](https://github.com/pgbouncer/pgbouncer/issues/1634). It sets a `transaction_timeout` default of one minute the same way. All API replicas must use the same statement timeout. Recycle the pooler's server connections after changing `DATABASE_STATEMENT_TIMEOUT`; the API refuses a backend with an outdated timeout. Direct migrations explicitly disable both timeouts. The Pooler Service uses client IP affinity so a query cancellation reaches the PgBouncer instance holding its connection. Pods prefer different nodes. `postgres.pooler.image` pins PgBouncer; `postgres.pooler.resources` sets each pod's resources. Setting `postgres.pooler.enabled: false` sends ordinary queries directly again.

The `Cluster` carries `helm.sh/resource-policy: keep`: setting `postgres.enabled: false` or uninstalling the release leaves the cluster, its volumes and its Secrets in place. Delete the `Cluster` yourself to remove the data.

`postgres.databases` adds databases for other services on the same cluster. Each entry has a `name`, an `owner` login role, `createRole: true` to grant that role `CREATEROLE`, and `passwordSecret`, an existing `kubernetes.io/basic-auth` Secret in the release namespace whose `username` is the owner and whose `password` CloudNativePG sets on the role. The chart adds the role to the cluster's managed roles, never as a superuser, and a CloudNativePG `Database` named `<release>-postgres-<name, underscores as dashes>`. CloudNativePG keeps a database when its entry is removed. The owning service connects to `<release>-postgres-rw.<release namespace>:5432` with the role and password from its Secret:

```yaml
postgres:
  enabled: true
  databases:
    - name: cp_auth
      owner: cp_auth
      createRole: true
      passwordSecret: cp-auth-db
  clients:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: sign-in
```

The cluster's NetworkPolicy admits the API pods, the pooler pods, the cluster's own instances and the operator namespace on port 5432, and the operator namespace on port 8000, the instance status port. The pooler admits the API and operator namespace on port 5432. `postgres.clients` adds NetworkPolicy peers admitted directly to PostgreSQL on port 5432, such as the namespaces of the services that own `postgres.databases`.

## Bundled registry

`registry.enabled: true` runs [zot](https://zotregistry.dev), an OCI registry, for build images as the Deployment `<release>-registry`, and serves it at `registry.hostname` through the chart's Gateway, on a listener of its own like an entry in `gateway.extraListeners`, with HTTPS from a Certificate of its own, `<release>-<registry.hostname>`. It needs the API's token mode, `api.registry.auth: token`; the chart refuses static mode with the bundled registry. In token mode the registry holds no passwords: it answers clients with a Bearer challenge naming the API's `/registry/token` endpoint on `controlPlaneHostname` and the service `api.registry.service`, which defaults to `registry.hostname`, and verifies the tokens the API signs with the public key the API serves at `/.well-known/loco-registry-key.pem`. An init container fetches that key from the API's private Service before the registry starts, retrying until the API serves it. The chart also sets the API's `LOCO_REGISTRY_HOST` to `registry.hostname` and `LOCO_REGISTRY_URL`, the address the image sweeper uses, to `<scheme>://<registry.hostname>`. The realm and that URL use `https` when the Gateway serves TLS, from cert-manager or `gateway.tlsSecretName`, and `http` otherwise. With `gateway.create: false` the chart cannot see the existing Gateway's TLS, so the scheme still follows `gateway.tlsSecretName` and `certManager.enabled`; set them to match that Gateway.

Images live on a PersistentVolumeClaim `<release>-registry` of `registry.storage.volume.size` (50Gi) in `registry.storage.volume.storageClass` by default, kept when the registry is disabled or the release uninstalled. `registry.storage.type: s3` stores them in an S3-compatible bucket instead:

```yaml
registry:
  enabled: true
  hostname: registry.example.com
  storage:
    type: s3
    s3:
      endpoint: https://s3.example.com
      bucket: loco-images
      existingSecret:
        name: registry-s3
api:
  registry:
    auth: token
```

`registry.storage.s3.endpoint` is empty for AWS S3, in `registry.storage.s3.region`; any other endpoint is addressed by path. Images go under `registry.storage.s3.rootDirectory` (`/registry`) in `registry.storage.s3.bucket`, and the Secret `registry.storage.s3.existingSecret.name` holds the access key ID and secret access key under `accessKeyIdKey` (`access-key-id`) and `secretAccessKeyKey` (`secret-access-key`). Either way the registry runs one replica: zot keeps its metadata on local disk. In S3 mode that disk is an emptyDir, and zot rebuilds the metadata by scanning the bucket when it restarts. Every six hours it deletes blobs no image has referenced for an hour.

Worker clusters set the `loco-worker` value `registry.auth: token`, as for any token-mode registry. The registry's NetworkPolicy admits only the Gateway's Envoy pods, and the API's admits the registry for the key fetch.

Raising `api.registry.transitKeyVersion` restarts the registry, which fetches the key again. If the registry restarted before every API replica served the new version, restart it again after the API rollout: `kubectl rollout restart deployment/<release>-registry -n <namespace>`.

