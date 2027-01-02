# loco-worker

`loco-worker` installs everything Loco runs on a worker cluster: the agent, the Placement and build controllers, Envoy Gateway with the application Gateway, and the OpenTelemetry collectors. It also installs the Placement CRD and, when `cluster.role` is `builds` or `all`, the Build CRD: Helm upgrades them with the release and keeps them on uninstall, and `crds.enabled: false` leaves them out. Install the chart into `loco-system` after cert-manager and the Gateway API and Envoy Gateway CRDs, which `mise run crds:apply` applies. Create `loco-system` first with the Pod Security labels in `manifests/namespaces/loco-system.yaml`; the chart creates `loco-obs`, `loco-obs-node` and, when `cluster.role` is `builds` or `all`, `loco-builds`. Provide the agent, controller and builder image tags, the control plane URL, `global.region`, `global.exporter.endpoint` and, for the first start, a join token from `locoadm cluster create`.

The agent reads `agent.joinToken.existingSecret` (key `agent.joinToken.secretKey`) through an optional volume at `LOCO_JOIN_TOKEN_FILE`. It waits with backoff for the file and rereads it until enrollment succeeds, so creating or renewing the Secret requires no restart. Keep credentials in standalone Secrets. `agent.controlPlaneAddress` is a `host:port` the agent connects to for an HTTPS `env.CONTROL_PLANE_URL`, such as the Service of the control plane's gateway on the same cluster; TLS verifies the hostname of the URL. After enrollment the agent uses its persisted identity even if the token Secret is removed.

The agent answers its readiness probe on port `agent.probePort` (8081): `/readyz` succeeds once the agent has started its Kubernetes watches. The probe does not ask the control plane, so an API outage or a cluster still waiting for its join token blocks no rollout. With `global.platformTelemetry.enabled`, true by default, the agent sends its own metrics, as `loco-agent`, to the cluster collector's platform pipeline: sync stream state and reconnect attempts, apply successes and failures, outbound buffer and build queue depth, and failed inventory and capacity reads. A cluster whose agent, collector or network is down sends none of these, or sends them late; the cluster list's last heartbeat and Not reporting state show it live.

## Resources

The Go runtime sets `GOMAXPROCS` from the container CPU limit, rounding a limit below 2 up to 2. The agent, both controllers, the builder's fetch and push steps and the OpenTelemetry collectors have a CPU limit of at least 2; Envoy, Envoy Gateway and the metrics server have none. The agent, the controllers and the builder set no Go memory limit. Envoy Gateway gets `GOMEMLIMIT` equal to its memory limit, the collector chart sets 80% of each collector's, and the metrics server has none. Each build's BuildKit step requests 1 CPU and 1Gi and may use 4 CPUs and 4Gi. Its fetch step may use 1Gi of memory, because source and cache files that wait for a slow disk count toward the limit.

## Application rollouts

`controller.minReadySeconds` requires a new replica to stay ready before it replaces an old one. `controller.drainSeconds` is the positive whole-second delay before Kubernetes signals a retiring service container to stop, defaulting to 5. The chart supplies it as `LOCO_DRAIN_SECONDS`; a Placement controller run outside the chart must set that variable too. Kubernetes runs the delay as a native preStop sleep, so application images need no shell or sleep command.

The delay lets routing remove the retiring endpoint while the process accepts traffic. Increase it when endpoint withdrawal takes longer in the cluster; it does not guarantee convergence while the control plane or routing is stalled. The Pod's total termination grace is the drain delay plus Kubernetes' default 30-second process shutdown budget. Workers without ports stop without the delay. Services and jobs with a volume also stop without it and get 120 seconds to write their data out. Changing the drain setting rolls serving Pod templates, and each Pod gets the hook when it is replaced.

`controller.healthyAfterSeconds`, 300 by default, is how long every replica of a rollout must run without a restart before the rollout counts as healthy. The chart supplies it as `LOCO_HEALTHY_AFTER_SECONDS`.

## Controller metrics and traces

Each controller serves the controller-runtime Prometheus metrics at `/metrics` on port 8080. They include reconcile time (`controller_runtime_reconcile_time_seconds`), work queue depth and wait (`workqueue_depth`, `workqueue_queue_duration_seconds`) and Kubernetes API client latency and rate-limiter wait (`rest_client_request_duration_seconds`, `rest_client_rate_limiter_duration_seconds`). The release namespace denies ingress, so read them with `kubectl port-forward deploy/loco-controller 8080 -n loco-system`. Adding `--metrics-bind-address=0` to `controller.args` or `builds.controller.args` turns the endpoint off.

Setting `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` in `controller.env` or `builds.controller.env` exports that controller's traces over OTLP/HTTP, as `loco-controller` or `loco-build-controller`; the SDK reads the other `OTEL_*` variables too. Each Placement reconcile is a `placement.reconcile` span with a child span per step and a client span per Kubernetes API call; each Build reconcile is a `build.reconcile` span. When the API request that created the deployment or build was traced, the agent records its trace context in the object's `loco.io/traceparent` annotation and each reconcile span links to that request's span. Without either variable the controllers export no traces.

