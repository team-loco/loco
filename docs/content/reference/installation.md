---
title: "Installation"
---

A Loco installation uses Flux to reconcile a versioned platform bundle and an operator repository containing cluster values and operator-delivered Secrets. The operator supplies the cluster network, and PostgreSQL unless the bundle runs it on CloudNativePG.

## Prepare infrastructure

Provide Kubernetes with its CNI, PostgreSQL or a StorageClass for the [bundled PostgreSQL](#bundled-postgresql), an OIDC provider, an S3-compatible source bucket, a registry or a volume or bucket for the [bundled registry](#bundled-registry), and DNS. Builds fail unless the CNI enforces Kubernetes NetworkPolicy. Allow the cluster to pull the platform charts, images and OCI artifacts. The [GitOps example](https://github.com/team-loco/loco/tree/main/examples/gitops) documents the minimum Flux version and the input Secrets.

Each cluster runs its own Flux and reads its own directory. The control plane uses `./control-plane`, a worker uses `./worker`, and a single-cluster installation uses `./all`. Keep the staging and production installations of Loco on separate clusters. A team’s user environments can share worker clusters within one installation.

### Register the dashboard with your identity provider

Register an OpenID Connect client for authorization code with PKCE. Set `WEB_URL` to the dashboard origin, such as `https://app.example.com`, and register that origin followed by `/auth/callback` as the redirect URI. Use a provider that verifies administrator email addresses.

Set `web.clientId` on the dashboard issuer in the API environment Secret's `AUTH_ISSUERS` entry. A public PKCE client can use its existing registration if the provider allows a server to exchange the code. For a confidential client, also set `web.clientSecret` in the Secret.

- **Microsoft Entra ID.** Move the existing callback URI from **Single-page application** to **Web** in the app registration, then set `web.clientSecret`. Use the tenant-specific issuer. [Microsoft authorization code flow](https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow)
- **Google.** Use a **Web application** client and set `web.clientSecret`. [Google OpenID Connect setup](https://developers.google.com/identity/openid-connect/openid-connect)

The API exchanges the sign-in code and sets Loco session cookies. The control-plane chart routes dashboard RPCs through `/api` on the dashboard origin.

## Scaffold the repository

Supply a published bundle digest and an environment file containing operator-supplied API credentials:

```sh
locoadm init --output ./fleet \
  --api https://api.example.com --web https://app.example.com \
  --domain apps.example.com --region us-ca-1 --admin admin@example.com \
  --bundle oci://ghcr.io/team-loco/loco/platform@sha256:BUNDLE_DIGEST \
  --api-env-file ./api.env
```

To deploy from GitHub, run `locoadm github-app create` first and add the lines of the file it writes to `./api.env`; see [GitHub](api-environment.md#github).

`--domain` is the app domain services are named under. `--region` is the worker's region code. It also becomes the control plane's `platformTelemetry.region`, which [platform telemetry](../operations/platform-telemetry.md) requires; platform telemetry is on by default. For a control plane and worker on one cluster, add `--single-cluster --name local`. Bootstrap Flux against `clusters/local/`; the combined base selects `./all` and supplies both releases’ values. Each release runs its own collectors; see [platform telemetry](../operations/platform-telemetry.md#configure-it).

`init` generates a static OpenBao seal key and writes it and the API environment as plaintext Secret files with mode `0600`. Encrypt these files before committing, or deliver the named Secrets through External Secrets. Core has no SOPS dependency; the generated README documents operator-managed encryption and Flux decryption. Join tokens are applied directly to worker clusters. Review the generated values and supply storage, database, OIDC, registry and DNS credentials, and the [certificate solvers](#configure-certificate-solvers), before reconciliation. Chart defaults define shared settings; each cluster overrides them in `values/`.

The repository has `releases/control-plane.yaml`, staging and production worker cohorts, and shared role defaults under `bases/`, and one directory under `clusters/` per cluster. Each cluster kustomization selects exactly one release cohort file, references a role base and provides a small values file with endpoints, domains, administrator and region settings. Staging can follow stable releases through a semver range. Production pins an exact bundle digest.

### Bundled PostgreSQL

`--postgres` runs the API database on a CloudNativePG cluster in the control-plane namespace instead of an operator-supplied `DATABASE_URL`. It adds the Flux Kustomization `loco-postgres` to `bases/control-plane/loco.yaml`, which applies the bundle's `./postgres-operator` entry point: the CloudNativePG operator in `cnpg-system`. `loco-cluster-config` then waits for `loco-postgres-operator`, so the control-plane release starts after the operator's CRDs and webhooks exist. It also sets `postgres.enabled: true` in the control-plane base values. Leave `DATABASE_URL` out of the API environment file; the API reads it from the cluster's `loco-control-plane-postgres-app` Secret.

The cluster runs two instances on 10Gi volumes of the default StorageClass. Set `postgres.instances`, `postgres.storage` and `postgres.resources` in the control-plane values to change them. The bundled PostgreSQL has no backups yet; back it up yourself, for example with `pg_dump`. The [control-plane chart README](https://github.com/team-loco/loco/blob/main/charts/loco-control-plane/README.md#bundled-postgresql) describes extra databases for other services. Without `--postgres`, add the same Kustomization, dependency and value to an existing repository to switch to the bundled database; the new database starts empty.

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

### Bundled registry

`--registry registry.example.com` runs a zot registry for build images in the control plane, served at that hostname through the control-plane Gateway on a listener with its own certificate. It sets `registry.enabled` and `registry.hostname` in the control-plane cluster values and the registry hostname in `api.registry.service` and the worker's `LOCO_REGISTRY_HOST`. The control-plane base already sets `api.registry.auth: token`, and the worker base `registry.auth: token`, which the bundled registry requires: workers and builds get short-lived tokens from the API, and no registry password exists. Leave `LOCO_REGISTRY_USERNAME` and `LOCO_REGISTRY_PASSWORD` out of the API environment file. Point the hostname's DNS at the control-plane Gateway, which [DNS records](#dns-records) does for you, and add it to the DNS-01 solver's zone. Images go to a 50Gi volume of the default StorageClass; for an S3-compatible bucket, set `registry.storage.type: s3` and `registry.storage.s3` as the [control-plane chart README](https://github.com/team-loco/loco/blob/main/charts/loco-control-plane/README.md#bundled-registry) describes.

### Bucket object store

Buckets live in one RustFS pool on each worker that runs applications. The pool is off by default; set `objectStore.enabled: true` in the worker values to run it. A worker without it refuses bucket placements with a configuration error. The agent reports whether the pool runs, and the API refuses a bucket in a region whose cluster runs none: the error reads "the region's cluster runs no object store to hold buckets". Setting it back to `false` blocks the delete of every bucket placement created while it ran: the placement stays with a configuration error until the pool runs again, and the controller then deletes the bucket, its objects and its keys. Removing the placement's `loco.io/bucket-cleanup` finalizer by hand ends the delete at once and leaves them in the pool's volumes. Each bucket is served at `<bucket>.s3.<region>.<app domain>`, by virtual-hosted addressing only: `s3.<region>.<app domain>` itself has no certificate or route, so path-style requests are not served. `<region>` is the worker's `global.region`, which must then be a single DNS label such as `us-ca-1`. The chart adds a Gateway HTTPS listener and a Certificate for `*.s3.<region>.<app domain>` for each app domain, so the DNS-01 solver issues one more wildcard; with `certManager.existingTLSSecret`, set `objectStore.existingTLSSecret` to a Secret in the worker's namespace whose certificate covers those names. Point `*.s3.<region>.<app domain>` at the worker gateway, as for the application wildcard; with [DNS records](#dns-records) on, the control plane publishes it.

`objectStore.nodes` sets the pool's pods and `objectStore.disksPerNode`, `objectStore.diskSize` and `objectStore.storageClassName` each pod's disks; every disk is its own volume, and RustFS refuses two disks on one device. The default, four pods with one disk each, keeps reading and writing with one pod down; a pool of more than one pod needs that many nodes, one pod on each. One pod needs at least two disks, which suits small installs: RustFS runs one disk alone only as a plain path that can never gain a second pool, so the chart refuses that layout. Every restart of a one-pod pool is a full outage, which grows with the bucket count while RustFS loads every bucket's keys (about 45 seconds at 11,000 buckets). Every pool renders in the URL form, so an operator can grow it by appending a second pool to its `RUSTFS_VOLUMES`. On kind, where every volume is a directory on one disk, set `objectStore.allowSharedDevice: true`; it turns off RustFS's check that each disk is its own device. The controller generates the pool's root keys and an IAM master key, which encrypts every bucket's secret keys on the pool's volumes, into the Secret `loco-object-store-root` in the worker's namespace; they never leave the cluster, and the volumes and that Secret stay when the chart is removed. Back that Secret up with the cluster: without its master key, the pool cannot read any bucket's keys. A multipart upload left unfinished for a day is deleted, by each bucket's lifecycle rule and by the pool's own sweep (`objectStore.staleUploadsExpiry`, checked every `objectStore.staleUploadsCleanupInterval`). Until then its parts count toward no bucket's size, so watch the pool's disk usage. Buckets carry no RustFS quota: every `objectStore.usageInterval` (5 minutes) the controller reads every bucket's size from the pool in one call, swaps the policy of a bucket at or over its limit for one that allows reading, listing and deleting only, and restores the full policy once the bucket is back under. RustFS publishes sizes at the end of each pass of its scanner, which takes about a minute on a small pool and 10 minutes at 10,000 buckets, so a bucket can pass its limit by what it writes in one interval plus one pass. One pool enforces limits for about 10,000 buckets, with up to about 15 minutes of writes past a limit at that size; larger pools are not supported. Sizes older than twice the longest pass the controller has seen, and at least 30 minutes, change no bucket, and the controller logs a warning and counts the read in `loco_controller_bucket_usage_reads_total{result="stale"}`. Each read times out after 10 seconds, like every other call the controller makes to the pool; RustFS 1.0.7 answered it in 264 to 346 ms at 10,000 buckets. RustFS serves some paths itself before any bucket, and the gateway answers 404 for the ones that are not S3: an object whose key starts with `rustfs/admin`, `minio/admin`, `rustfs/rpc`, `node_service.NodeService`, `rustfs/console`, `profile`, `iceberg/v1` or `_iceberg/v1`, followed by `/` or nothing, cannot be reached through the gateway. RustFS also answers `health`, `minio/health`, `version`, `license`, `favicon.ico` and the Apple touch icons itself, so objects with those keys are out of reach too. The gateway's access logs of bucket requests carry the bucket name as `loco.resource.id`, no workspace, and signed URL credentials replaced with `REDACTED`.

### Configure certificate solvers

Both charts create a Let's Encrypt ACME ClusterIssuer by default and fail to render until `certManager.issuer.solvers` holds cert-manager's [solver list](https://cert-manager.io/docs/configuration/acme/#solvers). Loco assumes no DNS provider. The worker Certificate covers wildcard names, which ACME issues only through DNS-01, so configure a DNS-01 solver for your DNS provider. The generated values set `solvers: []`, and both charts refuse to render until you replace it with your provider's solver, as in this Cloudflare example:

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

The charts create no solver credentials. Deliver any Secret a solver references to the `cert-manager` namespace with the other cluster Secrets. To skip ACME, set `certManager.issuer.create: false` with the `name` and `kind` of an existing issuer, or serve your own TLS Secret with the worker's `certManager.existingTLSSecret` or the control plane's `gateway.tlsSecretName`. The control plane serves `gateway.tlsSecretName` on every Gateway listener, which limits a Gateway with more than one listener to HTTP/1.1; worker agents need HTTP/2 to the API, so use cert-manager there.

With cert-manager, the control plane issues one Certificate per Gateway hostname. Upgrading from chart 0.12.21 or earlier leaves the shared Certificate's Secret `<release>-tls` in `gatewayNamespace`; nothing reads it, and `kubectl -n <gatewayNamespace> delete secret <release>-tls` removes it. Each listener serves no HTTPS until cert-manager issues its new Certificate.

### DNS records

The control plane can publish every DNS record Loco needs, so no worker runs external-dns. Workers still solve their certificates' DNS-01 challenges with the [solver credentials](#configure-certificate-solvers). Set `dns.enabled: true` and `dns.domains` in the control-plane values, and `externalDns.enabled: true` with your provider's [external-dns settings](https://github.com/kubernetes-sigs/external-dns/tree/master/charts/external-dns) to install external-dns beside the control plane:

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
- `*.s3.<region>.<app domain>` points at the region's first worker that runs the [bucket object store](#bucket-object-store), the only workers that hold buckets.

"First" is the order in which deploys pick a region's worker, oldest first, among the workers that run applications on `LOCO_TARGET_PLATFORM`. Workers that are serving, neither paused nor silent for three heartbeat intervals, come first. A name no serving worker claims stays with the newest worker that is not removed and still reports it, so a paused or silent worker keeps its records until a serving worker takes them, and a record goes away only when every worker that reports its domain is removed. A run that finds no record to publish while Loco's objects exist changes nothing and logs a warning. Deploys also skip a worker that reports itself unhealthy; the records stay on it, so one unhealthy heartbeat moves no record.

A gateway hostname, such as a cloud load balancer's, gets a CNAME, and the worker's IPs beside it get none; IP addresses alone get A and AAAA records. A hostname that is no DNS name and loopback, link-local, unspecified and multicast addresses get no record. A worker publishes no record until its Gateway has an address. When the agent cannot read its Gateway, it reports the last address and domains it read, or, before its first read, tells the API to keep the ones it has. The API trusts a worker's agent for the app domains it reports inside `dns.domains`. When several workers serve one app domain, only the first gets its wildcard, so apps placed only on the others are unreachable at their app hostnames.

The external-dns the chart installs reads Services and `DNSEndpoint` objects and keeps ownership in TXT records. With `policy: sync` it deletes a record it owns once no source declares it, such as the A record a CNAME replaces or the wildcard of a domain whose workers are all removed, and never changes or deletes a record another owner holds. Before switching from another external-dns, keep its `txtOwnerId`, `txtPrefix` and `--txt-wildcard-replacement`, and add `--migrate-from-txt-owner=<old owner ID>` to `externalDns.extraArgs` to take over a second owner's records, or delete that owner's TXT records for the names Loco now publishes. Leave the A and CNAME records in place; deleting one drops its traffic until external-dns creates it again. Without `externalDns.enabled`, run your own external-dns with the `crd` and `service` sources and access to `DNSEndpoint` objects in the control plane's namespace. Without `dns.enabled`, point the records at the gateways yourself, as [Upgrade and verify](#upgrade-and-verify) describes.

## Bootstrap Flux

Each cluster needs Flux 2.10 or later. Bootstrap Flux against the cluster's directory with your Git host's supported authentication. For example:

```sh
flux bootstrap git --url=ssh://git@example.com/operator/fleet \
  --branch=main --path=clusters/control-plane --private-key-file=./deploy.key
```

Use a different deploy key on each cluster. If you choose SOPS, install it through your own tooling, encrypt the Secret files, configure `spec.decryption` on `loco-cluster-config`, and provision the cluster key in `flux-system` before reconciliation. Keep an offline recipient for recovery. External Secrets can supply the same named Secrets without Flux decryption.

The bundle supplies namespaces and the reconciler service account. Its namespace layer runs first; the operator's `loco-cluster-config` applies Secrets and optional issuers. Namespaces and CRDs are never pruned. Infrastructure installs cert-manager and an independent gateway release. The opt-in `./postgres-operator` entry point installs the CloudNativePG operator after the namespaces. Control-plane and worker releases wait for infrastructure and cluster configuration.

Each HelmRelease reads an optional `<release>-base-values` ConfigMap before an optional `<release>-values` ConfigMap and `<release>-secrets` Secret in `flux-system`, with a `values.yaml` key. Standalone credential Secrets live in the workload namespace and are referenced by name. Image digests remain pinned inside the bundle. The control-plane chart renders ClickHouse credential Secrets, reads existing data through Helm `lookup`, and retains those Secrets on uninstall. OpenBao initialization and auto-unseal run through chart Jobs.

## Sign in and enroll workers

```sh
locoadm login --api https://api.example.com --web https://app.example.com
locoadm status
```

Sign in with a verified email listed in `api.systemAdmins` to claim the first system administrator; `api.systemReaders` lists the emails that claim [system read](../operations/self-hosting.md#installation-roles). `--device` supports approval from another machine and copies the displayed code to the clipboard in terminals that support OSC 52. `loco` and `locoadm` share the resulting session.

Bootstrap each worker’s Flux against its directory first. Once the bundle creates `loco-system`, register the worker and deliver its one-time join-token Secret directly:

```sh
locoadm cluster create --name worker-staging --country us --subdivision ca --kube-context worker-staging
```

Keep the join token out of Git. The default one-hour TTL covers immediate application. `--kube-context` applies the Secret through the Kubernetes client and prints only a confirmation. The agent waits for the mounted token, enrolls once and stores its identity in the cluster.  [Cluster enrollment](cluster-attachment.md) describes token renewal and enrollment status.

For fully unattended installation, an encrypted join-token file in the worker configuration is an option. Set a longer `--ttl`, encrypt it with operator tooling and configure Flux decryption; remove the spent file after enrollment.

## Upgrade and verify

Bump the control-plane cohort's bundle digest, wait for Flux readiness, then update staging workers and production workers. The API supports agents at its own minor version and the preceding minor; workers must not run ahead of the API. `locoadm status` reports enrollment, heartbeats, version skew and unclaimed administrators from the API.

Revert the cohort pin to roll back platform software. Database migrations retain compatibility through a rollout; reverting a bundle does not roll back the database. Flux corrects drift and retries or rolls back failed chart upgrades.

Read the worker gateway’s load balancer address from Kubernetes or its provider:

```sh
kubectl --context worker-staging get gateway -n loco-system
```

With [DNS records](#dns-records) on, the control plane publishes the application wildcard, such as `*.apps.example.com`, and with the [bucket object store](#bucket-object-store) the bucket wildcard, such as `*.s3.us-ca-1.apps.example.com`, once the worker reports that address. Otherwise point both at it yourself. Wait for trusted application certificates. Verify an authorized environment on a worker that runs applications and builds:

```sh
locoadm verify --worker worker-staging --environment ENVIRONMENT_UUID
```

The worker must be the cluster that deploys from the environment land on in its region. With `LOCO_TOKEN` and `LOCO_HOST` set, `locoadm verify` runs as that API token. The token needs the `read`, `write` and `admin` scopes on the organization or workspace that owns the environment, since verify deletes its probe resource afterwards, and no system scope.

Verification builds disposable source, delivers a random secret, checks HTTPS and queries its logs. `--ca-file PATH` supplies a private CA for application checks. API and source-upload requests use system certificate roots. The command removes its disposable resource after success or failure; a process crash can leave a `verify-<UUID>` resource to remove.

## Export recovery material

```sh
locoadm recovery export --context control-plane --namespace loco-system \
  --output ./recovery-export --recipient MATERIAL_AGE_RECIPIENT \
  --share-recipient FIRST_CUSTODIAN_AGE_RECIPIENT \
  --share-recipient SECOND_CUSTODIAN_AGE_RECIPIENT
```

Supply one distinct recipient per configured recovery share, in share order, plus a separate material recipient. Match the chart's share count. `--seal-secret` defaults to `openbao-seal`; pass an empty name for KMS or transit auto-unseal. `--init-secret` defaults to `loco-control-plane-openbao-init`.

Only ciphertext reaches the new output directory. `material.age` contains the static seal key, when selected, and generate-root token; each `share-N.age` belongs to one custodian. Source Secrets remain intact. Verify restoration before removing source material. Preserve PostgreSQL backups, OpenBao snapshots, volumes and external-service backups through their respective backup procedures.
