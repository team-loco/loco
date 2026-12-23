---
title: "Self-hosting"
---

Self-hosting runs Loco's control plane and worker software on operator-managed Kubernetes clusters through Flux. Operators own infrastructure, credentials, release pins and backups.

## Components

| Component | Responsibility |
| --- | --- |
| API and dashboard | Platform state, authentication and application management |
| PostgreSQL | Platform database, operator-supplied or a bundled CloudNativePG cluster |
| OpenBao | Application encryption and telemetry signing; managed or external |
| ClickHouse and observability proxy | Telemetry storage and ingest; managed or external |
| Agent and controllers | Apply applications and builds on workers |
| Gateway and cert-manager | Routing and certificates |
| Flux | Reconcile the versioned platform bundle and per-cluster configuration |

The control-plane chart is `charts/loco-control-plane`; the worker chart is `charts/loco-worker`. The platform bundle pins charts, CRDs and images by digest. Use its `./control-plane`, `./worker` or `./all` entry point, and add `./postgres-operator` for the bundled PostgreSQL. Customer workloads continue through the API, agent and `Placement` resources.

## Supported browsers

The dashboard supports Chrome and Edge 123, Safari 17.5, Firefox 128 and newer versions.

## Application worker requirements

Application workers require Kubernetes 1.35 or newer and support for [pod user namespaces](https://kubernetes.io/docs/concepts/workloads/pods/user-namespaces/). Use Linux with idmapped mount support on the kubelet and pod volume filesystems (normally Linux 6.3 or newer), a compatible OCI runtime such as runc 1.2 or newer, and containerd 2.0 or newer or CRI-O 1.25 or newer.

Every application pod requests `hostUsers: false`. A worker without support fails to start the pod; Loco never falls back to running it in the host user namespace. User namespaces share the node kernel and do not provide a virtual machine boundary between tenants.

## Installation inputs

Provide Kubernetes and its CNI, PostgreSQL, OIDC, an S3-compatible source bucket, a registry and DNS. The bundle can run PostgreSQL instead: `locoadm init --flux --postgres` installs the CloudNativePG operator and sets the control-plane value `postgres.enabled`, which runs a two-instance cluster for the API on the default StorageClass, with optional PgBouncer transaction pooling. It has no backups yet; see [bundled PostgreSQL](../reference/installation.md#bundled-postgresql). `locoadm init --flux --registry HOST` runs a zot registry in the control plane at that hostname, in Loco's token mode, on a volume or an S3-compatible bucket; see [bundled registry](../reference/installation.md#bundled-registry). Platform staging and production use separate clusters. User environments, such as a team’s staging and production, can share the installation’s worker clusters. A single-cluster installation can host one control plane and one worker. Use `locoadm init --flux --single-cluster --name local` to generate its `clusters/local/` directory and combined bundle entry point.

PgBouncer is enabled by default with bundled PostgreSQL; set `postgres.pooler.enabled: false` to disable the bundled pooler. External PostgreSQL connects directly unless `DATABASE_POOL_ADDRESS` is set. Startup migrations, notification listeners and the records of system elevation reaches remain direct in both cases. See [PostgreSQL connection pooling](../reference/installation.md#postgresql-connection-pooling) for configuration examples.

Follow the [installation guide](../reference/installation.md) to scaffold the operator repository, review chart values, configure [certificate solvers](../reference/installation.md#configure-certificate-solvers) for your DNS provider, encrypt Secrets and bootstrap Flux. Each cluster has its own Git directory referencing a shared role base in `bases/` and exactly one cohort file from `releases/`. Shared values merge before per-cluster overrides. `locoadm` emits plaintext Secret manifests; operators choose encryption or external Secret delivery. With SOPS, configure Flux decryption and keep an offline recipient for recovery. Credential Secrets are referenced by name. Join tokens are one-time bootstrap material: bootstrap the worker’s Flux first, then run `locoadm cluster create --country CC --subdivision SUB --kube-context WORKER` with the default one-hour TTL. It creates the worker's region from the country and state or province and prints the region code the worker chart's `global.region` holds; see [regions](../reference/regions.md). The command writes the Secret directly and prints only a confirmation. An encrypted token in Git is an option for fully unattended installation. Chart values expose API limits, service defaults, retention and join-token lifetimes; `values.schema.json` validates their types and supported forms. The API validates configuration at startup. The worker chart's `global.domain.apps` lists the app domains services are named under; the worker's Gateway serves `*.<app domain>` for each. After the first `locoadm cluster create`, set the control-plane value `defaultRegion` to the region code it prints; see [regions](../reference/regions.md#default-region). Set `api.env.LOCO_TARGET_PLATFORM` to `linux/arm64` for ARM applications, or retain the `linux/amd64` default. The target applies across deployment regions. Each destination must report matching worker nodes, and source builds run on native nodes for that target. Existing build and deployment snapshots retain their target; rebuild source images before deploying them under a changed target.

Source builds pull the base images of a Dockerfile from their registries. To pull them through a registry mirror, such as a pull-through cache for Docker Hub, set the `loco-worker` value `builds.buildkitdConfig` to a [BuildKit `buildkitd.toml`](https://github.com/moby/buildkit/blob/master/docs/buildkitd.toml.md) and add the mirror's address and port to `builds.privateEgress` when it is on a private network:

```yaml
builds:
  buildkitdConfig: |
    [registry."docker.io"]
      mirrors = ["registry-cache.internal:5000"]
  privateEgress:
    - cidr: 10.0.12.7/32
      port: 5000
```

A source service without a Dockerfile builds with Railpack, which needs internet access from the build pod: its prepare step downloads mise from the mise releases while Railpack writes the build plan, and BuildKit pulls the Railpack frontend and the builder and runtime images the plan names from `ghcr.io`. The `loco-worker` value `builds.railpackImage` pins the Railpack release by digest. The prepare step runs the `railpack` CLI from that image and BuildKit loads the same digest as the frontend, so both move together. The prepare step has the same internet egress as the rest of the build pod while it reads the app's source.

The plan Railpack writes names more images by tag, and BuildKit resolves those tags when the build runs. Railpack has no setting that replaces these images or pins them by digest: the builder and runtime tags carry the mise version compiled into the Railpack release, which is `core/mise/version.txt` at the release's tag in the [Railpack repository](https://github.com/railwayapp/railpack). Railpack `v0.46.2` names:

| Image | Pulled for |
| --- | --- |
| `ghcr.io/railwayapp/railpack-builder:mise-2026.12.12` | the steps that install tools with mise |
| `ghcr.io/railwayapp/railpack-runtime:mise-2026.12.12` | the base of the final image, unless the app's `railpack.json` sets `deploy.base` |
| `dunglas/frankenphp:php<version>-trixie` and `composer:latest` | PHP apps |

An app's `railpack.json` can name further images. To list the images one app's plan names, run the pinned `railpack` CLI on its source, with the tag from your `builds.railpackImage.tag`:

```sh
docker run --rm -v "$PWD:/app:ro" -e HOME=/tmp --entrypoint /railpack \
  ghcr.io/railwayapp/railpack-frontend:<builds.railpackImage.tag> \
  plan /app | jq -r '.. | .image? // empty' | sort -u
```

To hold these images fixed, copy each one under the same path and tag into a registry you control, for example `registry-cache.internal:5000/railwayapp/railpack-builder:mise-2026.12.12`, and list that registry as a mirror of `ghcr.io` (and of `docker.io` for the PHP images, as above):

```yaml
builds:
  buildkitdConfig: |
    [registry."ghcr.io"]
      mirrors = ["registry-cache.internal:5000"]
```

BuildKit tries the mirror first and falls back to `ghcr.io` when the mirror lacks an image. A mirror does not make Railpack builds work offline: the prepare step downloads mise, and the build steps download the app's language runtimes with mise.

`locoadm init` generates the ClickHouse credentials and the system ingest token as Secrets, and the control-plane chart references them by name. OpenBao supports static, KMS or transit auto-unseal. Keep the seal material, recovery shares and snapshots under separate backup and custody procedures. External ClickHouse and OpenBao remain supported through their chart settings.

The worker chart enables branded application error pages when `env.CONTROL_PLANE_URL` uses HTTPS and the API certificate is trusted by Envoy's system roots. Upgrade the control plane before enabling the worker fallback.

## Installation roles

An installation role applies to the whole installation rather than one organization. There are two:

| Role | Grants |
| --- | --- |
| System read | Call the read-only installation RPCs: list organizations, clusters, regions, users and installation roles, and stream every event. While [elevated](#elevation), also read every organization, workspace and resource as a `read` member would. It allows no change; a change the user's own organization, workspace or resource grants do not allow answers `PermissionDenied`. |
| System admin | Everything system read grants, plus the installation's administration: register and manage clusters, grant and revoke installation roles, suspend organizations and users, set organization limits and rewrap secret keys. While elevated, also change every organization, workspace and resource (rename an organization, create workspaces, delete resources). |

Set verified email addresses in `api.systemAdmins` and `api.systemReaders`. Their first sign-in claims the listed role, including under closed signup. An email in both lists fails the API's startup:

```sh
locoadm login --api https://api.example.com --web https://app.example.com
locoadm admin list
```

Configure the dashboard issuer and callback in the control-plane values and referenced Secret. `locoadm login --device` supports browser approval on another machine. [Dashboard identity provider setup](../reference/installation.md#register-the-dashboard-with-your-identity-provider)

For a separately hosted dashboard, forward `/api` on the dashboard origin to the control-plane API and strip the prefix. If the browser connects directly to an API on a sibling host, serve both hosts over HTTPS, allow the dashboard origin for API CORS and add the API origin to the dashboard's `connect-src` policy. Dashboard and API hosts on different sites cannot use the session cookies.

A system admin grants a role with `locoadm admin grant USER_UUID --role read|admin` (`admin` by default), changes it by granting the other role, and removes it with `revoke USER_UUID`. A user holds the higher of their configured and granted roles. A configured role changes only through the configuration: revoking it, or granting less than it, fails with `FailedPrecondition`. A grant or revoke that would leave the installation without a system admin fails with `FailedPrecondition`. `locoadm admin list` shows each user's name, last active time, configured and granted role and the configured emails nobody has claimed (the last active time is the last recorded session activity, `—` for a user with no session); `locoadm status` lists the unclaimed admin emails. [Cluster enrollment](../reference/cluster-attachment.md) describes worker registration and join-token Secret delivery.

### Elevation

An installation role reaches into an organization's data (its workspaces, resources, deployments, logs, metrics and traces) only while its holder is elevated. Without an elevation, such a call answers `PermissionDenied` with the reason `ELEVATION_REQUIRED`; the installation RPCs above, and anything the user's own organization, workspace or resource grants allow, need none.

```sh
locoadm elevate --reason "incident 42" --for 30m
locoadm elevate status
locoadm elevate end
```

`SystemRoleService.StartSystemElevation` takes a reason of up to 500 characters that is not only whitespace and a duration from 1 minute to 8 hours, 1 hour by default. An elevation belongs to the user, so the dashboard and every CLI session of theirs share it; starting a second while one runs fails with `AlreadyExists`, and `EndSystemElevation` ends it early. In the dashboard, a system reader or admin elevates from **Elevate** in the System area's top bar, choosing 15 minutes, 1 hour, 4 hours or 8 hours, and the top bar shows the time left and an **End** button while it lasts. Without an elevation, an organization's pages show an **Elevate** prompt in place of its data, and an organization's System page still names it and offers **Suspend** or **Resume**. An open stream stops when the elevation ends. Only a signed-in user elevates: an API token with an installation role keeps the installation RPCs but never reaches an organization's data, and an elevated user cannot create an API token whose owner or scopes only the elevation reaches. Revoking a user's installation role, or removing their email from the configured roles, ends their elevation.

Starting and ending an elevation are installation audit records, `system_elevation.started` and `system_elevation.ended`, with the elevation ID, reason and end time. The first time an elevation reaches an organization, that organization's own audit log gets one `org.operator_accessed` record, marked `acted_as_operator`, naming the user, the elevation's reason and end time and the RPC that reached it; later reads in the same elevation add none.

`OrgService.ListOrgs` lists every organization in the installation, whether or not the caller belongs to it, and answers `PermissionDenied` to anyone without system read. Each entry carries the organization's name, ID, suspension and reason, owners (its admins, by name and email), member, workspace and resource counts and creation time. `query` matches names, IDs and owner emails ignoring case, `state` keeps active or suspended organizations, `order_by` sorts by name or creation time (newest first by default), and `include_total_count` sets `total_count`, exact up to 10,000. `locoadm org list [--query TEXT] [--state active|suspended]` prints the same as a table.

### Installation audit log

`AuditService.ListAudit` without an `org_id` lists the audit records of every organization and the installation's own, newest first, with the same filters, paging and total count as an organization's [audit log](audit-log.md). It needs system admin. `org_id` narrows it to one organization, and `installation_only` keeps the records that belong to no organization. `StreamAudit` follows the same records live. `locoadm audit` calls `ListAudit` and prints a table; `--org ORG_UUID`, `--installation-only`, `--action` (repeatable), `--actor-id`, `--actor-type` and `--limit` (default 100) select records.

Account creation, updates and deletion, session revocation, CLI sign-in, cluster registration, creation, join-token issue, pause, resume, removal and restore, user suspension and reinstatement, installation role claims, grants and revokes, and elevation starts and ends are audit records with no organization. Organization members never see them.

A record in an organization carries `acted_as_operator` when authorizing the request requires installation authority. An installation admin who belongs to the organization is marked when suspending it, but stays unmarked when every check in the request passes on their organization, workspace or resource grants. If any check needs installation authority, every audit record the request writes is marked. The decision precedes role changes and remains set across later permission checks and principal refreshes in the request. The organization's own audit log lists it, and `locoadm audit` labels the principal "Loco admin". API tokens use the same authorization decision.

Only an organization's admins and installation admins read audit records, with each record's client address and user agent; installation readers read none. The cluster page links installation admins to the cluster's audit records.

## Health endpoints

The API serves these unauthenticated endpoints.

| Path | Answers | Use |
| --- | --- | --- |
| `/livez` | `200` while the process serves HTTP. It checks no dependency. | Kubernetes liveness and startup probes |
| `/health` | The same as `/livez`. | Probes of the latest release's chart during an upgrade |
| `/readyz` | `200` when PostgreSQL and OpenBao answer, otherwise `503` with a body such as `postgres unavailable` or `transit unavailable`. The checks share one 2-second timeout, and the body never includes connection details. | Kubernetes readiness probe and an external uptime monitor |

The chart's probes use these paths. A database outage removes the API pods from the Service without restarting them. When every API pod is unready, the gateway answers `503` itself, without a dependency name. An uptime monitor probes `https://<controlPlaneHostname>/readyz`, or `/api/readyz` when the dashboard and API share a hostname.

The observability proxy also exposes `GET https://<obsProxy.ingest.hostname>/readyz` when its public ingest hostname is configured. It answers `200` after ingestion starts and ClickHouse responds, or `503` otherwise. This checks startup and database connectivity; an end-to-end telemetry check must send a record and query it back. Other paths on the proxy's management port remain private.

## Releases and operations

Upgrade the control plane first, staging workers second and production workers last by changing cohort pins in `releases/`. Staging cohorts can follow stable semver releases; production cohorts pin reviewed digests. The API supports agents at its own minor version and one minor behind. `locoadm status` reports unsupported or ahead versions and heartbeats from the API. With [DNS records](../reference/installation.md#dns-records) on, the control plane points the application and bucket wildcards at each worker's gateway. Otherwise read the gateway’s load balancer address with `kubectl get gateway -n loco-system` on the worker or through its provider, and point the application wildcard at it yourself.

Flux installs CRDs before dependent releases and never prunes them. Database migrations retain compatibility through a rollout. Roll back software by reverting a cohort pin; databases retain their applied migrations. Failed chart upgrades use the bundle's retry and rollback policy.

Use `locoadm verify` against a configured worker and authorized environment to check source builds, encrypted secret delivery, HTTPS and logs. Export recovery material with explicit Kubernetes context and namespace flags. Verification and export do not prove backups can restore; run a separate restoration exercise and retain external-service backups. The bundled PostgreSQL takes no backups; back it up yourself, for example with `pg_dump`.
