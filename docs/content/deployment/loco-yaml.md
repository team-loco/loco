---
title: "loco.yaml"
---

`loco.yaml` declares the services and [jobs](#jobs) of a workspace: what to run, where, and how much. The CLI sends the file to the API, which plans the difference against an environment and applies it. The file is optional for a single service: `loco deploy` can deploy from the current directory with API defaults, as a worker, or with `--port` as a service with a public hostname formed from the safe directory name and a four-letter suffix. `loco deploy --no-file <name>` does this even when the directory has a `loco.yaml`. The ad hoc service's partial is its name; a later deploy from a file whose `partial` has the same name plans the deletion of that service unless the file declares it.

## Create a file

```sh
loco infra init --name storefront
```

`init` writes a starter `loco.yaml` from the API's [service defaults](../operations/self-hosting.md#installation-inputs): CPU, memory and replica counts and the default region. Nothing defaults a port, so the starter service is a worker; add `port` and `domains` to serve traffic. The first line of the file points editors at the JSON Schema URL the API reports, `https://loco.build/schemas/loco.v1.json` on Loco's hosted service, which gives completion and inline errors. The dashboard serves the schema at `/schemas/loco.v1.json`.

```yaml
version: 1
partial: storefront

services:
  web:
    dockerfile: Dockerfile
    port: 8080
    health: { path: /healthz }
    domains: [storefront.example.com]
    env: { LOG_LEVEL: info }
    regions:
      us-ca-1: { cpu: 250m, memory: 512Mi, replicas: { min: 1, max: 3 } }
  worker:
    image: ghcr.io/acme/worker:1.4.2
    regions:
      us-ca-1: { cpu: 100m, memory: 256Mi, replicas: { min: 1, max: 1 } }
```

Keys under `regions` are region codes such as `us-ca-1`. `loco region list` prints the codes and availability of the regions an environment can deploy to. The plan refuses a region with no healthy cluster. Every deploy, plan and scale also refuses a region whose cluster has no room for the replicas it starts at once, naming the region, the size of one replica, the replicas it starts and how many fit. A region the service does not run in yet starts every replica. A rollout of a service that runs there starts the new replica count plus a quarter of it, rounded up, less the replicas already running, or none when that is not positive, because it stops no old replica before a new one is ready. The replicas running are the highest of the count the region's deployment asks for and the counts the cluster last reported ready or desired; an autoscaled service keeps that many, or its new minimum when higher. Room is counted per node: the free CPU, memory and pod slots each schedulable node had in the cluster's latest capacity report, which the agent sends with every heartbeat, less the replicas deploys admitted since. A cluster that has not reported its room fits none. [Regions](../reference/regions.md) explains how codes are built.

`port` is the port the service listens on, and nothing fills in a default. A service without `port`, such as `worker` above, is a worker: Loco creates no Kubernetes Service, route or readiness probe for it, so it needs no listener and cannot have `domains`, `routing` or `health`. The plan rejects those fields on a service without `port`. Each new replica of a worker counts as ready once it has run for the worker cluster's `controller.minReadySeconds`; see [health checks](#health-checks).

A service builds from source or runs a public `image`, never both. A source service builds in its `context`, a directory relative to `loco.yaml` that defaults to `.`, or a folder of a GitHub repository with `repo` (see [Deploy from GitHub](#deploy-from-github)). With `dockerfile`, a path relative to `context`, it builds from that Dockerfile, and the CLI stops before uploading anything when the file is missing. Without `dockerfile`, it builds from the file named `Dockerfile` at the root of `context` when there is one, and with [Railpack](https://railpack.com) otherwise. A symlink named `Dockerfile` does not count, because the build refuses a Dockerfile that is not a regular file. Railpack detects the language and writes the build plan itself. For a service without `repo`, the CLI makes this choice from the local source on every `loco deploy` and `loco infra plan`, so adding or deleting that `Dockerfile` shows in the plan as a change to `dockerfile`. A build never falls back from one builder to the other. In an environment override, `dockerfile: null` removes the configured path, and the same rule applies. This service builds from `services/web/deploy/Dockerfile` with `services/web` as the build context:

```yaml
services:
  web:
    context: services/web
    dockerfile: deploy/Dockerfile
```

A service with `port` and without `domains` is private. `domains` holds at most one hostname per environment; the plan rejects a list with more and names the service. The hostname is one label under an app domain, such as `storefront.example.com` under `example.com`. The label is 1 to 63 lowercase letters, digits and hyphens, with no hyphen at either end, and may start with a digit. The label `s3` and any [hostname a worker serves buckets at](../reference/installation.md#one-hostname-for-buckets) are reserved for the S3 endpoint of buckets, and labels ending in `-pr-` and a number, such as `storefront-pr-12`, for preview environments. An app domain is one a cluster serves: the cluster's agent reports it once the Gateway listeners for `*.<domain>` are accepted and programmed and the certificate covering it is ready. The service's hostname also answers in every region the service runs in at the same label under the region code, `storefront.us-ca-1.example.com`; Loco derives that name, and a `domains` entry cannot name one. The plan rejects a hostname unless the cluster of every region the service runs in serves its app domain, and names the clusters that do not. When a cluster stops serving a domain, assigned hostnames stay, and the region's status turns degraded with the hostnames it no longer serves. Each region needs `cpu` from `100m` to `2000m`, `memory` from `32Mi` to `4Gi`, and `replicas.min` and `replicas.max` from 1 to 10. Without `autoscaling`, the service runs `replicas.min` replicas. Set `autoscaling: { cpuTarget: 70 }` on a region to scale between `replicas.min` and `replicas.max` on CPU. The target is the average CPU utilization as a percentage of the container’s CPU request, from 1 to 100. Removing `autoscaling` returns the service to `replicas.min` replicas. Partial names and service keys are DNS labels: 1 to 63 lowercase letters, digits and hyphens, starting with a letter and ending with a letter or digit. The API checks resource limits when it plans the file, and `GetConfig` reports them as `size_limits`. The API accepts any Kubernetes quantity within them. The JSON Schema accepts CPU as whole millicores such as `250m` or as cores such as `0.5`, and memory as whole mebibytes such as `512Mi` or as gibibytes from `1Gi`, such as `1.5Gi`.

A container's local disk is temporary and small. Files it writes are lost when the replica restarts or moves. Its writes and its logs on the node share a cap the installation sets, 128 MiB by default, which a service or job cannot change. Kubernetes evicts a replica past the cap and starts a new one; an evicted job run counts as a failed attempt. Keep files in object storage or a database.

## Private service discovery

Applications in the same workspace on the same cluster reach services that declare `port` through native Kubernetes DNS, such as `http://cart.loco-ws-00000000-0000-7000-8000-000000000003.svc.cluster.local`. Port 80 forwards to the configured application port, so callers omit the port even when cart listens on 7070. Loco uses namespaces named `loco-ws-<environment UUID>`; replace the example UUID with the target environment’s UUID. A caller in that namespace can also use `http://cart`. Both private and publicly routed services have these endpoints. Callers need no resource IDs, OIDC tokens or discovery API calls. Declare dependent services in regions where they run on the same cluster; these DNS names do not connect separate clusters or regions.

For example, a caller can pass dependency addresses through its environment:

```yaml
services:
  checkout:
    env:
      CART_URL: http://cart.loco-ws-00000000-0000-7000-8000-000000000003.svc.cluster.local
      PAYMENT_ADDRESS: payment.loco-ws-00000000-0000-7000-8000-000000000003.svc.cluster.local:50051
```

Use the cluster's configured DNS suffix in place of `cluster.local` when it has a custom cluster domain. Namespace-qualified names distinguish a service’s environments and separate identical service names in different workspaces. Loco uses the cluster's DNS. Namespace-qualified names identify Services; network policies control which callers can reach them.

The operator creates a ClusterIP Service named after the resource. It exposes TCP port 80 and the configured application port, both forwarding to each ready replica's application port. When the application uses port 80, the Service exposes it once. gRPC and other TCP clients can use the configured port or port 80 explicitly; their default port depends on the client protocol. A non-HTTP service can omit `health` to avoid HTTP probes. Short names such as `cart:7070`, the `resource-<UUID>:80` endpoint and public HTTP routes also reach the service.

A resource has a name and a slug. The name is free text of 1 to 63 characters, such as `QA Echo`, which the dashboard shows. The slug is a DNS label, such as `qa-echo`, that `loco.yaml` service keys, CLI arguments, `resource:` filters and the private hostname use. The dashboard derives the slug from the name, dropping accents, and does not edit it. Names are unique within a workspace regardless of case, and so are slugs. A service that `loco.yaml` creates takes its key as both name and slug. Changing the name in the resource's settings leaves the slug alone. The slug of a resource that no `loco.yaml` manages can change through `ResourceService.UpdateResource`. Callers of the old private hostname, CLI scripts and saved filters that use the old slug stop finding it, and every replica in every environment and region restarts to pick up the new slug. The slug of a resource that `loco.yaml` manages is its key in the file, and `UpdateResource` refuses to change it. Loco also refuses while [variables refer to the slug](#variables-and-secrets). A slug starts with a letter, so it is also a valid Service name on every supported Kubernetes version. The slugs `localhost` and `resource-<UUID>` are reserved.

Port changes update the logical endpoint while preserving its ClusterIP. Port 80 keeps reaching ready replicas on their own application ports while old and new replicas overlap. The additional port follows the latest configured application port, so callers that must survive a port change use port 80. Resource deletion removes its aliases. Replacing a resource with another of the same name waits for the previous resource to release it. An unmanaged Service or a Service owned by another Application causes reconciliation to fail; the operator does not adopt or overwrite it.

Each environment has its own namespace, so the same service can run independently in several environments on one worker cluster. A short name such as `cart` reaches the caller’s own environment. Each environment is its own network boundary: its network policies admit traffic only from and to pods of the same environment, so a namespace-qualified name of another environment does not connect, even within the same workspace. Call another environment's service through its public hostname.

A workspace's namespaces on a worker cluster exist only while the workspace has deployments there, because the controller creates a namespace when it reconciles a deployment and a namespace always has a placement behind it. When a workspace has had no deployment on a cluster for `LOCO_WORKSPACE_NAMESPACE_GRACE` (24 hours by default), the API asks that cluster's agent to delete the workspace's namespaces there, including the pull secret and network policies. A new deployment recreates them.

## Runtime user

Applications use the image's declared user, including named users such as `nobody`. An image without a `USER` runs as root inside its pod's user namespace. Kubernetes maps pod users to unprivileged IDs on the worker node.

Loco disables privilege escalation, drops all capabilities and applies the runtime's default seccomp profile. Images that require capabilities such as changing file ownership or switching process users can still fail. A service or job with a [volume](#volumes) can set its numeric user with `volume.user`.

## Command and arguments

`command` and `args` change how the container starts. `command` replaces the image's `ENTRYPOINT` and `args` replaces its `CMD`, as in a [Kubernetes container](https://kubernetes.io/docs/tasks/inject-data-application/define-command-argument-container/). This service runs the image's entrypoint, `/http-echo`, with two flags:

```yaml
services:
  echo:
    image: hashicorp/http-echo:1.0
    port: 8080
    args: ["-listen=:8080", "-text=hello world"]
```

Each field is a list of strings, one entry per word. Loco runs the program directly, without a shell, so quotes and spaces inside an entry reach it unchanged: `-text=hello world` above is one argument. To use a shell, make it the command: `command: [/bin/sh, -c]` and `args: ["exec myapp --port $PORT"]`.

| Set | The container runs |
| --- | --- |
| Neither | The image's `ENTRYPOINT` with its `CMD` |
| `args` | The image's `ENTRYPOINT` with `args` |
| `command` | `command` alone; the image's `CMD` is dropped |
| Both | `command` with `args` |

### Railpack builds

An image that Railpack builds has the entrypoint `/bin/bash -c`, and its `CMD` is the start command Railpack detected, such as `npm start`. `args` therefore replaces the whole start command; it does not add words to it. Write the command as one entry, which runs as a shell line:

```yaml
services:
  worker:
    args: ["npm run worker"]
```

Bash runs only the first entry, so `args: [npm, run, worker]` runs `npm` alone. Without `args`, each build uses the command it detects. When Railpack detects none, the container exits at once, so set `args`. `command` replaces the shell too.

`loco build get <build-id>` prints the start command a build detected, or `None detected`. With `-o json` it is `startCommand`: an empty string when Railpack found none, and absent for a Dockerfile build and for a build that did not record one. The dashboard shows it in the settings of a service or job as one **Start command** box. With `command` or several `args` set, it shows the **Command** and **Arguments** fields.

`args` stays set when a service switches between Railpack and a Dockerfile, where it replaces the Dockerfile's `CMD`. Update it with the switch.

### Limits and overrides

Kubernetes replaces `$(NAME)` in either field with the value of the container's environment variable `NAME`, and `$$(NAME)` becomes the literal text `$(NAME)`. Each field takes at most 100 entries, and a `command` entry cannot be empty. An environment override replaces a whole list, and `null` removes it. A change rolls out a new deployment without rebuilding the image, and `loco infra plan` shows each list with its entries quoted.

## Health checks

Omit `health` for a TCP readiness check: a replica is ready once it accepts connections on `port`, Loco creates no liveness probe, and Kubernetes restarts exited containers. This suits gRPC and other TCP services without an HTTP health endpoint; use protocol-specific E2E checks to verify that it can serve requests. A service that never listens, such as a queue worker, leaves out `port`: it gets no probe, and a replica is ready once it has started.

Set `health: {}` to enable HTTP liveness and readiness checks with the API defaults, or configure `path`, `interval`, `timeout`, `failThreshold` and `startupGracePeriod`. The `timeout` must be less than the `interval`. An environment override with `health: null` removes an inherited check. Removing `health` from an existing service redeploys it with the TCP readiness check.

A rollout starts new replicas next to the old ones, up to a quarter more than the desired count, and stops an old replica only after a new one has stayed ready for the worker cluster's `controller.minReadySeconds` (5 seconds by default). A new version that crashes, never accepts connections or fails its health check therefore receives no traffic and replaces no old replica: the deployment fails and the previous version keeps serving with all its replicas. A worker's new replica replaces an old one once it has run that long without exiting. A service with no old replicas left, as on its first deploy, shows `running` once its new replicas are ready; they count as available, and the version as healthy for its [failure policy](#failure-policy), only after that wait. A worker shows `running` only after it. Before stopping an old service replica, Kubernetes waits the worker cluster's `controller.drainSeconds` (5 seconds by default) for routing to withdraw its endpoint, then gives the process its normal shutdown budget. This bounded window cannot guarantee routing convergence during a control-plane stall. Portless workers get no drain delay.

Check the file without calling the API. `validate` parses the file and checks it against the JSON Schema built into the CLI, including the CPU, memory and replica limits, and prints each error with its field path. The plan checks what needs the API, such as regions and domains:

```sh
loco infra validate
```

## Failure policy

`deploy` sets when Loco stops a version of the service: after too many restarts, or when a new version does not become healthy in time.

```yaml
services:
  web:
    deploy: { restart: on-failure, maxRestarts: 3, timeout: 300 }
```

Kubernetes starts a replica's process again when it exits, with any exit code, runs out of memory or fails its liveness check. `restart` decides which of those restarts are too many:

- `on-failure` (the default): the restart after `maxRestarts`, between 1 and 5. A replica's count starts again once it stays up for the worker cluster's `controller.healthyAfterSeconds` (300 by default).
- `never`: a replica's first exit.
- `always`: none. `maxRestarts` applies only to `on-failure`.

Too many restarts stop a new version only until it proves itself by serving on every replica for the health window without a restart, and only when stopping it leaves something serving: a new version that has been healthy and has no earlier version to fall back to keeps running. Otherwise a replica that restarts too often keeps running and restarting, and the deployment shows `degraded` until the replica stays up for the health window again. A healthy version that has not proved itself can still be stopped well after its rollout, for example when one replica uses up its restarts 40 minutes in; its earlier proven version then serves again. If that earlier version used a volume and a version without the volume has been healthy since, the earlier version stays stopped and the newest version that was healthy serves.

`timeout`, between 60 and 3600 seconds, is how long a new version has to become healthy: every replica available, and none restarted within the health window. A version that is still unhealthy at its timeout stops, whatever held it back: replicas that cannot be scheduled, an image that cannot be pulled, a health check that never passes or a crash loop. The timeout starts when the cluster first sees the version and ends once it is healthy, so a replica added later by scaling is not held to it.

The dashboard sets the same fields in the **Restarts and timeout** row of the **Rollout** group in a service's settings; a saved change applies from the service's next deployment without redeploying it. The dashboard stores every field, so a file whose `deploy` leaves them out plans their removal. An omitted field uses the API default: `on-failure` with 2 restarts and a 600-second timeout, unless the operator sets `LOCO_DEFAULT_MAX_RESTARTS` or `LOCO_DEFAULT_DEPLOY_TIMEOUT`. `GetConfig` reports the defaults as `failure_policy`.

A stopped version runs no replicas. The previous version takes its place when its replicas still run, or when it proved itself by serving on every replica for the health window without a restart; the deployment then fails, and remains the region's current deployment until the next one. A version that misses its timeout with nothing to fall back to also fails. A first version stopped for restarts before it was ever healthy runs nothing, and its deployment fails until `loco resource restart`, a redeploy or a rollback starts it again. A running deployment whose replica restarted is `degraded` and returns to `running` once every replica has gone the health window without a restart.

`deploy` applies to the service in every environment, so an environment override cannot set it. A change reaches the cluster with the service's next deployment. When `deploy` is the only change, `loco infra apply` updates the service without redeploying it; `loco deploy` still builds and redeploys the services it targets.

When a cluster's agent cannot apply a deployment and will not retry it itself, for example because Kubernetes rejects the Application, the API sends the deployment again after `LOCO_APPLY_RETRY_DELAY` seconds (300 by default) and marks it failed after `LOCO_APPLY_ATTEMPTS` tries (2 by default, at most 10).

## Jobs

A Job runs a program to completion, on a schedule or on request. Declare jobs under `jobs:`, beside `services:`:

```yaml
jobs:
  nightly-backup:
    dockerfile: Dockerfile
    command: ["/app/backup", "--all"]
    schedule: "0 3 * * *"
    timezone: America/New_York
    timeout: 3600
    retries: 1
    env:
      BUCKET: backups
    regions:
      us-ca-1: { cpu: 500m, memory: 512Mi }
    environments:
      staging:
        schedule: "0 */6 * * *"
        paused: true
```

A job takes the container fields of a service: `image` or `dockerfile`, `context`, `repo`, `branch` and `autoDeploy`, `command`, `args`, `env` and `observability`. It has no `port`, `domains`, `health`, `routing`, `deploy`, `replicas` or `autoscaling`. Each region sets only `cpu` and `memory`, the size of one run, with the same bounds as a service replica.

- `schedule` is optional. Omit it to run only through Run now, `loco resource run` or the API. A manual Job has no automatic runs or missed ticks. A schedule has five fields (minute, hour, day of month, month, day of week) such as `0 3 * * *`, or one of `@yearly`, `@annually`, `@monthly`, `@weekly`, `@daily`, `@midnight` and `@hourly`. The plan rejects a schedule the API cannot read and one whose scheduled times can come less than 5 minutes apart, such as `*/2 * * * *` or `58,1 * * * *`, in the job's time zone. `*/5 * * * *` is the most frequent schedule it accepts. An installation can change the 5-minute minimum with [`LOCO_JOB_MIN_INTERVAL`](../reference/api-environment.md). Run now is not limited by it.
- `timezone` is the IANA zone the schedule is read in, such as `America/New_York`, and defaults to UTC. In a zone with daylight saving time, a time such as 02:30 is skipped or repeated on the days the clocks change.
- `timeout` is how many seconds a run may take, retries included, from 1 to 86400, before Loco stops it as timed out. `retries` is how many times a failed run starts again, from 0 to 5. The API fills either when it is left out, and `GetConfig` reports the defaults.
- `paused: true` starts no scheduled run; Run now still starts one and leaves the job paused. A scheduled time while paused is not recorded as missed. `loco resource pause` and `resume` set the same field, so an apply of a file without `paused: true` resumes the job.

A region runs one run of a job at a time. A scheduled time that comes while the previous run is still going starts no run and is listed among the job's runs as missed, naming the run that was still going. A run can start twice when a node fails during it, so a job must be safe to run more than once.

Each region a job lists keeps its own schedule. A job in two regions runs twice at every scheduled time, once in each region. `loco infra validate`, `plan`, `apply` and `loco deploy` print a warning for every job with more than one region.

Services and jobs share one set of names: a key under `jobs:` cannot also be a key under `services:`. Environment overrides, `enabled: false`, partials, `${{ secrets.NAME }}` references and `loco deploy` work for jobs as for services. A job provides no outputs to `${{ … }}` references. A deploy is done once each region's cluster accepts the new version; the next scheduled run uses it, and a run already going finishes on its own version. [Job operations](../operations/applications.md#jobs) lists the commands that show and control runs.

## Buckets

A bucket stores files, called objects, that programs read and write with the S3 protocol. Declare buckets under `buckets:`, beside `services:` and `jobs:`:

```yaml
buckets:
  uploads:
    region: us-ca-1
    expire:
      - folder: tmp/
        days: 7
      - days: 365
    cors:
      - origins: [https://app.example.com]
    environments:
      staging:
        expire:
          - days: 30
services:
  api:
    image: ghcr.io/acme/api:1
    env:
      S3_ENDPOINT: ${{ uploads.S3_ENDPOINT }}
      S3_REGION: ${{ uploads.S3_REGION }}
      S3_BUCKET: ${{ uploads.S3_BUCKET }}
      S3_FORCE_PATH_STYLE: ${{ uploads.S3_FORCE_PATH_STYLE }}
      S3_ACCESS_KEY_ID: ${{ uploads.S3_ACCESS_KEY_ID }}
      S3_SECRET_ACCESS_KEY: ${{ uploads.S3_SECRET_ACCESS_KEY }}
    regions:
      us-ca-1: { cpu: 100m, memory: 256Mi, replicas: { min: 1, max: 1 } }
```

| Field | Required | Meaning |
|---|---|---|
| `region` | yes | The region that stores the bucket's objects. Its cluster must serve an app domain, which gives the bucket its endpoint, and its code must be a DNS label. Once the bucket exists in an environment its region is fixed: a plan that changes it is an error. |
| `expire` | no | Expiry rules, at most 100. Each deletes objects `days` days (1 to 9999) after they were written. `folder` limits a rule to the objects under a folder such as `tmp/` or `exports/2026/`: names ending in `/`, without a leading `/`. A rule without `folder` covers every object. Two rules cannot name the same folder; where rules overlap, the one with fewer days wins. |
| `cors` | no | The websites whose pages may [use the bucket from the browser](../operations/buckets.md#use-a-bucket-from-the-browser), at most 10 rules. The first rule that matches a request answers it. Without a rule, browsers block every page. |
| `cors[].origins` | yes | 1 to 20 origins: `scheme://host[:port]` in lowercase, with no path and at most one `*`, or `*` alone for every website. |
| `cors[].methods` | no | Any of `GET`, `HEAD`, `PUT`, `POST` and `DELETE`. Default: all but `DELETE`. |
| `cors[].requestHeaders` | no | Headers a page may send, at most 20: whole names, or `*` for any. Default: `*`. |
| `cors[].exposedHeaders` | no | Response headers a page may read, at most 20 whole names. Default: `ETag`, which a multipart upload needs. |
| `cors[].maxAgeSeconds` | no | Seconds a browser may reuse the bucket's answer to a preflight request, 0 to 86400. Default: 3600. |
| `environments.<name>` | no | `region`, `expire` or `cors` for one environment. Each replaces the bucket's whole value, so `expire: []` or `cors: []` removes every rule there. |

A bucket has no `enabled` and no size limit: every environment the file is applied to gets it, and its organization's [bucket storage limit](../operations/buckets.md#organization-bucket-storage) caps all of its buckets together. Loco picks the endpoint, the S3 bucket name and the keys; [Buckets](../operations/buckets.md) describes them, how an S3 client connects, and their limits.

A new bucket is a create in the plan, a change of its rules an update, and a bucket the file no longer declares a delete. Deleting a bucket deletes every object in it; the plan says so and the apply needs `--confirm-destructive`. So does a rule change that deletes objects sooner than the bucket does now: a rule for a folder no rule covered, or fewer days than the rules that cover its folder; the plan names the folder and the new age. Renaming a bucket deletes it and creates an empty one. A bucket made in the dashboard or with the API belongs to no partial: a file that does not declare it leaves it alone, and a file that declares it imports it, keeping its objects, with `--confirm-import`. A service or job that refers to a bucket the same apply creates deploys with the new bucket's values.

Services, jobs, buckets and [volumes](#volumes) share one set of names: a key under `buckets:` cannot also be a key under `services:`, `jobs:` or `volumes:`. A bucket provides the outputs `S3_ENDPOINT`, `S3_REGION`, `S3_BUCKET`, `S3_FORCE_PATH_STYLE`, `S3_ACCESS_KEY_ID` and `S3_SECRET_ACCESS_KEY`. `S3_SECRET_ACCESS_KEY` reaches the container as a secret; the plan and the deployment record keep a reference to it, never the value.

## Volumes

A [volume](../operations/volumes.md) is a disk that keeps the files of one service or job across deploys and restarts. Define it in the `volume` of the service or job that uses it:

```yaml
services:
  postgres:
    image: postgres:18
    port: 5432
    volume:
      size: 10Gi
      path: /var/lib/postgresql
      user: 999
    regions:
      us-ca-1: { cpu: 500m, memory: 1Gi, replicas: { min: 1, max: 1 } }
```

This volume is called `postgres-volume`, after its service. It is in the one region the service runs in, and it is deleted when the service or its `volume` leaves the file.

To keep a volume when its service leaves the file, declare it under `volumes:` and name it in the service or job:

```yaml
volumes:
  pgdata:
    region: us-ca-1
    size: 10Gi
    environments:
      preview:
        size: 1Gi
services:
  postgres:
    image: postgres:18
    port: 5432
    volume:
      name: pgdata
      path: /var/lib/postgresql
      user: 999
    regions:
      us-ca-1: { cpu: 500m, memory: 1Gi, replicas: { min: 1, max: 1 } }
```

| Field of a volume | Required | Meaning |
|---|---|---|
| `region` | yes | The region that stores the files. It is fixed once the volume exists in an environment: a plan that changes it is an error. |
| `size` | yes | A whole number of gibibytes, such as `10Gi`. It cannot get smaller than the volume's disk: a plan with such a size is an error. |
| `environments.<name>` | no | `region` or `size` for one environment. |

| Field of `volume` in a service or job | Required | Meaning |
|---|---|---|
| `size` | without `name` | Defines the volume here, with this size: a whole number of gibibytes, such as `10Gi`. It cannot get smaller than the volume's disk. |
| `name` | without `size` | A key under `volumes:` in the same file. With `size`, the name of the volume defined here, which is `<service or job>-volume` by default and cannot also be a key in the file. |
| `path` | yes | The folder where the container sees the files: an absolute path other than `/`. |
| `user` | no | The numeric user and group the container runs as, 1 to 65535, which also own the files. Without it the container runs as the image's [user](#runtime-user). |

[Run a database](../operations/volumes.md#run-a-database) lists the `path` and `user` of PostgreSQL, Redis and MongoDB.

One service or job uses a volume, in the volume's region only. A service with a volume runs one replica: set `replicas.min` and `replicas.max` to 1, without `autoscaling`. `loco infra validate` checks all of this for each environment. The plan also checks that the region has volumes and room for the size, and that the image keeps no folder of its own inside `path`.

An apply creates and grows volumes before it deploys the services that use them, and deletes volumes last. A larger `size` deploys nothing; the service keeps running. Every other change that deploys a service with a volume stops the running version before the new one starts, and the plan warns that the service is down in between.

Removing a volume from `volumes:` deletes it, and removing `volume` from a service detaches it. Removing a service or job that defines its volume, or only its `volume`, deletes that volume too. All of these need `--confirm-destructive`. Loco keeps the files of a deleted volume for 48 hours, and `loco volume restore` brings them back; in a preview environment they are deleted without that wait. Files are never deleted while a version runs with the volume. Setting `volume: null` in an environment that turns the service off detaches it there, and deletes the volume if the service defines it. A service that is off keeps the volume it defines; an environment that has no such volume gets one when the service is turned on. Renaming a volume deletes it and creates an empty one. Renaming a service or job also renames the volume it defines, unless `name` is set. Moving a volume between a service and `volumes:` keeps its files as long as its name and region stay the same.

A volume made in the dashboard or with the CLI belongs to no partial: a file that does not declare it leaves it alone, and a file that declares it imports it with its files, with `--confirm-import`. When a file imports a service that has a volume, the file decides: keep `volume` in it, or the plan shows that the service is detached. A plan fails when a service outside the file uses a volume that the file deletes or gives to another service.

Loco manages the volume of a service in the file only through the file: the dashboard shows the volume and refuses to change it there. The volume's own size, delete and restore work in the dashboard and CLI too, and the next plan compares the file with the result.

## Environment overrides

`environments.<name>` changes a service for one environment. Objects merge key by key, lists and scalars replace the whole value, and `null` removes a key. `enabled: false` leaves the service out of that environment.

```yaml
services:
  web:
    dockerfile: Dockerfile
    port: 8080
    domains: [staging.storefront.example.com]
    regions:
      us-ca-1: { cpu: 250m, memory: 512Mi, replicas: { min: 1, max: 1 } }
    environments:
      production:
        domains: [www.storefront.example.com]
        regions:
          us-ca-1: { replicas: { min: 2, max: 3 } }
  debug-proxy:
    image: ghcr.io/acme/debug-proxy:1
    regions:
      us-ca-1: { cpu: 100m, memory: 128Mi, replicas: { min: 1, max: 1 } }
    environments:
      production:
        enabled: false
```

The `preview` key is the override of every [preview environment](previews.md), which the `previews` block configures.

Commands pick the environment with `--env` or `LOCO_ENV`; a workspace with one environment needs neither, and with several the CLI asks when it runs in a terminal. Select the workspace with `--workspace` or `LOCO_WORKSPACE`, and the organization with `--org` or `LOCO_ORG`. With a user session, each takes a name or an ID. Pass the ID when the CLI reports an ambiguous name. When deploying with an [API token](../operations/access.md#deploy-from-ci-with-an-api-token), pass the workspace ID explicitly.

## Partials

The `partial` key names the slice of the workspace that the file owns. A service belongs to one partial, so several repositories can each manage their own services in one workspace.

- A service in the file that belongs to another partial is a plan error.
- A service, job, bucket or volume in the partial that the file no longer lists is deleted. `services: {}` deletes every service of the partial. A file needs a `services`, `jobs`, `buckets` or `volumes` key; a file without one of them declares none of that kind.
- A running service that belongs to no partial and appears in the file is imported into the partial.

Move a service to another partial, so that the file declaring that partial owns it from then on:

```sh
loco infra transfer api --to platform
```

A volume that the service defines does not move with it: transfer the volume too, with `loco infra transfer api-volume --to platform`.

## Plan, apply and deploy

```sh
loco infra plan --env staging
loco infra apply --env staging
loco deploy --env staging
```

`plan` prints the operations an apply would perform (create, update, delete, import) and changes nothing. With `--detailed-exit-code` it exits 2 when there are changes, and `-o json` prints the plan as JSON. `apply` shows the plan and asks for confirmation; it fails if the environment changed since the plan was shown. Pass `--yes` when there is no terminal. With `-o json`, `apply` prints the API's response as JSON, shows the plan on stderr and requires `--yes`. Delete operations need `--confirm-destructive`, and imports need `--confirm-import`.

`loco deploy` applies the file and builds its source services and jobs. It packs the directory that holds `loco.yaml` once, leaving out `.git`, `.env`, `.env.*` and anything the `.dockerignore` in that directory excludes except the Dockerfiles it builds, uploads it, and builds each service from its own `context`, printing what it builds from, such as `web: building from Dockerfile in .` or `web: building with Railpack in .`. When the directory is in a git work tree, each build records the commit it is checked out at, its branch and its subject line. A source service the environment does not have yet is created first so it can be built; the rest of the plan is applied as soon as the builds are queued. Each source deployment starts in `building` without changing its cluster placement. A successful build starts its rollout; a failed build fails its deployment with the build diagnostic; a canceled build cancels its deployment. Image services deploy without a build. Name services to build only those:

```sh
loco deploy web --env production --yes
```

Deploy a prebuilt public image for one service without editing `loco.yaml`:

```sh
loco deploy web --image ghcr.io/acme/web:release --env production --yes
```

`--image` accepts a tag or digest reference. Name exactly one service; the name is optional when the selected environment runs only one service. The override replaces that service's image, Dockerfile, build context and repository for the selected environment, so the apply removes a saved repository source there, including environment-specific build settings. The API resolves and pins the image before confirmation. It stores the applied image in the service's deployment configuration; the local file stays unchanged, so a later deploy uses the file's original build inputs.

This command skips all source builds and uploads, including builds for other services. It still plans and applies the whole file with the normal import and destructive-operation confirmations. Other services can change, and new source services may still require their initial build. An unknown service, a service disabled in the selected environment, multiple service names or an empty image reference is an error. Image resolution errors stop the deploy before apply.

### Deploy from GitHub

A service or job can build from a GitHub repository instead of an uploaded directory. The organization needs the Loco GitHub App installed on the repository's owner with access to it. To connect it, choose **Connect** under **GitHub** in the organization settings: after you authorize Loco on GitHub, the dashboard lists the accounts the app is installed on, and you pick one or install the app on another. Only an admin of a GitHub account can connect it. An organization that uses SAML single sign-on can be missing from the list; start its sign-on session on GitHub, then connect again. `loco deploy` and `loco infra apply` print a link that starts the same connection when no connected account can read the repository.

One GitHub account can be connected to several Loco organizations. Each connects it separately, and each reads repositories only through its own connection: connecting, reconnecting or disconnecting in one organization changes nothing in another. A push deploys in every connected organization whose services or jobs track the branch. The organizations share GitHub's hourly API limit for the installation.

In the dashboard, a new service or job starts from a dialog that takes its name and source, a container image or a repository. Its other settings are on the draft that opens next, and nothing is created until you deploy the draft. A service's and a job's settings show the saved repository, with **Edit** and **Disconnect**, and **Deploy latest** on its deployments builds the newest commit of the branch. Where nothing runs, as after a failed first build, it deploys that build to the environment's enabled regions with the stored variables and command.

**Disconnect** in the organization's **GitHub** settings, or `GitHubService.DisconnectInstallation`, removes the organization's connection and the saved repository of every service and job that builds through it. It needs write on the organization. The dashboard first lists the services and jobs that lose their repository. Running deployments keep running, and a build that already has its source finishes; a build still waiting for its source from GitHub fails, and queued pushes deploy nothing. The app stays installed on GitHub. Previews of pull requests stay until they expire or someone deletes them. The next plan or deploy of a `loco.yaml` that builds from the account fails with its name until the organization connects it again; the apply after that saves the repositories again.

In `loco.yaml`, `repo` names the repository as `OWNER/REPO` or a `github.com` URL, and `branch` the branch to build. Without `branch`, the plan resolves the repository's default branch when it runs, and the apply saves that branch by name; a later change of the default branch shows in the next plan. `context` is the folder inside the repository and `dockerfile` the Dockerfile path relative to it:

```yaml
services:
  web:
    repo: acme/web
    branch: main
    context: app
    port: 8080
    regions:
      us-ca-1: { cpu: 250m, memory: 512Mi, replicas: { min: 1, max: 2 } }
    environments:
      staging:
        branch: next
      preview:
        repo: null
        branch: null
```

`repo` cannot be combined with `image`, and `branch` needs `repo`. With `repo`, `context` is `.` or a relative folder without `.` or `..` segments, and `dockerfile` a relative path inside it. An environment override can change both; `repo: null` with `branch: null` builds that environment from the uploaded directory. The plan resolves each repository and branch through the organization's installation, fails with the page that installs the app when the organization is not connected to an installation that reads the repository, and shows `repo` and `branch` as changes when a service's source is added, changed or removed. The apply saves the repository, branch, folder and Dockerfile as the service's source in the environment, and deletes a saved source, including one set in the dashboard, when the file's service builds from source without `repo`. A service that runs an `image` keeps its saved source. While a `loco.yaml` partial owns a service, its source changes only through the file.

When the installation runs push-to-deploy (see [API environment](../reference/api-environment.md#push-to-deploy)), a push to the branch builds and deploys the pushed commit to the environments whose source tracks it, as long as the service runs there. `autoDeploy: false` stops pushes from deploying a `repo` service or job; `loco deploy` and the dashboard still deploy it. It defaults to `true`, needs `repo`, and an environment override can set it for one environment:

```yaml
services:
  web:
    repo: acme/web
    autoDeploy: false
    environments:
      staging:
        autoDeploy: true
```

The plan shows `autoDeploy` beside `repo` and `branch`; changing only `autoDeploy` saves the setting without a build or a deployment. The file owns the setting of a service it manages: a file without `autoDeploy` means on, so an apply turns auto-deploy back on where it was turned off another way.

`loco deploy` builds each `repo` service through the API from the branch's latest commit and uploads nothing for it; the other source services of the file still build from the uploaded directory. The API chooses the builder from the commit: the `dockerfile` when set, otherwise the `Dockerfile` at the root of the folder when the commit has one as a regular file, otherwise Railpack. `--local` builds the `repo` services from the local directory as ordinary uploads instead, choosing the builder from the directory like any upload. Their saved source stays as it is, and the deploy makes no call to GitHub for them:

```sh
loco deploy --local --yes
```

Without `loco.yaml`, `--repo` deploys one service from a repository from any directory, which can be empty. It takes the same flags as a deploy without `loco.yaml` and refuses a `loco.yaml` deploy, `--image` and `--context`:

```sh
loco deploy --repo acme/web --branch main --root app --name web --port 8080 --yes --wait
```

`--branch` defaults to the repository's default branch and `--root`, the folder to build, to its root; `--dockerfile` is relative to `--root`. These become the service's source in the environment. A later deploy of the service without `--repo` builds the current directory as an upload and leaves the saved source alone without contacting GitHub, as does a deploy with `--image`.

The API downloads the commit, holds it to the same size limits as an upload, and builds it like an uploaded directory. The build and its deployments record the repository, commit, branch and subject line. A failed download fails the build with GitHub's message.

`apply` and `deploy` return once the API records the deployments they start; the cluster rolls them out afterwards. With `--wait` they return once every one of those deployments is deployed, meaning its replicas run the new configuration and have stayed ready for `controller.minReadySeconds`, and print each activity entry as it arrives, including source fetching, image building, image pushing and rollout progress, prefixed with its region and replica, as in `us-ca-1 web-1: Failing: restarting (3 restarts)`, plus a `<region>: <state>` line each time a region's state changes, followed by a success line for each deployment. A dropped stream resumes after the last printed entry, and the command fails when it cannot reconnect for 5 minutes. The command exits with the problem message, cause and numbers (exit code, restarts) of each failed region when a deployment fails or crashes, or is canceled because its service stopped or was deleted during the rollout, so a script or CI job can stop on a failed rollout. Ctrl-C stops waiting without canceling the builds or deployments:

```sh
loco deploy --env production --yes --wait
```

## Observability

Loco configures instrumented applications to export telemetry to its collector by default. Disable automatic SDK environment configuration for a resource or an environment:

```yaml
services:
  checkout:
    observability:
      injectOtel: true
    environments:
      staging:
        observability:
          injectOtel: false
```

`injectOtel` defaults to `true`. Loco supplies `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_PROTOCOL`, `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES`, `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG`, `OTEL_METRICS_EXPORTER=none` and `OTEL_LOGS_EXPORTER=none`; Loco does not take [metrics or logs an application sends](../operations/applications.md#metrics-and-logs-an-application-sends). A variable with one of those names replaces that default, and Loco injects the rest. Setting `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` or `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` also leaves that signal's exporter variable unset, and `OTEL_EXPORTER_OTLP_ENDPOINT` leaves both unset. Other OpenTelemetry variables, such as `OTEL_LOG_LEVEL` or other signal-specific exporter settings, leave the defaults in place. See [Runtime environment](../operations/applications.md#runtime-environment) for the supplied values.

Application code must already include the SDK and instrumentation. Setting `injectOtel` to `false` leaves SDK configuration to the application; it does not disable telemetry collection. Environment overrides replace the resource's injection preference. Saving the setting creates a deployment snapshot and rolls out the resource.

`traceSampling` is the percent of traces Loco keeps for the resource, a whole number from 0 to 100. It defaults to 100. The gateway samples new requests to the service at this rate, and with `injectOtel` on Loco also sets the SDK sampler to the same rate. The dashboard shows the rate read-only for a service deployed from `loco.yaml`. See [Trace sampling](../operations/applications.md#trace-sampling).

```yaml
services:
  checkout:
    observability:
      traceSampling: 10
```

## Variables and secrets

`env` holds the service's variables, which appear in the plan and in the file.

A plain value can reference a variable Loco sets, listed in [Runtime environment](../operations/applications.md#runtime-environment), as `$(NAME)`; Kubernetes expands it when the container starts:

```yaml
env:
  DEPLOYMENT_REVISION: $(LOCO_DEPLOYMENT_ID)
```

`$$(NAME)` produces a literal `$(NAME)`.

A value can also refer to a secret of the environment as `${{ secrets.NAME }}`, or to an output of another service in the workspace as `${{ service.KEY }}`. The file never contains a secret's value. A secret belongs to one environment, `loco secret` sets it, and any service in that environment can read it:

```sh
loco secret set --env production STRIPE_API_KEY=sk_live_...
```

```yaml
services:
  api:
    port: 8080
    env:
      DATABASE_URL: "${{ secrets.DATABASE_URL }}"
  web:
    port: 3000
    env:
      API_URL: "${{ api.PRIVATE_URL }}"
      STRIPE_API_KEY: "${{ secrets.STRIPE_API_KEY }}"
```

A reference can sit inside a longer value, such as `postgres://app:${{ secrets.DB_PASSWORD }}@db:5432/app`. Every service provides these outputs:

| Output | Value |
|---|---|
| `PRIVATE_HOST` | the service's slug, such as `api` |
| `PORT` | its `port`; only a service with `port` provides it |
| `PRIVATE_URL` | `http://<slug>:<port>`; only a service with `port` provides it |
| `PUBLIC_URL` | `https://` followed by the hostname in its `domains`; only a service with a domain provides it |

A [bucket](#buckets) provides its S3 outputs in place of these.

A reference names a service by its slug, the key it has under `services`. Any other key names one of that service's variables, such as `${{ api.LOG_LEVEL }}`, which can itself refer to secrets or other services. A reference to a service of the same file resolves against the file, and a reference to any other service against the variables and port saved for that service in the environment, whether or not a deployment runs them. A secret value reaches the container only; the plan and the deployment record keep the reference. The slug `secrets` is reserved for references to secrets. There is no escape for `${{`: every `${{ … }}` in a value is a reference. Deploying from the dashboard or `CreateDeployment` needs read access to each service a variable refers to directly, not to the services those refer to in turn, and read access to the workspace when a variable reads a secret.

The plan reports each reference it cannot resolve as an error on `env.NAME`: a secret the environment does not have, a service the workspace does not have, a key the service does not provide, a reference that is not of the form `${{ source.KEY }}`, or references that form a cycle. A service reads a changed secret value on its next deploy or restart. `loco secret unset` refuses a secret that the latest deployment of a service reads, and names those services.

A service or bucket that the variables of another resource refer to keeps its slug and cannot be deleted. Changing the slug or deleting it fails and names each resource that refers to it with its environment; save that resource's variables without the reference first. References in preview environments don't stop either. A service that refers to itself drops that reference before its slug changes. A plan that deletes a service reports an error when a resource still refers to it in that environment, and the apply fails when one in another environment does. A service the file turns off with `enabled: false` doesn't count.