```yaml
controller:
  env:
    - name: OTEL_EXPORTER_OTLP_ENDPOINT
      value: http://collector.example.com:4318
```

## Resource metrics

The chart installs metrics-server for application autoscaling; set `metrics-server.enabled: false` when the cluster already serves `metrics.k8s.io`.

If kubelet serving certificates are not signed by the cluster CA, configure CA-signed certificates or explicitly set `metrics-server.args: ["--kubelet-insecure-tls"]` to disable kubelet certificate verification.
An unavailable metrics APIService can block API discovery and namespace deletion, so restore metrics-server readiness before tearing down workspaces.

## Replicas and disruption budgets

The Placement and build controllers run `controller.replicas` and `builds.controller.replicas` replicas, 2 by default. The chart passes `--leader-elect` to both, whatever `controller.args` and `builds.controller.args` hold, so one replica reconciles while the others wait for its lease. Envoy Gateway and metrics-server run 2 replicas. The Gateway's Envoy proxies scale on CPU between `envoyProxy.autoscaling.minReplicas` and `maxReplicas`, 2 to 6 by default, or run `envoyProxy.replicas` with `envoyProxy.autoscaling.enabled: false`. The gateway collector, `workload-collector`, runs a fixed `workloadCollector.replicaCount` of 2 with no autoscaler, because each replica queues exports on its own volume and a removed replica strands its queue; raise `workloadCollector.resources` to give it more capacity, and `global.exporter.queue.num_consumers` to drain a backlog behind a slow endpoint. The agent runs one replica, the schema's maximum: every agent replica uses the cluster's one identity. The two controllers, Envoy Gateway, metrics-server, the Gateway's Envoy proxies and `workload-collector` each have a PodDisruptionBudget that lets one pod go at a time, whatever their replica count, and spread their pods across nodes by hostname with `whenUnsatisfiable: ScheduleAnyway`, so a one-node cluster still schedules them. The agent and the cluster collector, `cluster-collector`, have neither.

## Gateway certificates

Envoy Gateway uses `GatewayNamespace` deployment mode so each proxy runs beside its Gateway. Application ingress policies require that placement. Envoy sends its metrics to the workload collector through a `Backend` that names the collector Service by DNS. When reusing a controller, keep `config.envoyGateway.provider.kubernetes.deploy.type: GatewayNamespace` and `config.envoyGateway.extensionApis.enableBackend: true`; the chart's bundled controller sets both.

The Gateway serves applications over HTTPS only. On port 80 it answers every hostname under an app domain with a 308 redirect to the same host and path over HTTPS, so applications receive no plain HTTP requests from visitors.

With an HTTPS `env.CONTROL_PLANE_URL`, the gateway serves a Loco error page for unmatched application hostnames through the control-plane API. Envoy validates the API's TLS certificate against system trust roots. The chart creates a `<release>-fallback` namespace for the route and its external backend. HTTP control-plane URLs do not enable the fallback.

The Gateway terminates TLS with a Secret in the Helm release's namespace. By default the chart creates a Let's Encrypt ACME ClusterIssuer and one wildcard Certificate per app domain in `global.domain.apps`: `<release>-<domain>` covers `*.<domain>` and writes the Secret `<release>-<domain>-tls`, which that domain's HTTPS listener serves. Each listener's certificate covers only its own domain, so Envoy Gateway negotiates HTTP/2 on every app listener. Each entry in `certManager.additionalDNSNames` joins the Certificate of the longest app domain it falls under, and rendering fails for an entry under none.

Upgrading from chart 0.4.7 or earlier replaces the shared Certificate `<release>-cert`. Each app listener serves no HTTPS until cert-manager issues its domain's Certificate, about as long as one ACME order takes. cert-manager leaves the old Secret `<release>-tls` in place; nothing reads it, and `kubectl -n <release namespace> delete secret <release>-tls` removes it. This mode needs `certManager.issuer.email` and `certManager.issuer.solvers`, cert-manager's own `solvers` list, and rendering fails without them. The chart renders the list verbatim and creates no credentials. Create any Secret a solver references in the `cert-manager` namespace yourself.

The Certificates cover wildcard names, which ACME issues only through DNS-01, so use a DNS-01 solver for your DNS provider, for example Cloudflare, Route53, Cloud DNS, Azure DNS, DigitalOcean or a webhook solver. This one reads a Cloudflare API token from the Secret `cloudflare-api-token`:

```yaml
certManager:
  issuer:
    email: ops@example.com
    solvers:
      - dns01:
          cloudflare:
            apiTokenSecretRef:
              name: cloudflare-api-token
              key: api-token
```

