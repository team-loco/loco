---
title: "Installation"
---

`locoadm` installs Loco on Kubernetes with four commands: `init` writes starter settings and Secrets to a directory, `check` finds the settings you missed, `install` installs them on a cluster, and `upgrade` moves a cluster to a newer version. It needs a kubeconfig context with cluster-admin rights, and no `helm`, `kubectl` or `flux` binary.

1. Install `locoadm`:

   ```sh
   curl -fsSL https://loco.build/install.sh | sh -s -- --binary locoadm
   ```

2. [Prepare the infrastructure](#prepare-infrastructure): the clusters, a PostgreSQL database, an identity provider, a registry and DNS.

3. Write the starter files:

   ```sh
   locoadm init --output ./loco
   ```

4. [Fill in the settings](#write-the-settings). Replace every `example.com` value in `loco/control-plane/loco-control-plane.yaml`, `loco/control-plane/secrets/api-env.yaml` and `loco/worker/loco-worker.yaml`, and set the region and the [certificate solvers](#configure-certificate-solvers) in both values files.

5. [Install](#install) the control plane, create its DNS records, and install a worker once the API answers over HTTPS:

   ```sh
   locoadm install ./loco/control-plane --kube-context control-plane
   curl -f https://api.example.com/readyz
   locoadm install ./loco/worker --kube-context worker --name worker-1
   ```

   `install` names every setting that is still missing before it changes a cluster.

To move to a newer version later, run [`locoadm upgrade`](#upgrade). Loco's charts can also be installed [through Flux](#install-through-flux) or [with other tools](#install-the-charts-with-other-tools).

## Prepare infrastructure

Provide Kubernetes with its CNI, PostgreSQL 18 or newer or a StorageClass for the [bundled PostgreSQL](#bundled-postgresql), an OIDC provider, an S3-compatible source bucket, a registry or a volume or bucket for the [bundled registry](#bundled-registry), and DNS. Builds fail unless the CNI enforces Kubernetes NetworkPolicy. Allow the cluster to pull the platform charts, images and OCI artifacts.

The control plane and each worker run on their own cluster, or together on one. Keep the staging and production installations of Loco on separate clusters. A team’s user environments can share worker clusters within one installation.

### Cluster size

With the bundled PostgreSQL and ClickHouse, a control plane and worker on one node request about 4.8 CPU and 11.1 GiB with the chart defaults. With one replica of each component and no PostgreSQL pooler they request about 3.3 CPU and 8.1 GiB, and a component is unavailable while its one pod restarts.

| Cluster | Chart defaults | Small values |
|---|---|---|
| Control plane and worker on one node | 4.8 CPU, 11.1 GiB | 3.3 CPU, 8.1 GiB |
| Control plane on its own cluster | 2.9 CPU, 8.6 GiB | 2.0 CPU, 6.5 GiB |
| Worker on its own cluster | 2.1 CPU, 2.7 GiB | 1.4 CPU, 1.8 GiB |

These are the Pod requests of Loco and Envoy Gateway on one node; the node collectors add their requests on every further node. A running build requests another 1 CPU and 1 GiB, all on one node. Each [bucket object store](#bucket-object-store) pod requests 250m and 1 GiB. cert-manager, the CloudNativePG operator, your apps and the cluster's own components need room too.

The small values, in `loco-control-plane.yaml`:

```yaml
api:
  replicaCount: 1
ui:
  replicaCount: 1
gateway:
  autoscaling:
    minReplicas: 1
obsProxy:
  ingest:
    autoscaling:
      minReplicas: 1
openbao:
  replicas: 1
postgres:
  enabled: true
  instances: 1
  pooler:
    enabled: false
```

In `loco-worker.yaml`:

```yaml
envoyProxy:
  autoscaling:
    minReplicas: 1
metrics-server:
  replicas: 1
controller:
  replicas: 1
builds:
  controller:
    replicas: 1
workloadCollector:
  replicaCount: 1
```

Merge them into the keys the files already have. Set them before the first installation: an installed OpenBao of three nodes loses quorum when scaled to one.

### Worker nodes

Every app Pod runs in its own Linux user namespace. Worker nodes need Kubernetes 1.35, Linux 6.3 and containerd 2.0 or CRI-O 1.25, or newer, and a kernel that allows user namespaces; see [application worker requirements](../operations/self-hosting.md#application-worker-requirements).

Talos allows none by default. [Set the sysctl](https://docs.siderolabs.com/kubernetes-guides/security/usernamespace) in the machine configuration of every worker node:

```yaml
machine:
  sysctls:
    user.max_user_namespaces: "11255"
```

From Talos 1.14, use a `SysctlConfig` document:

```yaml
apiVersion: v1alpha1
kind: SysctlConfig
params:
  user.max_user_namespaces: "11255"
```

The worker chart installs metrics-server, which verifies the kubelets' serving certificates against the cluster CA. On Talos and kubeadm, each kubelet signs its own by default, and metrics-server then never becomes ready. Have the cluster CA sign them, as [Talos describes](https://docs.siderolabs.com/kubernetes-guides/monitoring-and-observability/deploy-metrics-server), or skip the verification in `loco-worker.yaml`:

```yaml
metrics-server:
  args: [--kubelet-insecure-tls]
```

If the cluster already serves `metrics.k8s.io`, as K3s does, set `metrics-server.enabled: false`.

### Register the dashboard with your identity provider

Register an OpenID Connect client for authorization code with PKCE. Set `WEB_URL` to the dashboard origin, such as `https://app.example.com`, and register that origin followed by `/auth/callback` as the redirect URI. Use a provider that verifies administrator email addresses.

Set `web.clientId` on the issuer in the API environment Secret's `AUTH_ISSUERS`. Everyone signs in through the first issuer that has `web`; if none has it, nobody can sign in. A public PKCE client can use its existing registration if the provider allows a server to exchange the code. For a confidential client, also set `web.clientSecret` in the Secret.

- **Microsoft Entra ID.** Move the existing callback URI from **Single-page application** to **Web** in the app registration, then set `web.clientSecret`. Use the tenant-specific issuer. [Microsoft authorization code flow](https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow)
- **Google.** Use a **Web application** client and set `web.clientSecret`. [Google OpenID Connect setup](https://developers.google.com/identity/openid-connect/openid-connect)

The API exchanges the sign-in code and sets Loco session cookies. The control-plane chart routes dashboard RPCs through `/api` on the dashboard origin.

### An identity provider on the control-plane cluster

A provider such as Dex can run on the control-plane cluster, behind the control plane's gateway. The control plane installs and becomes ready without reaching it; signing in needs it.

1. In `loco-control-plane.yaml`, add a listener for the provider's hostname that admits routes from its namespace:

   ```yaml
   gateway:
     extraListeners:
       - hostname: auth.example.com
         namespaces: [dex]
   ```

2. [Install](#install) the control plane and create its DNS records, which include this hostname.
3. Start the provider, with an HTTPRoute for the hostname whose parent is the Gateway `loco-control-plane` in `loco-system`. If a NetworkPolicy restricts traffic to the provider, it must admit the Envoy pods in `loco-system`.
4. Install the worker, which signs you in through the provider.

With the one directory of `locoadm init --single-cluster`, `install` goes on to the worker by itself. Start the provider before you approve the sign-in, and run the command again if the sign-in times out.

## Write the settings

`locoadm init --output ./loco` writes one directory per cluster:

```text
loco/
  README.md
  control-plane/
    loco-control-plane.yaml   Helm values of the control plane
    secrets/                  Namespaces and Secrets of the control plane
  worker/
    loco-worker.yaml          Helm values of the worker
    secrets/                  Secrets you add for the worker
```

For a control plane and worker on one cluster, add `--single-cluster --name local`. It writes one directory, `loco/local/`, with both values files and `secrets/`, and has the agent [connect to the control plane's gateway inside the cluster](cluster-attachment.md#control-plane-and-worker-on-one-cluster). Each release runs its own collectors; see [platform telemetry](../operations/platform-telemetry.md#configure-it).

The files are ordinary Helm values and Kubernetes manifests, and a comment above each setting says what it is. Fill them in:

1. In `loco-control-plane.yaml`, set the hostnames of the API, the dashboard and the telemetry ingest, the dashboard's URL in `api.env.WEB_URL`, and the first administrator's email in `api.systemAdmins`.
2. In `loco-worker.yaml`, set `global.domain.apps` to the domains apps get their hostnames under, such as `apps.example.com`.
3. In both files, set the region code, such as `us-ca-1`. A [region](regions.md) code is the country, the state or province and a number. It is `platformTelemetry.region` in `loco-control-plane.yaml` and `global.region` in `loco-worker.yaml`.
4. In both files, set the Let's Encrypt account's email and the [certificate solvers](#configure-certificate-solvers).
5. In `secrets/api-env.yaml`, set the [database](#bundled-postgresql), the [identity provider](#register-the-dashboard-with-your-identity-provider) and the [registry](#external-registry). To build from source, also set the source bucket. [API environment](api-environment.md) lists every variable the Secret can hold.
6. Add any other Secret the values name to `secrets/`. `install` applies every Namespace and Secret in that directory.

These settings appear in both values files and must agree:

| `loco-control-plane.yaml` | `loco-worker.yaml` |
| --- | --- |
| `controlPlaneHostname: api.example.com` | `env.CONTROL_PLANE_URL: https://api.example.com` |
| `obsProxy.ingest.hostname: ingest.example.com` | `global.exporter.endpoint: https://ingest.example.com` |
| `api.registry.auth: token` | `registry.auth: token` |
| `platformTelemetry.region: us-ca-1`, on a shared cluster | `global.region: us-ca-1` |

`install` compares them when one directory holds both files, and [`check`](#check-the-settings) also compares each worker's directory with the control plane's. `CONTROL_PLANE_URL` and `global.exporter.endpoint` stay public on a shared cluster too: the NetworkPolicies of the API and the ingest admit no worker. The agent can [connect to the control plane's gateway inside the cluster](cluster-attachment.md#control-plane-and-worker-on-one-cluster).

`init` generates the credentials Loco uses internally: a static OpenBao seal key, the ClickHouse passwords and the system ingest token. They and the API environment are plaintext files with mode `0600`. Keep the directory private, and encrypt the Secrets before committing it. Keep an offline copy of `secrets/openbao-seal.yaml`: without its key, nobody can read the secrets Loco stores.

To deploy from GitHub, run `locoadm github-app create` and paste the lines of the file it writes under `stringData` in `secrets/api-env.yaml`; see [GitHub](api-environment.md#github).

The charts carry the images of their release. To pull them from a mirror, set the image's `repository` in the values file, such as `api.image.repository`; an image tag you set stays in use across upgrades until you remove it.

### Bundled PostgreSQL

Loco can run the API database on a CloudNativePG cluster in the control-plane namespace. Uncomment `postgres.enabled: true` in `loco-control-plane.yaml` and remove `DATABASE_URL` from `secrets/api-env.yaml`; the API reads it from the cluster's `loco-control-plane-postgres-app` Secret. `install` installs the CloudNativePG operator in `cnpg-system` before the control plane. In a [Flux repository](#install-through-flux), also uncomment `components` in `clusters/control-plane/infrastructure.yaml`, which installs the operator.

The cluster runs two instances on 10Gi volumes of the default StorageClass. Set `postgres.instances`, `postgres.storage` and `postgres.resources` in the control-plane values to change them. The bundled PostgreSQL has no backups yet; back it up yourself, for example with `pg_dump`. The [control-plane chart README](https://github.com/team-loco/loco/blob/main/charts/loco-control-plane/README.md#bundled-postgresql) describes extra databases for other services. The new database starts empty.

### PostgreSQL connection pooling

PgBouncer is optional. The API maintains its own client connection pool whether or not PgBouncer is used.

| PostgreSQL setup | PgBouncer default | Configuration |
| --- | --- | --- |
| Bundled database (`postgres.enabled: true`) | Enabled, with two pooler replicas | Set `postgres.pooler.enabled: false` to disable the bundled pooler. |
| External database (`postgres.enabled: false`, the default) | Disabled; the API connects directly | Set `DATABASE_POOL_ADDRESS` to an existing pooler's `host:port` to opt in. |

To use the bundled database without PgBouncer, set these control-plane values:

```yaml
postgres:
  enabled: true
  pooler:
    enabled: false
```

Leave `DATABASE_POOL_ADDRESS` unset for direct connections. The chart supplies it automatically while the bundled pooler is enabled. For an external pooler, set it in the API environment, for example `DATABASE_POOL_ADDRESS=pgbouncer.database.svc.cluster.local:5432`, and keep `DATABASE_URL` pointed at PostgreSQL directly.

Only ordinary API queries use the transaction pooler. Startup migrations and notification listeners always use direct connections. See [database environment settings](api-environment.md#database) for pool sizes, prepared statements and query timeouts.

### External registry

The starter values set the registry mode to `token`: the registry must send clients to the API's `/registry/token` endpoint and verify the tokens the API signs, as [registry access](architecture.md#registry-access) describes. Set its hostname as `LOCO_REGISTRY_HOST` in `secrets/api-env.yaml`, and `api.registry.service` in the control-plane values to the service name the registry asks tokens for.

For a registry with fixed passwords, set `api.registry.auth` and the worker's `registry.auth` to `static`, put `LOCO_REGISTRY_USERNAME` and `LOCO_REGISTRY_PASSWORD` in `secrets/api-env.yaml`, and add push and pull Secrets to the worker's `secrets/`, named by `builds.pushSecretName` and `registry.pullSecretName`.

### Bundled registry

Loco can run a zot registry for build images in the control plane. Uncomment the `registry` block in `loco-control-plane.yaml`, set its hostname, and remove `api.registry.service` there and `LOCO_REGISTRY_HOST` from `secrets/api-env.yaml`. The control-plane Gateway serves the registry at that hostname on a listener with its own certificate. The starter values set `api.registry.auth: token` and the worker's `registry.auth: token`, which the bundled registry requires: workers and builds get short-lived tokens from the API, and no registry password exists. Point the hostname's DNS at the control-plane Gateway, which [DNS records](#dns-records) does for you, and add it to the DNS-01 solver's zone. Images go to a 50Gi volume of the default StorageClass; for an S3-compatible bucket, set `registry.storage.type: s3` and `registry.storage.s3` as the [control-plane chart README](https://github.com/team-loco/loco/blob/main/charts/loco-control-plane/README.md#bundled-registry) describes.

### Bucket object store

Buckets live in one RustFS pool on each worker that runs applications. The pool is off by default; set `objectStore.enabled: true` in the worker values to run it. A worker without it refuses bucket placements with a configuration error. The agent reports whether the pool runs, and the API refuses a bucket in a region whose cluster runs none: the error reads "the region's cluster runs no object store to hold buckets". Setting it back to `false` blocks the delete of every bucket placement created while it ran: the placement stays with a configuration error until the pool runs again, and the controller then deletes the bucket, its objects and its keys. Removing the placement's `loco.io/bucket-cleanup` finalizer by hand ends the delete at once and leaves them in the pool's volumes. Each bucket is served over HTTPS at `s3.<region>.<app domain>/<bucket>`, by path-style addressing, and at `<bucket>.s3.<region>.<app domain>`, by virtual-hosted addressing. `<region>` is the worker's `global.region`, which must then be a single DNS label such as `us-ca-1`. For each app domain the chart adds two Gateway HTTPS listeners, one for `s3.<region>.<app domain>` and one for `*.s3.<region>.<app domain>`, each with its own Certificate, so the DNS-01 solver issues two more certificates. With `certManager.existingTLSSecret`, set `objectStore.existingTLSSecret` to a Secret in the worker's namespace whose certificate covers both names of every app domain; a certificate with only the wildcard leaves clients that use path-style addressing with a certificate error. Both S3 listeners then serve that one certificate, so Envoy Gateway serves them over HTTP/1.1 only. Point `s3.<region>.<app domain>` and `*.s3.<region>.<app domain>` at the worker gateway: a DNS wildcard does not match the name it sits under, so each needs a record. With [DNS records](#dns-records) on, the control plane publishes both. A Gateway holds at most 64 listeners, so a worker with the object store serves up to 16 app domains.

`objectStore.nodes` sets the pool's pods and `objectStore.disksPerNode`, `objectStore.diskSize` and `objectStore.storageClassName` each pod's disks; every disk is its own volume, and RustFS refuses two disks on one device. The default, four pods with one disk each, keeps reading and writing with one pod down; a pool of more than one pod needs that many nodes, one pod on each. One pod needs at least two disks, which suits small installs: RustFS runs one disk alone only as a plain path that can never gain a second pool, so the chart refuses that layout. Every restart of a one-pod pool is a full outage, which grows with the bucket count while RustFS loads every bucket's keys (about 45 seconds at 11,000 buckets). Every pool renders in the URL form, so an operator can grow it by appending a second pool to its `RUSTFS_VOLUMES`. On kind, where every volume is a directory on one disk, set `objectStore.allowSharedDevice: true`; it turns off RustFS's check that each disk is its own device, as on [nodes with one disk](#nodes-with-one-disk). The controller generates the pool's root keys and an IAM master key, which encrypts every bucket's secret keys on the pool's volumes, into the Secret `loco-object-store-root` in the worker's namespace; they never leave the cluster, and the volumes and that Secret stay when the chart is removed. Back that Secret up with the cluster: without its master key, the pool cannot read any bucket's keys. A multipart upload left unfinished for a day is deleted, by each bucket's lifecycle rule and by the pool's own sweep (`objectStore.staleUploadsExpiry`, checked every `objectStore.staleUploadsCleanupInterval`). Until then its parts count toward no bucket's size, so watch the pool's disk usage. Buckets carry no RustFS quota. While an organization stores its [bucket storage limit](../operations/buckets.md#organization-bucket-storage) or more, the API marks each of its bucket placements `writesPaused`, and the controller swaps each bucket's policy for one that allows reading, listing and deleting only, then restores the full policy once the API clears the mark. A suspended organization's bucket placements carry the same mark and no expiry rules until the organization resumes. RustFS serves some paths itself before any bucket, and the gateway answers 404 for the ones that are not S3: an object whose key starts with `rustfs/admin`, `minio/admin`, `rustfs/rpc`, `node_service.NodeService`, `rustfs/console`, `profile`, `iceberg/v1` or `_iceberg/v1`, followed by `/` or nothing, cannot be reached at the bucket's own address. RustFS also answers `health`, `favicon.ico` and the Apple touch icons itself, so objects with those keys are out of reach there too. Path-style requests, whose path starts with the bucket, reach all of them. The gateway's access logs of bucket requests carry the bucket name as `loco.resource.id`, no workspace, and signed URL credentials replaced with `REDACTED`.

#### Nodes with one disk

On two nodes with one disk each, run one pod on each:

```yaml
objectStore:
  enabled: true
  nodes: 2
  disksPerNode: 1
```

The pool holds about one disk's worth of objects. With one node down, reads work and writes fail with 503 until the node returns.

On a single node with one disk, run one pod with two volumes on that disk:

```yaml
objectStore:
  enabled: true
  nodes: 1
  disksPerNode: 2
  allowSharedDevice: true
```

`allowSharedDevice` turns off RustFS's check that each volume of a pod is on its own device. Every file is stored twice on the one disk, and losing that disk loses every bucket. Leave it off on a node with several disks, where two volumes on one disk fail together.

#### One hostname for buckets

`objectStore.hostname` serves a worker's buckets at one name of your choice, `https://<hostname>/<bucket>`, in place of the `s3.<region>.<app domain>` names of every app domain. Use it when a certificate or a proxy covers only one label under your domain: `s3-us-ca-1.example.com` is one label under `example.com`, and `s3.us-ca-1.example.com` is two.

```yaml
objectStore:
  enabled: true
  hostname: s3-us-ca-1.example.com
```

- **Certificate.** The chart adds one HTTPS listener and one Certificate for the hostname, for any number of app domains, and the certificate solvers must be able to answer for it. `objectStore.existingTLSSecret` names your own certificate for it. When the hostname is one label under one of the worker's app domains, the app wildcard certificate covers it too, and Envoy Gateway then serves both the hostname and that app domain over HTTP/1.1 only. A hostname outside the app domains keeps HTTP/2 for apps.
- **DNS.** Point the hostname at the worker gateway, or at your proxy. With [DNS records](#dns-records) on, the control plane publishes it at the worker gateway when it is under one of `dns.domains`.
- **S3 clients.** Every client needs path-style addressing. Each bucket's `S3_FORCE_PATH_STYLE` output is `true`, and [Connect to a bucket](../operations/buckets.md#connect-to-a-bucket) shows how to use it.
- **One worker each.** Give every worker its own hostname. Two workers with the same one share one DNS record, so clients cannot reach the buckets of one of them.
- **Apps.** No service can take the hostname as its domain. If one already has it, its traffic goes to the object store, and plans of its `loco.yaml` fail until its domain changes.

Setting, changing or removing the hostname moves every bucket of the worker at once, and the addresses before it stop answering. Running services and jobs keep the S3 outputs of their deployment, and so do a scale, a redeploy and a rollback. Deploy each one that reads `S3_ENDPOINT`, and make new links to objects.

Behind Cloudflare, which rewrites some requests after the client signed them:

- Add a Cache Rule that bypasses the cache for the hostname. Without it Cloudflare can turn the first `HEAD` request of a file with a cacheable extension, such as `.pdf` or `.jpg`, into a `GET`, and the store refuses the changed request with `SignatureDoesNotMatch`. Loco sends a `HEAD` before it makes a link to an object.
- The gateway restores the `Accept-Encoding` header that S3 SDKs sign. rclone signs another value for downloads, so give it `--s3-use-accept-encoding-gzip=false`.

### Volumes

[Volumes](../operations/volumes.md) are off by default. Set `volumes.storageClassName` in the worker values to a StorageClass of the worker cluster to offer them in its region. The class needs `reclaimPolicy: Delete`, `allowVolumeExpansion: true` and `volumeBindingMode: WaitForFirstConsumer`. Check the class before you set it:

```sh
kubectl get storageclass
```

A missing class, or one with `reclaimPolicy: Retain`, creates no disks: each new volume reports the class as its problem until you fix the value. Emptying the value stops new volumes only. The volumes that exist keep their disks and keep working.

The API refuses a volume, or growth of one, that the region has no room for, and the error says how much fits. With a class that reserves each volume's full size, that is the largest free space the storage driver publishes for one server. OpenEBS LVM can also make thin volumes (`thinProvision: "yes"`), which share a pool on each server and take space from it as files are written. For those Loco adds up the full size of every volume on each server and refuses a volume that no server's pool has room for. `volumes.reservePercent` in the worker values, 15 by default, is the share of each pool that Loco leaves unpromised for the temporary copies that backups make. This needs OpenEBS LVM 1.8.0 or later, the first version that reports its pools. Create the pool on every server before you set the class: a server without one has no room. The [worker chart's README](https://github.com/team-loco/loco/blob/main/charts/loco-worker/README.md#thin-volumes-with-openebs-lvm) has the commands.

In a region with several servers, a server can still promise more than its pool holds. Kubernetes picks the server of a new volume without looking at what Loco promised, and several volumes that wait for a disk can be accepted although they do not all fit. Every volume on that server works until the pool itself is full, and then writes fail on all of them. Extend the pool before that. The alert [`VolumePoolOverpromised`](../operations/alerts.md#volumepooloverpromised) fires when the promises pass the pool's size less its reserve, and [`VolumePoolNearFull`](../operations/alerts.md#volumepoolnearfull) when files reach `api.alerts.volumePoolPercent` of the pool. The [README](https://github.com/team-loco/loco/blob/main/charts/loco-worker/README.md#thin-volumes-with-openebs-lvm) lists every such case.

Loco makes no backups of volumes until you set `volumes.backups` in the worker values. With an S3 bucket, its keys and a `VolumeSnapshotClass`, the region backs up every volume that has files once a day, keeps one backup for each of the last 7 days, and can start a new volume with one of them. The bucket should be outside the worker cluster, so that the backups outlive it. The [worker chart's README](https://github.com/team-loco/loco/blob/main/charts/loco-worker/README.md#volume-backups) has the values, what the storage driver must support, and what to do when a backup fails.

### Configure certificate solvers

Both charts create a Let's Encrypt ACME ClusterIssuer by default and fail to render until `certManager.issuer.solvers` holds cert-manager's [solver list](https://cert-manager.io/docs/configuration/acme/#solvers). Loco assumes no DNS provider. The worker Certificate covers wildcard names, which ACME issues only through DNS-01, so configure a DNS-01 solver for your DNS provider. The starter values set `solvers: []`, and both charts refuse to render until you replace it with your provider's solver, as in this Cloudflare example:

```yaml
certManager:
  issuer:
    email: admin@example.com
    solvers:
      - dns01:
          cloudflare:
            apiTokenSecretRef:
              name: cloudflare-api-token
              key: api-token
```

The charts create no solver credentials. Add the Secret a solver references to each cluster's `secrets/` directory, such as `secrets/cloudflare-api-token.yaml` for the solver above; `install` creates the `cert-manager` namespace before it applies the Secret:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: cloudflare-api-token
  namespace: cert-manager
stringData:
  api-token: CLOUDFLARE_API_TOKEN
```

To skip ACME, set `certManager.issuer.create: false` with the `name` and `kind` of an existing issuer, or serve your own TLS Secret with the worker's `certManager.existingTLSSecret` or the control plane's `gateway.tlsSecretName`. The control plane serves `gateway.tlsSecretName` on every Gateway listener, which limits a Gateway with more than one listener to HTTP/1.1; worker agents need HTTP/2 to the API, so use cert-manager there.

With cert-manager, the control plane issues one Certificate per Gateway hostname. Each listener serves no HTTPS until cert-manager issues its new Certificate.

### DNS records

The control plane can publish every DNS record Loco needs, so no worker runs external-dns. `dns.enabled` publishes each gateway's own address, so behind a tunnel leave it off and point the names at the tunnel. Workers still solve their certificates' DNS-01 challenges with the [solver credentials](#configure-certificate-solvers). Set `dns.enabled: true` and `dns.domains` in the control-plane values, and `externalDns.enabled: true` with your provider's [external-dns settings](https://github.com/kubernetes-sigs/external-dns/tree/master/charts/external-dns) to install external-dns beside the control plane:

```yaml
dns:
  enabled: true
  domains: [example.com]
externalDns:
  enabled: true
  provider:
    name: cloudflare
  env:
    - name: CF_API_TOKEN
      valueFrom:
        secretKeyRef:
          name: external-dns
          key: api-token
  domainFilters: [example.com]
  txtOwnerId: loco-control-plane
```

`dns.domains` lists the only domains the API publishes a worker's record under; it skips and logs any other name an agent reports. `externalDns.domainFilters` must list each of them, and the chart refuses to render otherwise; it may add the zones of the control plane's own hostnames, which the API never publishes a worker's record under. The chart names the control plane's own hostnames, such as the API, the dashboard, the ingest and the registry hostname and each `gateway.extraListeners` hostname, in the `external-dns.kubernetes.io/hostname` annotation of the control-plane Gateway's Service, and refuses to render when `gateway.service.annotations` sets that annotation itself. Each worker's agent reports the public addresses in its Gateway's status, and every minute the API writes an external-dns `DNSEndpoint` object in the control plane's namespace for each record the workers need:

- `*.<app domain>` points at the first worker that serves the app domain.
- `s3.<region>.<app domain>` and `*.s3.<region>.<app domain>` point at the region's first worker that runs the [bucket object store](#bucket-object-store), the only workers that hold buckets. A worker with [`objectStore.hostname`](#one-hostname-for-buckets) gets a record for that name in place of these two.

"First" is the order in which deploys pick a region's worker, oldest first, among the workers that run applications on `LOCO_TARGET_PLATFORM`. Workers that are serving, neither paused nor silent for three heartbeat intervals, come first. A name no serving worker claims stays with the newest worker that is not removed and still reports it, so a paused or silent worker keeps its records until a serving worker takes them, and a record goes away only when every worker that reports its domain is removed. A run that finds no record to publish while Loco's objects exist changes nothing and logs a warning. Deploys also skip a worker that reports itself unhealthy; the records stay on it, so one unhealthy heartbeat moves no record.

A gateway hostname, such as a cloud load balancer's, gets a CNAME, and the worker's IPs beside it get none; IP addresses alone get A and AAAA records. A hostname that is no DNS name and loopback, link-local, unspecified and multicast addresses get no record. A worker publishes no record until its Gateway has an address. When the agent cannot read its Gateway, it reports the last address and domains it read, or, before its first read, tells the API to keep the ones it has. The API trusts a worker's agent for the app domains it reports inside `dns.domains`. When several workers serve one app domain, only the first gets its wildcard, so apps placed only on the others are unreachable at their app hostnames.

The external-dns the chart installs reads Services and `DNSEndpoint` objects and keeps ownership in TXT records. With `policy: sync` it deletes a record it owns once no source declares it, such as the A record a CNAME replaces or the wildcard of a domain whose workers are all removed, and never changes or deletes a record another owner holds. Before switching from another external-dns, keep its `txtOwnerId`, `txtPrefix` and `--txt-wildcard-replacement`, and add `--migrate-from-txt-owner=<old owner ID>` to `externalDns.extraArgs` to take over a second owner's records, or delete that owner's TXT records for the names Loco now publishes. Leave the A and CNAME records in place; deleting one drops its traffic until external-dns creates it again. Without `externalDns.enabled`, run your own external-dns with the `crd` and `service` sources and access to `DNSEndpoint` objects in the control plane's namespace. Without `dns.enabled`, point the records at the gateways yourself, as [Verify](#verify) describes.

### Client addresses

The audit log, sessions and sign-in requests show the address the control plane's gateway saw a request come from, and apps read a visitor's address from the `X-Forwarded-For` header their worker's gateway adds. A load balancer that opens its own connection to the gateway hides the client: every request then comes from the load balancer's address. Such a load balancer can name the client in a PROXY protocol header at the start of each connection. A load balancer that keeps the client's address on the packets needs none of these settings.

To see which kind yours is, read `x-forwarded-for` in the gateway's access log after a request of your own:

```sh
kubectl --context control-plane logs -n loco-system -c envoy \
  -l gateway.envoyproxy.io/owning-gateway-name=loco-control-plane
```

Set `gateway.proxyProtocol` in `loco-control-plane.yaml` for the control plane, without [`agent.controlPlaneAddress`](cluster-attachment.md#control-plane-and-worker-on-one-cluster) in a worker on its cluster, and `envoyProxy.proxyProtocol` in `loco-worker.yaml` for a worker. The two gateways are independent. `trustedCIDRs` holds the addresses the load balancer connects from, as its provider documents them:

```yaml
gateway:
  proxyProtocol:
    mode: required
    trustedCIDRs: [192.0.2.0/24]
  service:
    annotations:
      example.com/load-balancer-proxy-protocol: v2
```

The annotations are your provider's own. The first makes the load balancer send the header; the second makes its Service report a hostname, which in-cluster connections need:

| Load balancer | PROXY header | Hostname |
|---|---|---|
| Akamai (Linode) NodeBalancer | `service.beta.kubernetes.io/linode-loadbalancer-default-proxy-protocol: v2` | `service.beta.kubernetes.io/linode-loadbalancer-hostname-only-ingress: "true"` |
| AWS Network Load Balancer with `ip` targets, through the AWS Load Balancer Controller | `service.beta.kubernetes.io/aws-load-balancer-proxy-protocol: "*"` | reported without an annotation |
| DigitalOcean Load Balancer | `service.beta.kubernetes.io/do-loadbalancer-enable-proxy-protocol: "true"` | `service.beta.kubernetes.io/do-loadbalancer-hostname`, set to a DNS name of your own that points at the load balancer |

An AWS Network Load Balancer with `instance` targets keeps the client's address by default and needs none of this.

**Hostname.** When the Service reports an IP address, Kubernetes sends connections from inside the cluster to that address straight to the gateway, without a PROXY header, and the policy below drops them. That cuts off a worker's agent on the control plane's cluster, apps that call each other's public hostnames, and image pulls from the bundled registry. Make the Service report a hostname before you set `proxyProtocol`.

**Trusted addresses.** Envoy believes any PROXY header, so only the load balancer may reach the gateway. A NetworkPolicy admits only the `trustedCIDRs` to the gateway's listeners, through its node ports too. The ranges must not contain pod addresses, or an app could name any client: with the AWS VPC CNI, pods share the VPC's subnets, so list the load balancer's own subnets and run no pods in them. The policy needs a CNI that enforces NetworkPolicy. The Service must use `externalTrafficPolicy: Local`, Envoy Gateway's default; both charts refuse `proxyProtocol` with `Cluster`.

**A proxy that sets `X-Forwarded-For`.** A reverse proxy in front of the control plane's gateway that ends the client's connection and names the client in `X-Forwarded-For`, such as `cloudflared` for a Cloudflare Tunnel, is a second hop: the gateway appends the address the proxy connected from. Set `api.trustedProxyHops: 2` in `loco-control-plane.yaml`, in place of the default `1` for the gateway alone, and sessions and the audit log show the visitor's address. The gateway's access logs still show the proxy's address as `downstream_remote_address`. The value is trustworthy only when the gateway is reachable through the proxy alone: a client that connects to the gateway directly can name any address.

**HTTP/3.** The worker chart refuses `envoyProxy.http3` together with `envoyProxy.proxyProtocol`, since Envoy cannot read the header over UDP.

When the control plane and a worker share a cluster, upgrade both charts to a release with `proxyProtocol` before you set it on either. Turn it off before you roll either chart back to a release without it.

A gateway that requires the header refuses a load balancer that sends none, and a gateway that does not read it refuses one that does. Turn it on in this order, checking after each step that the dashboard loads:

1. Set `mode: optional` with the `trustedCIDRs`, and wait until the ClientTrafficPolicy is accepted and the gateway serves requests. A wrong range stops all traffic here; removing `proxyProtocol` restores it.
2. Add the annotation. Requests in the access log show clients' own addresses once the load balancer sends the header.
3. Set `mode: required`.

Finish step 2 soon after step 1: until the load balancer writes the header, a client can write its own. The gateway accepts new connections throughout. Open streams reconnect in steps 1 and 3, and in step 2 the load balancer may drop connections while it reloads. To turn it off, go back through the same steps in reverse.

### Check the settings

`locoadm check` runs the settings checks of `install` without a cluster and changes nothing:

```sh
locoadm check ./loco
```

It reads every directory under the one you name that holds `loco-control-plane.yaml` or `loco-worker.yaml`: the directory `locoadm init` writes, a [Flux repository](#install-through-flux) or an [Argo CD repository](#install-through-argo-cd). In each, it finds the `example.com` hostnames, placeholders such as `PASSWORD`, and empty regions and certificate solvers that `install` refuses, and names the file and the setting. Once a directory holds every setting, it renders each of its charts with its values, as `install` does, and names a chart that refuses them, such as a value its schema rejects. It compares the settings in the table above between the two files of one directory, and between each worker's directory and the control plane's, except the region: a worker on its own cluster has its own. When the directories hold more than one control plane, it compares only the files of one directory and asks you to check one installation's directories. It skips hidden directories such as `.git`, and the files of kustomize, Flux and Argo CD. It cannot read a value you encrypted, such as with SOPS. It exits with an error on any finding.

It checks against the release this `locoadm` installs, or the local `release.json` of `--release FILE`, and downloads its charts.

With `--kube-context CONTEXT`, the directory must hold the settings of that one cluster, such as `fleet/control-plane`. `check` then also runs the checks of `install` that read the cluster: a cert-manager or Envoy Gateway that Loco cannot use, an APIService for `metrics.k8s.io` that the worker chart would conflict with, kubelet serving certificates that metrics-server would not trust, a newer Gateway API, and a solver Secret that the cluster's cert-manager would not read. It leaves out the checks that do not apply when Flux or Argo CD installs Loco: that Flux manages Loco, Helm releases that locoadm did not install or that Helm records as still running, and Secrets that differ from the files.

## Install

Install the control plane first:

```sh
locoadm install ./loco/control-plane --kube-context control-plane
```

`install` applies the Namespaces, Secrets and the Gateway API and Envoy Gateway CRDs, then installs cert-manager, Envoy Gateway, the CloudNativePG operator when `postgres.enabled` is set, and the control-plane chart, and waits for each to become ready. Version X of `locoadm` installs release X, whose charts and images are pinned by digest. `--release FILE` installs a local `release.json` instead.

It checks the cluster before it changes anything, and stops with the reason when:

- a cert-manager or Envoy Gateway it did not install has a version or configuration Loco does not support; one Loco supports is used and never upgraded
- Flux manages Loco on the cluster
- another version of Loco is installed; use [`upgrade`](#upgrade)
- a value or a file in `secrets/` still holds an `example.com` hostname or a placeholder such as `PASSWORD`, or a region or the certificate solvers are empty; it names the file and the setting
- `loco-control-plane.yaml` and `loco-worker.yaml` in one directory [disagree](#write-the-settings) on the API's address, the ingest address, the region or the registry mode, or `agent.controlPlaneAddress` names a Service where the control plane's gateway does not accept the agent
- the worker chart would install metrics-server and the cluster already serves `metrics.k8s.io`
- the worker chart would install metrics-server, the cluster does not serve `metrics.k8s.io` yet, and the cluster CA signed [none of the kubelets' serving certificates](#worker-nodes); it reads them through port-forwards to Pods on the nodes' network, and continues when it cannot read one within five seconds
- a Secret in the cluster holds different data than its file and a Loco chart has finished installing; change it with [`upgrade`](#change-settings-and-secrets)

Before the first installation of a worker, it also starts a test Pod with its own user namespace in the `default` namespace, on one node for each combination of OS image, kernel and container runtime, and deletes it. It stops when a Pod does not start within a minute, and names the node and the reason. It skips cordoned and tainted nodes. When no other node exists, it says that it checked none and continues. It does not check nodes you add later.

If the first installation fails because of a wrong setting, such as `DATABASE_URL` in `secrets/api-env.yaml`, correct the file and run `install` again. Until a Loco chart has finished installing, it applies the changed Secrets.

If the command is interrupted, run it again and it finishes the installation. One `install` or `upgrade` runs on a cluster at a time, and it holds the Lease `locoadm` in the `default` namespace meanwhile. If it was killed or lost its connection, a rerun watches the Lease for 15 seconds, then takes over. While the other run is still active, the rerun stops and names it.

When the control plane is installed, the command waits up to two minutes for the load balancer's address and prints the DNS records of the control plane's hostnames. If the address is not known by then, run the command again later to print them. With [`dns.enabled`](#dns-records) it prints nothing; Loco publishes the records.

Create the records and wait until the API answers over HTTPS, which `curl -f https://api.example.com/readyz` checks, then install a worker:

```sh
locoadm install ./loco/worker --kube-context worker --name worker-1
```

Without a terminal, such as in a script, add `--device` to the worker's `install`: it prints a link that works for 10 minutes, then waits for you to approve the sign-in in a browser.

`install` signs you in when no session exists, registers the cluster under `--name`, which defaults to the directory's name, delivers its join token and installs the worker chart. It then prints the DNS records of the app domains; create them unless the control plane has `dns.enabled`. [Cluster enrollment](cluster-attachment.md) describes registration and tokens.

With a single cluster, `locoadm install ./loco/local --kube-context CONTEXT` installs the control plane, prints the DNS records to create, waits until the API answers and continues with the worker. You can quit while it waits and run the same command again later.

### Add another worker

Copy the worker's directory, Secrets included:

```sh
cp -R loco/worker loco/worker-2
```

In `loco/worker-2/loco-worker.yaml`, set `global.region` to the new worker's region and `global.domain.apps` to its app domain. If the control plane has `dns.enabled`, add the app domain to its [`dns.domains`](#dns-records). Then install the worker under its own name:

```sh
locoadm install ./loco/worker-2 --kube-context worker-2 --name worker-2
```

## Sign in

```sh
locoadm login --api https://api.example.com --web https://app.example.com
locoadm status
```

Sign in with a verified email listed in `api.systemAdmins` to claim the first system administrator; `api.systemReaders` lists the emails that claim [system read](../operations/self-hosting.md#installation-roles). `--device` supports approval from another machine. `loco` and `locoadm` share the resulting session.

## Verify

Read the worker gateway’s load balancer address from Kubernetes or its provider:

```sh
kubectl --context worker get gateway -n loco-system
```

With [DNS records](#dns-records) on, the control plane publishes the application wildcard, such as `*.apps.example.com`, and with the [bucket object store](#bucket-object-store) the S3 address and the bucket wildcard, such as `s3.us-ca-1.apps.example.com` and `*.s3.us-ca-1.apps.example.com`, once the worker reports that address. A worker with [`objectStore.hostname`](#one-hostname-for-buckets) has that one name in place of the two S3 names. Otherwise point each of them at it yourself. Wait for trusted application certificates. Verify an authorized environment on a worker that runs applications and builds:

```sh
locoadm verify --worker worker-1 --environment ENVIRONMENT_UUID
```

The worker must be the cluster that deploys from the environment land on in its region. With `LOCO_TOKEN` and `LOCO_HOST` set, `locoadm verify` runs as that API token. The token needs the `read`, `write` and `admin` scopes on the organization or workspace that owns the environment, since verify deletes its probe resource afterwards, and no system scope.

Verification builds disposable source, delivers a random secret, checks HTTPS and queries its logs. `--ca-file PATH` supplies a private CA for application checks. API and source-upload requests use system certificate roots. The command removes its disposable resource after success or failure; a process crash can leave a `verify-<UUID>` resource to remove.

## Upgrade

Update `locoadm`, then upgrade the control plane, staging workers and production workers, in that order:

```sh
locoadm update
locoadm upgrade --kube-context control-plane
locoadm upgrade --kube-context worker
```

`upgrade` keeps the values each chart was installed with. A control-plane upgrade to a new minor or major version checks the registered workers first, so [sign in](#sign-in) before it; a patch upgrade needs no session.

The API supports agents at its own minor version and the preceding minor. `upgrade` refuses a control-plane version that leaves a worker further behind, a new major version while workers are registered, a worker version ahead of its control plane, and an older version than the installed one. Versions other than `X.Y.Z` and `X.Y.Z-rc.N`, such as development builds, cannot be compared; `--allow-unknown-version` upgrades anyway and skips no other check. `locoadm status` reports enrollment, heartbeats, version skew and unclaimed administrators from the API.

A chart upgrade that fails is rolled back, and the command reports why. If `locoadm` is killed while it upgrades a chart, a rerun takes over after 15 seconds, as [`install`](#install) does. After a `helm` command that was killed, it waits until 15 minutes after that command started.

### Undo an upgrade

`locoadm upgrade` does not downgrade. To return to an earlier version and its settings, list the revisions Helm keeps of each chart:

```sh
kubectl --context worker get secrets --namespace loco-system \
  -l owner=helm,name=loco-worker -L version,status,platform.loco.io/release
kubectl --context control-plane get secrets --namespace loco-system \
  -l owner=helm,name=loco-control-plane -L version,status,platform.loco.io/release
```

`RELEASE` is the Loco version and `VERSION` the revision. Pick the newest `superseded` revision of the version to restore. Roll the workers back with Helm 4 first, then the control plane, each to its own revision:

```sh
helm --kube-context worker rollback loco-worker REVISION --namespace loco-system
helm --kube-context control-plane rollback loco-control-plane REVISION --namespace loco-system
```

Rolling back the worker chart also restores the Placement and Build CRDs of the release it returns to. Database changes stay in place; each release keeps them compatible with the release before it. Secrets that `upgrade` changed keep their new values.

### Change settings and Secrets

Edit the values files or the files in `secrets/`, such as `api-env.yaml` for the API environment, then pass the directory to `upgrade`. It works with or without a new version:

```sh
locoadm upgrade ./loco/control-plane --kube-context control-plane
```

A chart without a values file in the directory keeps its installed values. A chart with a values file that is not installed is left out; `upgrade` ends with the `locoadm install` command that adds it. `upgrade` updates the Secrets whose files changed, prints their names and rolls out the workloads that read them. When neither the version, the settings nor the Secrets changed, it adds no Helm revision. Without a directory it changes no Secret.

Some Secrets cannot change after installation. `upgrade` stops before it changes anything when one of these differs from the cluster; put the old value back in its file:

- `openbao-seal`: OpenBao cannot unseal with another key
- `loco-clickhouse-operator` and the Secrets that hold the passwords of the users of Loco's own ClickHouse, by default `loco-clickhouse-migrator`, `loco-clickhouse-ingest` and `loco-clickhouse-reader`. The passwords of an external ClickHouse can change.

## Export recovery material

```sh
locoadm recovery export --context control-plane --namespace loco-system \
  --output ./recovery-export --recipient MATERIAL_AGE_RECIPIENT \
  --share-recipient FIRST_CUSTODIAN_AGE_RECIPIENT \
  --share-recipient SECOND_CUSTODIAN_AGE_RECIPIENT
```

Each recipient is the public half of a post-quantum [age](https://age-encryption.org) key and starts with `age1pq1`. Each custodian creates a key with `age-keygen` from age 1.4.0 or later and keeps the private half. A recipient that starts with `age1` but not `age1pq1` is refused.

Supply one distinct recipient per configured recovery share, in share order, plus a separate material recipient. Match the chart's share count. `--seal-secret` defaults to `openbao-seal`; pass an empty name for KMS or transit auto-unseal. `--init-secret` defaults to `loco-control-plane-openbao-init`.

Only ciphertext reaches the new output directory. `material.age` contains the static seal key, when selected, and generate-root token; each `share-N.age` belongs to one custodian. Source Secrets remain intact. Verify restoration before removing source material. Preserve PostgreSQL backups, OpenBao snapshots, volumes and external-service backups through their respective backup procedures.

## Install through Flux

Flux installs Loco from a Git repository and corrects drift. The repository in [`examples/gitops`](https://github.com/team-loco/loco/tree/main/examples/gitops) holds an ordinary Flux `HelmRelease` for each chart: cert-manager, Envoy Gateway, `loco-control-plane` and `loco-worker`. Each cluster runs its own Flux, version 2.10 or later.

Start your repository from the example of the version you install. `locoadm init` writes the values files and generates the Secrets:

```sh
version=X.Y.Z
curl -fsSL https://github.com/team-loco/loco/archive/refs/tags/v$version.tar.gz | tar -xz
cp -R loco-$version/examples/gitops fleet
locoadm init --output loco
cp -R loco/control-plane/. fleet/control-plane/
cp loco/worker/loco-worker.yaml fleet/worker/
```

Then edit the files in `fleet/`:

1. Set `spec.chart.spec.version` to the Loco version in `control-plane/release.yaml` and `worker/release.yaml`.
2. [Fill in the settings](#write-the-settings), and run `locoadm check fleet` until it finds nothing. Flux does not check for values you missed.
3. List each Secret you add in the `resources` of `control-plane/kustomization.yaml` or `worker/kustomization.yaml`.
4. For the [bundled PostgreSQL](#bundled-postgresql), uncomment `components` in `clusters/control-plane/infrastructure.yaml`.

The Secrets in `control-plane/secrets/` are plaintext. Encrypt them before you commit, or remove them from `control-plane/kustomization.yaml` and create the same Secrets another way, such as with External Secrets. Keep `collector-namespaces.yaml`, which holds no Secret: it creates two namespaces the control plane needs. With SOPS, uncomment `decryption` in the cluster's `loco-control-plane.yaml` or `loco-worker.yaml` under `clusters/`, and put the key in `flux-system` before you push the encrypted files.

Push the repository and bootstrap Flux on the control-plane cluster:

```sh
flux bootstrap git --context=control-plane --url=ssh://git@example.com/operator/fleet \
  --branch=main --path=clusters/control-plane --private-key-file=./deploy.key
```

Flux installs the prerequisites, then the control plane. Set up its [DNS records](#dns-records) and [sign in](#sign-in).

Bootstrap the worker's cluster the same way, with its own context and `--path=clusters/worker`. When `loco-system` exists there, register the worker. The command also creates the Secret with its join token:

```sh
locoadm cluster create --name worker --country us --subdivision ca --kube-context worker
```

To run the worker on the control plane's cluster, use `locoadm init --single-cluster --name local`, copy `loco/local/loco-worker.yaml` to `worker/` and the rest of `loco/local/` to `control-plane/`. Move `clusters/worker/loco-worker.yaml` to `clusters/control-plane/`, and register the worker once the control plane is ready.

For each further worker, copy `worker/` and `clusters/worker/` under new names and set `spec.path` in the copied `loco-worker.yaml`. Run `locoadm check fleet` before each push.

`locoadm install` and `locoadm upgrade` also take a directory of the repository, such as `fleet/control-plane`, and skip its `kustomization.yaml` and its Flux objects, such as `release.yaml`.

### Upgrade with Flux

Read the release notes, then change the version in `control-plane/release.yaml` and push. When `flux get helmreleases --all-namespaces` reports it ready, change the version of each worker. Take the prerequisites' versions in `infrastructure/` from the example of the new version; push them before the control plane's. Every cluster applies `infrastructure/`, so that push upgrades the prerequisites on all of them at once. To upgrade one cluster at a time, give each its own copy of the directory and set `spec.path` in its `clusters/` `infrastructure.yaml`.

The charts upgrade Loco's CRDs, and the example's `upgrade.crds: CreateReplace` upgrades those of Envoy Gateway and external-dns. Flux retries a failed upgrade and then rolls it back. Database migrations stay applied.

Flux upgrades a release when its values change. After a Secret changes, [restart the workloads that read it](#restart-workloads-after-a-secret-changes).

### Follow main with Flux

Every commit on `main` whose images pass CI publishes both Loco charts to the same registry at a pre-release version, such as `0.13.2-main.11520`: the next patch after the last release, then the CI run number. A later commit's charts always sort above an earlier one's. These builds are untested pre-releases: CI on a push to `main` runs only the checks the commit's files select, while a release runs every check, including the installation and upgrade tests. Set the version range in `control-plane/release.yaml` and each worker's `release.yaml`:

```yaml
chart:
  spec:
    chart: loco-control-plane
    version: ">=0.0.0-0"
```

Flux then installs the newest version and checks for a newer one at the `interval` of the `HelmRelease`. The range also matches release candidates (`-rc.N`) and releases, so a release replaces the `main` builds before it, and the next `main` build replaces the release. The control plane and the workers upgrade on their own, so a worker can run a newer build than its control plane until the control plane upgrades. Take `infrastructure/` from `main` too.

## Install the charts with other tools

`locoadm` and Flux install the same Helm charts, which Helm can also install from the directory `locoadm init` writes, once you [fill in its files](#write-the-settings). Helm does not check for `example.com` values you missed or for settings that disagree between the two charts; run [`locoadm check`](#check-the-settings) on the directory first. Loco tests installation and upgrades through `locoadm`, Flux, the commands of this section and [Argo CD](#install-through-argo-cd).

A release publishes `loco-control-plane` and `loco-worker` at its own version, with its image digests as the default values. Its `release.json` pins the other charts by digest. Every cluster needs the namespace `loco-system`, the Secrets, the Gateway API and Envoy Gateway CRDs and these charts, in this order:

| Release | Namespace | Artifact in `release.json` | Values Loco sets |
|---|---|---|---|
| `cert-manager` | `cert-manager` | `cert-manager-chart` | `crds.enabled` |
| `envoy-gateway` | `loco-system` | `gateway-chart` | the four settings in the commands below |
| `cloudnative-pg`, with `postgres.enabled` | `cnpg-system` | `cloudnative-pg-chart` | none |
| `loco-control-plane` | `loco-system` | `loco-control-plane` | none |
| `loco-worker` | `loco-system` | `loco-worker` | none |

The values files name these Secrets, all in `loco-system` unless the table says otherwise. `init` writes each one it generates under `secrets/`. To write the settings by hand, start from the [example values and Secrets](https://github.com/team-loco/loco/tree/main/examples/gitops) and replace the example credentials:

| Secret | Keys | Who sets it |
|---|---|---|
| `loco-api-env` | [Environment variables](api-environment.md) such as `DATABASE_URL`, `AUTH_ISSUERS` and `LOCO_REGISTRY_HOST` | You; `init` writes a starter |
| `openbao-seal` | `key`, 32 random bytes in base64 | `init` generates it |
| `loco-clickhouse-operator` | `username`, `password` | `init` generates it |
| `loco-clickhouse-migrator`, `loco-clickhouse-ingest`, `loco-clickhouse-reader` | `password`, and `url` with the same password | `init` generates them |
| `loco-control-plane-system-ingest-token`, one copy each in `loco-system`, `loco-obs-control-plane` and `loco-obs-control-plane-cluster` | `token`, the same 32 characters or more in every copy | `init` generates them, with both `loco-obs-` namespaces |
| `loco-agent-join-token`, on the worker's cluster | `join-token` | Registering the worker, below |
| The Secret of your [certificate solver](#configure-certificate-solvers), in `cert-manager` on each cluster that creates an issuer | As the solver names them | You |
| Push and pull Secrets of a registry with [fixed passwords](#external-registry), on the worker's cluster | `.dockerconfigjson` | You |

With Helm 4 and `jq`, work from the directory that holds `loco/`. `version` is the Loco release, `context` the cluster's kubeconfig context and `directory` the cluster's settings. For a control plane and worker on one cluster, `directory` is the one directory `init --single-cluster` writes, such as `loco/local`:

```sh
version=X.Y.Z
context=control-plane
directory=loco/control-plane
curl -fsSLO https://github.com/team-loco/loco/releases/download/v$version/release.json
chart() { jq -r --arg name "$1" '"oci://" + .artifacts[$name]' release.json; }
```

Create the namespaces and the Secrets:

```sh
kubectl --context "$context" create namespace cert-manager
kubectl --context "$context" apply -f https://raw.githubusercontent.com/team-loco/loco/v$version/manifests/namespaces/loco-system.yaml
[ -z "$(ls "$directory/secrets")" ] || kubectl --context "$context" apply -f "$directory/secrets"
```

Install cert-manager and Envoy Gateway:

```sh
helm show crds "$(chart gateway-chart)" | kubectl --context "$context" apply --server-side -f -
helm --kube-context "$context" upgrade --install cert-manager "$(chart cert-manager-chart)" \
  --namespace cert-manager --set crds.enabled=true --wait
helm --kube-context "$context" upgrade --install envoy-gateway "$(chart gateway-chart)" \
  --namespace loco-system --set crds.enabled=false \
  --set config.envoyGateway.extensionApis.enableBackend=true \
  --set config.envoyGateway.provider.type=Kubernetes \
  --set config.envoyGateway.provider.kubernetes.deploy.type=GatewayNamespace --wait
```

With the [bundled PostgreSQL](#bundled-postgresql), install its operator on the control-plane cluster:

```sh
helm --kube-context "$context" upgrade --install cloudnative-pg "$(chart cloudnative-pg-chart)" \
  --namespace cnpg-system --create-namespace --wait
```

Install the control plane:

```sh
helm --kube-context "$context" upgrade --install loco-control-plane \
  oci://ghcr.io/team-loco/loco/charts/loco-control-plane --version "$version" \
  --namespace loco-system --values "$directory/loco-control-plane.yaml" --wait=legacy --wait-for-jobs --timeout 15m
```

Without [`dns.enabled`](#dns-records), point the hostnames of the API, the dashboard, the ingest and the bundled registry at the address `kubectl --context "$context" get gateway --namespace loco-system` prints. Wait until `curl -f https://api.example.com/readyz` succeeds.

For a worker on its own cluster, set `context=worker` and `directory=loco/worker` and run the first three blocks again: the variables, the namespaces and Secrets, and cert-manager with Envoy Gateway. A worker on the control plane's cluster keeps `context` and `directory` and needs none of them again. There, `loco-worker.yaml` must set `certManager.issuer.create: false`, as `init --single-cluster` does: both charts create the ClusterIssuer `letsencrypt-prod` by default, and Helm refuses to install a chart whose objects belong to another release. The worker uses the control plane's issuer; keep `certManager.issuer.name` the same for both charts.

Register the worker to get a join token. In the dashboard, a system administrator switches on **System** in the user menu, opens **Clusters** and chooses **Add cluster**. For the first worker in a region, choose **New region** with its country and state; the region must be the `global.region` of `loco-worker.yaml`, such as `us-ca-1` for the first region in California. Save the token in the file `join-token` and create the Secret the agent reads:

```sh
kubectl --context "$context" --namespace loco-system create secret generic loco-agent-join-token \
  --from-file=join-token --dry-run=client -o yaml | kubectl --context "$context" apply -f -
```

A token works once and expires after an hour by default. If it expires before the worker connects, choose **Issue join token** in the cluster's row menu, save the new token and run the block again.

[`locoadm cluster create --kube-context`](cluster-attachment.md#register-a-worker) registers the worker and creates the Secret in one step. Then install the worker:

```sh
helm --kube-context "$context" upgrade --install loco-worker \
  oci://ghcr.io/team-loco/loco/charts/loco-worker --version "$version" \
  --namespace loco-system --values "$directory/loco-worker.yaml" --wait=legacy --timeout 15m
```

Then point the app domains at the worker and check it, as [Verify](#verify) describes.

### Upgrade with Helm

Upgrade the control plane before the workers. Set `version`, `context` and `directory` with the first block, then run the blocks above again in this order:

1. On every cluster, the block that installs cert-manager and Envoy Gateway.
2. On the control-plane cluster, the CloudNativePG block with the bundled PostgreSQL, the external-dns block below with `externalDns.enabled`, and the control-plane block.
3. On each worker cluster, the worker block.

The worker chart upgrades the Placement and Build CRDs and keeps them when it is uninstalled. A Job of the control-plane chart upgrades the CRDs of the ClickHouse operator. Helm leaves the external-dns CRDs as they are, so apply them before the control-plane block. `--force-conflicts` takes over the fields Helm set when it installed them:

```sh
helm show crds oci://ghcr.io/team-loco/loco/charts/loco-control-plane --version "$version" \
  | kubectl --context "$context" apply --server-side --force-conflicts -f -
```

### Restart workloads after a Secret changes

Pods read a Secret when they start, and only `locoadm upgrade` restarts them after one changes. With Helm or another tool, replace the changed Secret and restart the workloads that read it, such as the API after a change to `loco-api-env`. `kubectl apply` keeps a variable you removed from the file, and `kubectl replace` drops it:

```sh
kubectl --context "$context" replace -f "$directory/secrets/api-env.yaml"
kubectl --context "$context" --namespace loco-system rollout restart deployment/loco-control-plane-api
```

[Some Secrets](#change-settings-and-secrets) cannot change after installation.

## Install through Argo CD

[Argo CD](https://argo-cd.readthedocs.io) keeps a cluster in step with a Git repository and corrects drift. The [Argo CD example](https://github.com/team-loco/loco/tree/main/examples/argocd) has one Application for each chart of the [section above](#install-the-charts-with-other-tools), for a control plane and worker on one cluster. Loco tests it with Argo CD 3.6.

1. Install Argo CD in the namespace `argocd`.
2. Run `locoadm init --single-cluster --name local`, [fill in its files](#write-the-settings), and run `locoadm check loco` until it finds nothing. Run it again before each push.
3. Create the namespaces and the Secrets with the [first two blocks](#install-the-charts-with-other-tools) of the section above and `directory=loco/local`.
4. In your Git repository, commit `root.yaml` and `apps/` from the example with `loco/local/loco-control-plane.yaml` and `loco/local/loco-worker.yaml`. Replace the repository address and `X.Y.Z`, the Loco version. Keep `loco/local/secrets/` out of Git, or encrypt it with a tool of yours.
5. For a private repository, [give Argo CD access to it](https://argo-cd.readthedocs.io/en/stable/user-guide/private-repositories/).

Apply the root Application, which creates the others:

```sh
kubectl --context "$context" apply -f root.yaml
```

The Applications sync at the same time. One that needs another chart's CRDs fails and retries until they exist. Argo CD reports the control plane Healthy once the cluster serves CPU metrics to its HorizontalPodAutoscalers. The worker chart installs metrics-server; a control plane on its own cluster needs one too, or `autoscaling.enabled: false` for its gateway and ingest proxy.

Point the hostnames of the control plane at its gateway, then register the worker and create its join token as [above](#install-the-charts-with-other-tools). The `loco-worker` Application stays Progressing or Degraded until the Secret exists.

For a worker on its own cluster, [add the cluster to Argo CD](https://argo-cd.readthedocs.io/en/stable/operator-manual/declarative-setup/#clusters). Then add Applications for cert-manager, Envoy Gateway and `loco-worker` with that cluster as their `destination` and their own `metadata.name`, and set `helm.releaseName` to the release names of the table above. With the [bundled PostgreSQL](#bundled-postgresql), add an Application for the chart `cloudnative-pg` in the namespace `cnpg-system`, at the version in [`examples/gitops/infrastructure/cloudnative-pg`](https://github.com/team-loco/loco/tree/main/examples/gitops/infrastructure/cloudnative-pg) of your Loco release.

### Upgrade with Argo CD

1. Set `targetRevision` in `apps/cert-manager.yaml` and `apps/envoy-gateway.yaml` to the versions in the example of the new release. Do the same for the cert-manager and Envoy Gateway Applications of a separate worker. An Application for `cloudnative-pg` takes its version from `examples/gitops/infrastructure/cloudnative-pg` of that release.
2. Set the first `targetRevision` in `apps/loco-control-plane.yaml` to the new version and commit. Wait until Argo CD reports the Application Synced and Healthy.
3. Do the same in `apps/loco-worker.yaml`, and then in the Application of each separate worker.

When a new version removes a resource, the sync waits until you [approve the deletion](#approve-deletions-in-argo-cd).

Edit a values file and commit to change a setting.

Argo CD does not apply the files in `secrets/`. After a change there, [restart the workloads that read them](#restart-workloads-after-a-secret-changes).

### Follow main with Argo CD

The [`main` builds](#follow-main-with-flux) of the Loco charts are untested pre-releases in the same registry. To follow them, set the first `targetRevision` in `apps/loco-control-plane.yaml` and `apps/loco-worker.yaml` to `">=0.0.0-0"`. Argo CD then syncs the newest version. The range also matches release candidates (`-rc.N`) and releases. Take the versions of cert-manager and Envoy Gateway from the example on `main`.

### Approve deletions in Argo CD

A commit can remove a resource from a chart, for example by setting `postgres.enabled: false`. The two Loco Applications set `Prune=confirm`: Argo CD then deletes nothing until you approve, and `kubectl describe` shows what the sync waits for:

```sh
kubectl --context "$context" --namespace argocd describe application loco-worker
```

An approval deletes everything that sync removes, including what Helm keeps: the bundled PostgreSQL cluster with its database, the volume of the bundled registry, the namespaces of builds and collectors, and Loco's CRDs. Approve in the dashboard, with `argocd app confirm-deletion loco-worker`, or with:

```sh
kubectl --context "$context" --namespace argocd annotate application loco-worker --overwrite \
  argocd.argoproj.io/deletion-approved="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
```

While a sync waits, Argo CD applies no later commit to that Application. To keep the resources, end the sync with `argocd app terminate-op loco-worker` and revert the commit.

Deleting one of these Applications together with its resources waits for the same approval. It leaves in place what Helm keeps.