```sh
kubectl -n cert-manager create secret generic cloudflare-api-token --from-literal=api-token="$TOKEN"
```

For a local installation, issue a self-signed certificate without ACME:

```yaml
certManager:
  issuer:
    name: loco-local
    type: selfSigned
```

Self-signed certificates require clients to trust the certificate explicitly. They do not provide public browser trust.

To use an issuer managed outside this release, create the Certificates with that issuer's name and kind. An `Issuer` must exist in the release's namespace; a `ClusterIssuer` is cluster scoped.

```yaml
certManager:
  issuer:
    create: false
    name: organization-ca
    kind: ClusterIssuer
```

To use an existing TLS Secret, set its name. This skips the chart's Certificates and ClusterIssuer. The supplied Secret must exist in the release's namespace and cover every configured Gateway hostname. Every HTTPS listener serves it, so with more than one app domain the listeners' certificates overlap and Envoy Gateway serves them HTTP/1.1 only. `objectStore.existingTLSSecret` does the same for the bucket listeners: its certificate must cover `s3.<global.region>.<domain>` and `*.s3.<global.region>.<domain>` of every app domain, or `objectStore.hostname` when it is set, and those listeners then serve HTTP/1.1 only.

`objectStore.hostname` serves every bucket of the worker at that one name, path-style, on one listener with one Certificate, in place of the `s3.<global.region>.<domain>` names. [One hostname for buckets](../../docs/content/reference/installation.md#one-hostname-for-buckets) covers its certificate, DNS, S3 clients and Cloudflare.

```yaml
certManager:
  existingTLSSecret: gateway-tls
```

`envoyProxy.http3: true` serves HTTP/3 on the app listeners through a ClientTrafficPolicy, and Envoy Gateway then adds UDP 443 to the Envoy Service next to TCP 443. It is off by default: a cloud load balancer that keys its configuration by port alone rejects TCP and UDP on the same port, and then never syncs node changes. `envoyProxy.tls.minVersion` renders the same ClientTrafficPolicy without HTTP/3. `envoyProxy.envoyHeaders: true` sets `headers.enableEnvoyHeaders` on that policy, so Envoy adds its `x-envoy-*` headers to responses, among them `x-envoy-upstream-service-time`, the milliseconds the upstream took. Every client then sees per-request upstream timing, which sharpens timing attacks. It is off by default; keep it off in production.

`envoyProxy.proxyProtocol` makes Envoy read the client's address from the PROXY header a TCP load balancer sends, and pass it on in `X-Forwarded-For`. `mode: required` refuses a connection without the header; `optional` accepts both. Either needs `externalTrafficPolicy: Local` on the Service and `trustedCIDRs`, the addresses the load balancer connects from: a NetworkPolicy `allow-gateway-proxy-ingress` admits only those to the Gateway's listeners. It cannot be combined with `envoyProxy.http3`: Envoy refuses a UDP listener that reads the PROXY protocol. [Client addresses](../../docs/content/reference/installation.md#client-addresses) describes the load balancer's side and the order to turn both on.

The Gateway's Envoy Service uses Envoy Gateway's defaults unless `envoyProxy.service` supplies native [EnvoyService settings](https://gateway.envoyproxy.io/docs/api/extension_types/#kubernetesservicespec). For a kind installation with host port mappings, expose HTTPS on a fixed NodePort:

```yaml
envoyProxy:
  service:
    type: NodePort
    externalTrafficPolicy: Cluster
    patch:
      type: StrategicMerge
      value:
        spec:
          ports:
            - port: 443
              nodePort: 30443
```

Envoy Gateway creates and reconciles this Service. `externalTrafficPolicy: Cluster` allows a kind host mapping to reach the proxy even when the proxy pod runs on another node. Map the kind node's port `30443` to host port 443. The patch merges the HTTPS listener's generated Service port and preserves its generated target port.

## Environment Secrets

The agent creates environment namespaces using `LOCO_WORKSPACE_NAMESPACE_PREFIX` and applies Placements there. It stages each placement's env Secret as `env-<placement ID>` in the agent namespace. The controller copies the staged values into the environment namespace as `resource-<resource ID>-env-r<revision>`, owned by the Placement. The agent removes staging values after Placement deletion or when inventory pruning finds no Placement referencing them.

The controller retains copied revisions referenced by a Deployment, ReplicaSet, Pod or unfinished Job, then prunes them. The agent deletes Placements with foreground propagation and UID/resourceVersion preconditions, and reports deletion after the Placement and its staged Secret are gone.

## Registry credentials

`registry.auth` selects how the worker cluster authenticates to the image registry, and must match the API's `LOCO_REGISTRY_AUTH`. The chart passes it to the agent and both controllers as `LOCO_REGISTRY_AUTH`.

With `static`, the default, the operator creates `kubernetes.io/dockerconfigjson` Secrets in the release namespace and names them in `registry.pullSecretName` and `builds.pushSecretName`. The Placement controller copies the pull Secret into each environment namespace as `loco-registry-pull` and attaches it to every workload ServiceAccount. The build controller copies both Secrets into the builds namespace as `registry-pull` and `registry-push`, mounts the pull Secret in the build's `fetch` step and the push Secret in its `push` step, and fails every build when `builds.pushSecretName` is empty. The chart lets the build controller `get` only the Secrets these two values name in the release namespace.

```yaml
registry:
  pullSecretName: loco-registry
builds:
  pushSecretName: loco-registry-push
```

With `token`, the cluster holds no shared registry Secret and the chart fails when `registry.pullSecretName` or `builds.pushSecretName` is set. The agent writes `loco-registry-pull-<workspace id>` in the release namespace before it applies a workspace's first Placement, and the Placement controller copies it into each environment namespace as `loco-registry-pull`. Until the copy source exists, the Placement stays `Deploying` with the message `Waiting for the agent to write the registry pull secret...`. For each build the agent writes `build-<build id>-registry` in the builds namespace, and the build controller mounts it in both the `fetch` and `push` steps.

```yaml
registry:
  auth: token
```

## Volumes

`volumes.storageClassName` names the StorageClass that holds customers' volumes. Empty, the default, runs none, and the API refuses a volume in the region. Each volume is one `ReadWriteOncePod` PersistentVolumeClaim in its environment's namespace.

```yaml
volumes:
  storageClassName: loco-volumes
```

The class needs:

| Field | Value | Otherwise |
| --- | --- | --- |
| `reclaimPolicy` | `Delete` | The controller creates no disk, and each new volume reports the class as a problem. With `Retain`, a deleted volume would keep its disk. |
| `allowVolumeExpansion` | `true` | A volume cannot grow: it keeps its size and reports a problem. |
| `volumeBindingMode` | `WaitForFirstConsumer` | With `Immediate`, a disk can land on a node that has no room for its service. |

A cloud's default class can have `reclaimPolicy: Retain`. Create a second class for volumes there, as a class's reclaim policy cannot change.

The agent reports the largest disk that fits on one node, from the `CSIStorageCapacity` objects of the class, and the API refuses a volume above it. A driver publishes them when its CSIDriver sets `storageCapacity: true`. Without them the API does not check the size, and a volume that does not fit reports that no node has room. [Thin volumes with OpenEBS LVM](#thin-volumes-with-openebs-lvm) are counted from the size of each node's pool.

While a replica mounts a volume, the node collector stores two series for it, `k8s.volume.capacity` and `k8s.volume.available`, under the volume's resource ID. It drops the same metrics of every other disk a pod has.

Each volume attaches to the node of its service, so a cloud's limit on attached disks per node also limits services with volumes per node.

### Volume backups

`volumes.backups` backs up every volume that has files once a day to an S3 bucket and keeps one backup for each of the last 7 days. Whoever may change a volume can also ask for a backup at any time, and Loco keeps the last 7 of those too. Use a bucket outside the cluster, so the backups survive it. Turn on the bucket's versioning, with a rule that removes old versions after some days, to get back objects that were deleted or overwritten. An empty `endpoint`, the default, makes no backups. A new volume can start with one of these backups, and the backups of a volume are deleted with it.

```yaml
volumes:
  storageClassName: loco-volumes
  backups:
    endpoint: https://s3.us-east-1.amazonaws.com
    bucket: example-volume-backups
    region: us-east-1
    secretName: volume-backups
    snapshotClassName: loco-volumes
```

Create the Secret in the release's namespace first:

```sh
kubectl create secret generic volume-backups --namespace loco-system \
  --from-literal=accessKey=... --from-literal=secretKey=... \
  --from-literal=encryptionKey="$(openssl rand -hex 32)"
```

**Keep `encryptionKey` somewhere safe outside the cluster.** Each volume's backups are encrypted with a password made from it. Without it nobody can read any backup, and changing it has the same effect: the existing backups cannot be read, and new ones of the same volumes fail. Loco makes no backup while the Secret lacks it.

The cluster needs:

| Need | Why |
| --- | --- |
| The [external-snapshotter](https://github.com/kubernetes-csi/external-snapshotter) CRDs and snapshot controller | The backup is made from a `VolumeSnapshot`, so the service keeps running. |
| A `VolumeSnapshotClass` of the volumes' driver with `deletionPolicy: Delete` | With `Retain`, every daily snapshot would stay on the disks. |
| A driver that makes a volume from a snapshot | OpenEBS LVM does it for thin volumes only (`thinProvision: "yes"`), and refuses a `StorageClass` that sets `thinPoolName`. |
| Free space in the storage pool | The temporary disk shares the original's blocks. While a backup runs, every block the app overwrites takes new space. Where the driver publishes its free space (`CSIStorageCapacity`, as OpenEBS LVM does), Loco starts a backup only while the node has the volume's size free. With any other driver, keep as much free space as apps write during a backup. OpenEBS LVM makes its storage pool too small by itself: see [thin volumes with OpenEBS LVM](#thin-volumes-with-openebs-lvm). |
| User namespaces | The backup's pod reads the files as root of its own user namespace, like every app's pod. |

#### Thin volumes with OpenEBS LVM

Thin volumes take space from a thin pool on their node as files are written. OpenEBS LVM makes a missing pool as large as the first volume on the node and never grows it, so a few volumes can fill it while the disk has room. Make the pool yourself on every node before the first volume, and give it almost all of the volume group. For a volume group called `data` the pool is called `data_thinpool`:

```sh
lvcreate --type thin-pool -L 500G -n data_thinpool data
lvchange --errorwhenfull y data/data_thinpool
lvcreate --thin -V 4M -n thinpool-placeholder data/data_thinpool
```

The 4 MiB volume keeps the pool: OpenEBS LVM deletes a pool with the last volume in it. With `--errorwhenfull y`, a write to a full pool fails at once; by default it first waits.

**Watch how full each pool is.** When a pool is full, writes fail on every volume in it, whatever room each volume has left. `lvs data/data_thinpool` shows the use under `Data%`, and `lvextend -L +100G data/data_thinpool` grows the pool.

Loco needs OpenEBS LVM 1.8.0 or later for thin volumes: earlier versions do not report their pools, and Loco then finds no room for any volume. It uses the pool `<volume group>_thinpool`, the only one that OpenEBS LVM up to 1.10.1 makes thin volumes in, whatever `thinPoolName` says.

Loco counts every volume with its full size and refuses a volume, or growth of one, that the pools have no room for. On each node, the room for volumes is the smaller of two numbers:

- the free space of the pool
- the size of the pool, less the reserve, less the full size of every thin disk in the pool, those of other software included

`volumes.reservePercent`, 15 by default, is the reserve: the share of each pool that volumes are never promised. The temporary disks of backups and the pool's own records use it. A new volume has to fit on the node with the most room, and all volumes that wait for a disk or for growth have to fit in the room of all nodes together. A node that is cordoned, not ready or tainted has no room for a new one.

A volume grows on the node it is on. The API accepts a size that the node with the most room could grow to. The Placement controller then checks the pool of the volume's own node. Without room there, the disk keeps its size and its data, the volume's status says that its node has no room, and the controller tries again every minute.

Each node's pool, its size, what it promised, what it uses, its reserve and its room are in `volume_pools` of `ClusterAdminService.ListClusters`. A node whose volume group has no pool is listed with size 0 and no room, and the agent logs its name once. When no node has a volume group of the class, `volumes_share_pools` is set, `volume_pools` is empty, and the agent logs that once. In both cases a region without any pool refuses every volume.

Four things can still promise more than a pool holds:

- **Several nodes.** Kubernetes picks the node of a new volume by the free space OpenEBS LVM publishes, which is what the pool and the volume group have free, and not by what the pool has promised. It can pick a node that has promised its whole pool while another has room. A region with one node is exact.
- **Several volumes that wait.** Their sizes have to fit in the unpromised space of all nodes together, and two of them can still need the same node. Loco can accept several that do not all fit.
- **Growth beside a new volume.** A new volume counts for growth only once Kubernetes has picked its node. Growth granted before that can promise the same space.
- **Disks of other software.** Loco counts them and does not refuse them.

Every volume in such a pool works until the pool itself is full. Then writes fail on all of them. `volume_pools` shows the node: what it promised is more than its size less its reserve. Extend its pool with `lvextend` before the files fill it. The alert [`VolumePoolOverpromised`](https://github.com/team-loco/loco/blob/main/docs/content/operations/alerts.md#volumepooloverpromised) fires when that happens, and [`VolumePoolNearFull`](https://github.com/team-loco/loco/blob/main/docs/content/operations/alerts.md#volumepoolnearfull) when files reach `volumePoolPercent` of the pool.

A backup is a Job in the namespace `loco-volume-copies`, never in a customer's. The chart makes that namespace with the `baseline` Pod Security level, as the backup's container reads files of any user with the `DAC_OVERRIDE` capability. The node mounts the temporary disk writable, as ext4 and XFS replay their journal first, and the container sees it read-only. A disk made from an XFS snapshot has the original's filesystem UUID, and the same node mounts both only after the driver gives the new disk another UUID, as OpenEBS LVM does, or mounts it with `nouuid`.

An Argo CD project that restricts its destinations has to allow `loco-volume-copies` beside the release's namespace.

The backup's pod gets the two storage keys and the password of its own volume's backups. `encryptionKey` stays in the release's namespace.

`volumes.backups.maxConcurrent` limits the backups that run at once, and a node runs one at a time. Restores and the deletion of a volume's backups take places too. A restore goes before every daily backup, and a daily backup before every one that someone asked for. Among backups of one kind, the one that is due longest goes first. A backup that has waited 12 hours says so on its volume and keeps its turn. An upload has a time limit of one hour plus the time its disk's size takes at 10 MiB a second, 12 hours at most.

A failed daily backup is tried again after an hour. One that reached its time limit, or whose snapshot or temporary disk failed, waits for the volume's next daily time. A failed backup that someone asked for is not tried again. One that found no place within 24 hours of the request fails too, which happens when the daily backups fill `maxConcurrent` all day.

Once the volume lists the new backup and the temporary disk is gone, a second Job removes the older backups that Loco does not keep. It has an hour, and its failure changes nothing for the volume.

#### Restores

A restore fills a new disk in `loco-volume-copies`, in a Job that gets the storage keys and the password of the volume the backup was made from. Its container adds the capabilities `DAC_OVERRIDE`, `CHOWN`, `FOWNER`, `FSETID` and `SETFCAP`, all within the `baseline` level, to write files of any user with their owners and modes. Once every file is there, the controller moves the disk: it sets the `PersistentVolume` to `Retain`, deletes the Job's claim, creates the volume's claim in the customer's namespace and sets the policy back to `Delete`. A service or job that uses the volume starts after that.

The time limit of a restore is the same as of an upload. A restore that failed is tried again after an hour. A backup that a restore reads is not removed: the removal of old backups, and the deletion of a deleted volume's backups, wait until the restore has ended.

A backup whose files do not fit on the new disk, or that no longer exists, is not tried again within the day: the volume says to restore it to another one.

The Job runs on a node with the operating system and architecture of the region's apps, and asks for the CPU and memory in `volumes.backups.resources`. Where a disk stays on one node, such as with OpenEBS LVM, the Job's node is the volume's node for good. A service that needs more CPU or memory than that node has free waits for room there.

Restores and daily backups share `maxConcurrent`. At the default of 10, filling 1,000 volumes that take 10 minutes each needs about 17 hours, and no daily backup starts meanwhile. Raise the value before you restore a whole region.

A cluster that is set up again after it lost everything makes no empty disk for a volume that had one. The volume reports that its disk is gone, and its services do not start. Restore its last backup to a new volume and attach that one.

The same goes for a volume whose Placement or namespace is deleted by hand. Its backups stay in the bucket, and Loco still lists them. It makes no new ones, so none of them is pushed out.

#### Deletion

When a volume is deleted for good in Loco, a Job deletes its backups, and the volume's Placement stays until that has succeeded. It is tried again every hour. A few small files of the empty repository stay under `<environment ID>/<volume ID>/`.

The deletion fails for good when `encryptionKey` was changed or the bucket is gone. The volume's Placement and its namespace then stay in the cluster. Put the old key or the bucket back, and the next try succeeds. When the backups are lost anyway, run `kubectl edit placements.infra.loco.io <name> --namespace <namespace>` and delete the line `loco.io/volume-backups` from `finalizers`.

Loco cannot delete backups in these cases. Delete everything under `<environment ID>/<volume ID>/` in the bucket by hand:

- The volume was deleted while its cluster was gone for good.
- The volume's Placement or namespace was deleted by hand, and the volume was then deleted in Loco within a day.
- The volume was deleted while `endpoint` was empty. Turning backups off also lets go of the volumes that wait for the deletion of their backups.
- The volume was set up again in a rebuilt cluster, and was deleted there within a day.

A volume has at most one requested backup that waits or runs. Loco does not limit the backups of one organization. One with many volumes can hold all places for a while, and the other volumes wait for their turn.

restic keeps its list of the stored files on the node, up to 5 GiB. The node stops a backup that needs more, and its volume says "the backup stopped before it was finished".

The volume's status has a reason without your storage's details. The controller's log has them in these lines:

| Log line | Meaning |
| --- | --- |
| `a volume's backup failed` | No backup was made. |
| `a volume's old backups could not be removed` | The new backup is good, and the next one tries again. `copies` is how many old ones are in the bucket. When it grows day after day, the bucket grows too, and `detail` says what to fix. |
| `a restored disk cannot be handed to its volume` | The files are there, but the cluster has not given the disk to the volume's claim within its time. Look at the events of the claim and of the `PersistentVolume` that `disk` names. Loco keeps trying. |
| `the backups of a deleted volume could not be deleted` | The volume is gone for its owner, and its Placement waits for the next try an hour later. `detail` says what to fix. |
| `the backups of a deleted volume stay in the backup storage` | `reason` says why. With `backups are off`, delete everything under `<environment>/<resource>/` of the line in the bucket by hand. With `the control plane did not delete the volume`, its Placement or namespace was deleted in the cluster: keep the backups while Loco still lists the volume. |
| `what a volume's backup left behind cannot be removed` | The listed objects are still there 30 minutes after the backup. Until they are gone the disk cannot grow and its node makes no other backup. Loco keeps trying. |

A volume whose very first backup is killed at the wrong moment can be left with half a repository. Every backup then fails with "the backup stopped before it was finished", and the log line's `detail` has `repository already contains keys`. Look at `<environment ID>/<volume ID>/` in the bucket. Only when `snapshots/` under it is empty or missing, delete everything under that path, and the next backup starts over. When `snapshots/` has objects, delete nothing: they are backups.

Emptying `endpoint` stops the backups and cleans up the running ones. The backups in the bucket stay. The controller keeps its access to `VolumeSnapshot` objects while `endpoint` is empty, as it may still have a backup to clean up.

## OpenTelemetry collectors

The OpenTelemetry collectors export over OTLP/HTTP to `global.exporter.endpoint`, with persistent local queues while the endpoint is unavailable.

| Chart value | Workload | Collects |
| --- | --- | --- |
| `workloadCollector` | `workload-collector` StatefulSet | Traces from applications; traces, metrics and access logs from Envoy |
| `nodeCollector` | `node-collector-agent` DaemonSet | Container logs, except from `kube-system`, `flux-system` and `cert-manager`, and kubelet metrics |
| `clusterCollector` | `cluster-collector` StatefulSet | Kubernetes cluster metrics and events |

The role values replace `otel-col-daemon`, `otel-col-cluster` and `otel-col-deploy`; their workload and Service names change with them. Update operator values and any explicit OTLP Service addresses before upgrading. Drain the old collectors' queues while ingestion is healthy, and retain their queue claims and host directories until queued exports are delivered. Preserve file checkpoint directories during the rename to avoid replaying logs. The chart does not translate the old value names or move queued data between renamed workloads.

```yaml
global:
  region: us-ca-1
  exporter:
    endpoint: https://ingest.region.example.com
    headers: {}
    ingestToken:
      enabled: true
      secretName: loco-otlp-exporter
```

With `ingestToken.enabled`, each collector sends the Secret's `token` key as a bearer token. The Secret lives in the `loco-obs` and `loco-obs-node` namespaces. The agent writes the cluster's ingest token to `secretName` and `secretKey` in both; the chart lets the agent create Secrets in those namespaces and `get` and `update` only that one. Each collector pod waits in its `exporter-token-wait` init container until the token file is not empty.

Each collector persists requests before batching them for export (`global.exporter.queue`) and retries until the endpoint accepts them (`global.exporter.retry`). The DaemonSet keeps its queue in a hostPath directory per namespace and collector, `/var/lib/otelcol-exporter/<namespace>/<name>`, which its init container hands to the collector user. The two StatefulSets keep theirs on a 2Gi PersistentVolumeClaim per replica, owned through `fsGroup`. Each queue holds `global.exporter.queue.queue_size` bytes of protobuf (`sizer: bytes`), 256 MiB by default. A collector has one queue per exporter and signal (logs, metrics and traces); `global.platformTelemetry.exporter.endpoint` adds a second exporter. A StatefulSet replica with a larger `queue_size` needs a larger claim. Batching uses `global.exporter.queue.batch`: batches of 1 MiB, or what arrived within the 1s flush timeout, by default. A full queue blocks senders (`block_on_overflow: true`). A collector scans its queue files before it answers its health check, so a full queue slows its start; the startup probe allows 10 minutes. Once a queue file of 100 MiB or more holds at most 10 MiB, the collector rewrites it to the size of what is left. Queues survive control-plane outages and pod replacement; a claim outlives a scale-down and replays when its replica returns.

### Kubernetes platform telemetry

`global.platformTelemetry.enabled`, true by default, adds platform pipelines to the node and cluster collectors: container logs, node metrics, cluster state and Kubernetes events from the release namespace, the collector namespaces and `global.platformTelemetry.namespaces`. Every platform resource carries `loco.region` and `loco.telemetry.scope=platform`, and `loco.installation.id`, `k8s.cluster.name` and `deployment.environment.name` from the optional `installation`, `cluster` and `environment` values when they are set. It requires `clusterCollector.enabled`, and the chart refuses to render without it. Set `enabled: false` to turn the platform pipelines off. The collectors delete `loco.telemetry.scope` from the telemetry workloads send, so only these pipelines set it. The platform metrics of a pod carry its `app.kubernetes.io/name` label as `service.name`, and the `loco-controller` and `loco-build-controller` Deployments' state carries their component name, so `component:` selects each controller's limits, restarts and replicas.

```yaml
global:
  platformTelemetry:
    installation: local
    cluster: kind-local
    environment: development
```

The controllers export their traces and metrics, including the controller-runtime metrics their Prometheus endpoint serves, to the cluster collector's platform pipelines at `cluster-collector-platform` on port 4318. The agent and the object store export their metrics to the same port. A NetworkPolicy admits only the `loco-agent`, `loco-controller` and `loco-build-controller` pods of the release namespace to that port, and the `loco-object-store` pods when `objectStore.enabled` is true. While `objectStore.traceSamplingPercent` is above 0, the object store sends its traces to port 4319, which admits only its pods. Each controller pod sets `service.instance.id` to its pod UID, `loco.replica` to its pod name and `k8s.namespace.name` to the release namespace through `OTEL_RESOURCE_ATTRIBUTES`, so two replicas export separate series. Application rollout changes include availability, health and reported failure details, with trace and span IDs in their JSON logs. Routine reconcile messages remain at DEBUG; set `controller.args: ["--log-level=debug"]` or `builds.controller.args: ["--log-level=debug"]` to include them. Both controllers use JSON logs at INFO by default. `controller.env` and `builds.controller.env` cannot set an OTLP endpoint or headers variable, such as `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`, or `OTEL_RESOURCE_ATTRIBUTES`, while platform telemetry is on.

The existing DaemonSet runs one collector per node and tails the container log files. Its platform pipeline collects API, controller, agent and observability-proxy stdout from allowed platform namespaces, enriches Kubernetes and service identity, and restores the JSON log's timestamp, severity, trace/span IDs and typed attributes. Workload namespaces go through the workload log pipeline and retain their original bodies. The pipelines use disjoint namespace filters, so a file log is exported once. All collector pods' own logs and the proxy's marked ingestion failure diagnostics stay excluded from forwarding to prevent collection loops; those diagnostics remain available through pod logs. New log files are read from the beginning, including startup output written before collection starts. File checkpoints resume previously read files without replay, and the persistent exporter queue survives collector pod replacement; node loss or log rotation before collection can still lose records. API and controller processes have no OTLP log exporter.

Exporter queue batches use protobuf byte sizes and a 1 MiB maximum (`global.exporter.queue.batch.max_size`). A collector drops a single log record, span or data point larger than that maximum and logs a warning. The ingest service accepts requests up to 10 MiB whose rows take at most 80 MiB of memory, and drops records past the second limit. A full batch from one resource with the attributes the collectors add fits when its records are 48 bytes or more. A full batch can pass the limit when its records are shorter, or when an app adds many or long resource attributes of its own. A larger maximum lets larger single records through and makes it more likely that a full batch passes 80 MiB.

The cluster collector also scrapes `/capacity` on the agent, on port `agent.capacityMetricsPort` (9465), on every cluster role. The agent answers from the same pod watch it uses for its heartbeat capacity report, and one function computes each pod's effective request for both: Kubernetes' calculation, including init containers, pod overhead and requests still allocated during an in-place resize. Only assigned, non-terminal pods contribute. CPU and memory points share a source ID and collection timestamp, and `loco_capacity_sample_pods` records the complete membership count, so a deleted pod is absent from the next collection. Until the pod watch has synced, the endpoint answers 503 and the collector rejects that scrape.

These reservation metrics cover pods in every namespace. Organization, workspace, environment, resource and build IDs are datapoint labels, and the records belong to the system telemetry tenant. Build reservations remain workspace-scoped. The endpoint exports selected identity and request fields, not pod specifications or environment values. A NetworkPolicy admits only the cluster collector to the agent's capacity port.

Platform pipelines export through `global.exporter` by default, so the observability proxy stores them under the system tenant. `global.platformTelemetry.exporter.endpoint` sends them only to that OTLP/HTTP endpoint instead, with `exporter.headers` and without the ingest token, while application telemetry keeps using `global.exporter`:

```yaml
global:
  platformTelemetry:
    exporter:
      endpoint: https://otel.example.com
      headers:
        Authorization: Bearer EXAMPLE_TOKEN
```

With platform pipelines on `global.exporter`, the node and cluster collectors' application metrics pipelines drop records with no namespace or in a platform namespace, which the platform pipeline stores under the system tenant, so each is stored once.

Each collector reads its own metrics every `global.platformTelemetry.collectionInterval` and posts them to a receiver on `127.0.0.1:8888`, whose `metrics/self` pipeline keeps the queue, failure, refusal and uptime metrics and exports them through the platform exporter as `service.name` `node-collector`, `workload-collector` or `cluster-collector`. `collectionInterval` is a whole number of seconds or minutes, such as `60s`.

`global.platformTelemetry.logs.enabled: false` disables platform stdout forwarding while retaining platform metrics, events and controller SDK telemetry. It does not disable application logs or authenticated OTLP log ingestion.

`platformOnly: true` with `workloadCollector.enabled: false` keeps only the platform pipelines. Names, units and availability follow the pinned [kubelet statistics](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/v0.167.0/receiver/kubeletstatsreceiver) and [cluster](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/v0.167.0/receiver/k8sclusterreceiver) receivers.

```sh
mise run test:collectors
mise run e2e controlplane TestClusterMetrics
```
