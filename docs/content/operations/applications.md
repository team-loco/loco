---
title: "Application operations"
---

The CLI reads application status and manages application resources through the selected Loco API. Check command help for the arguments supported by your release:

```sh
loco resource --help
loco resource status --help
loco resource logs --help
loco resource events --help
loco event list --help
```

`loco resource list` (alias `loco r list`) lists the workspace's resources with their type, status, the time they entered that status and their regions in one environment, and narrows them with `--query`, `--type` and `--status`. `loco deployment list [name]` lists a resource's or the environment's deployments, newest first, and `loco deployment get <id> --follow` prints each status change until the deployment finishes, and fails when it cannot reconnect for 5 minutes. `loco environment list` shows the workspace's environments. `loco environment create <name>` adds one, with `--slug` and `--description`; `loco environment delete <name>` removes an environment with its secrets, domains and per-environment settings after a confirmation (`--yes` skips it), and refuses while any of its resources has a deployment there. The deployments of a service that an apply removed from the environment stay listed until the environment is deleted. These list commands take `-o json` to print the API's response.

`loco resource` also includes `scale`, `restart`, `cancel`, `outputs` and `destroy`, `runs`, `run`, `pause` and `resume` for [jobs](#jobs); `loco bucket` works with [buckets](buckets.md) and their objects; `loco volume` manages [volumes](volumes.md); `loco secret` manages an environment's secrets. Inspect an operation's help before changing resources or removing an application.

`loco resource logs --query` prints only the lines that match a [log query](../reference/log-queries.md), such as `loco resource logs api --query 'level:error -path:/healthz'`.

`loco logs` takes the same flags and reads every service and job in the workspace, or the ones it names, such as `loco logs api worker --follow`; each line names its resource when more than one is shown. Like the other `loco resource` commands, it reads one environment: the one `--env` or `LOCO_ENV` names, or the workspace's only environment. `loco trace list` lists recent traces the same way, newest first, and `--follow` keeps printing new ones; `loco trace get <trace-id>` prints a trace's spans as a tree with each span's duration and status. For a trace too large to show in full, it prints the earliest spans and says how many the trace has. `loco metrics` prints one row per resource with its newest CPU, memory, request rate and 5xx error rate, summed over replicas and regions; `--since` sets how far back it looks for a reading, and `--output json` prints the API's responses.

## Metrics

The dashboard's Metrics page shows traffic and compute charts for the selected environment. Search the resource selector to choose services, or leave All resources selected to combine their metrics within each region. Regions always use separate lines and colors. Multiple selected resources can be compared or combined; selecting one resource also enables per-replica compute charts, network traffic and recent replica activity.

CPU usage is in vCPU and memory shows the working set. Total usage adds the pods together, each counted for the part of the time bucket it was running, so a rollout does not double the total. Deployment markers on every chart show when deployments happened. The percentage view shows the busiest replica's share of its limit, rather than adding percentages across replicas. Traffic shows requests per second or, in Total, the whole number of requests the gateway recorded in each time bucket, the percentage of responses with a 5xx status, and p50, p95 or p99 response time. A total counts each request in the bucket of the gateway report that recorded it, so it can step where the rate is smooth. Combined latency is calculated from merged histogram counts.

For one resource, select By path on the response-time chart to read a breakdown from gateway access logs. Paths drop their query strings and group by route template: segments that look like IDs, such as numbers, UUIDs, long hex strings and runs of 20 or more letters and digits containing a digit, become `:id`, so `/users/123` and `/users/456` both show as `/users/:id`. Apply a substring of a path or of its template to narrow the query. Path breakdowns run only when selected and are limited by time, rows read, memory and the number of time/region/path groups. A query that exceeds a limit fails instead of showing a truncated set of paths. Path data is available only while the gateway logs are retained.

Select a chart point and choose View logs to carry the resource, region and surrounding time into the log view. Deployment markers show when deployments were requested, and a marker containing one deployment can open its recorded configuration.

## Scale

`loco resource scale` changes a service's replicas, CPU or memory in one environment and rolls out one new deployment to every region the service runs in there, or only to the region `--region` names; the other regions keep their deployment. Regions that run different deployments, such as after a scale of one region, each get a copy of their own deployment. `--env` or `LOCO_ENV` selects the environment; a workspace with a single environment uses it, and a workspace with several fails without one. Other environments keep their settings and deployments. The new size is saved as the selected environment's default for the affected regions. `--replicas` sets a fixed replica count and disables autoscaling; changing only CPU or memory preserves autoscaling. Configure autoscaling per region in [loco.yaml](../deployment/loco-yaml.md). The dashboard's Settings tab scales the environment selected in the breadcrumb.

```sh
loco resource scale web --env production --replicas 3
loco resource scale web --env staging --cpu 250m --memory 512Mi
loco resource scale web --env production --region us-va-1 --replicas 4
```

## Cancel

`loco resource cancel` stops the newest deployment of a service that is still building or rolling out in one environment, or that shows `running` or `degraded` without ever having had every replica available; the **Cancel** button on a deployment card in the dashboard does the same for that deployment, and both call `DeploymentService.CancelDeployment`. Canceling stops the build unless another deployment in flight uses it. Each region where the deployment has not yet had every replica available goes back to the deployment that served it before, or loses its Application when none did, even if the region already shows it `running`. Each region where it has keeps it, unless you also roll those regions back. The deployment ends `canceled` and records who canceled it. A deployment that was available everywhere, failed or was replaced cannot be canceled; roll back or redeploy it instead.

A new deployment of the service replaces one in flight without a cancel: the older deployment ends `canceled`, and its card names the deployment that replaced it. `--wait` exits with an error naming who canceled a deployment, and succeeds with a note when a newer deployment replaced it.

When two deploys build the same service in one environment at once, the build requested last wins, whichever upload or download finishes first. The older build ends `canceled` with the message `superseded by build <id>`. A `loco deploy` whose build was superseded before it started exits with an error naming the newer build.

When the deployment already runs in some regions, the dashboard's cancel dialog lists those regions with the version each ran before and when it was deployed, and offers an unchecked option to roll them back. A region that never ran an earlier version keeps the canceled one. A rollback is never automatic, and `loco resource cancel` never rolls back. Rolling back queues one deployment per earlier version to just those regions (`CancelDeploymentRequest.rollback_finished_regions`). Each is an ordinary rollback in the deployment history and can itself be canceled. `DeploymentService.GetDeploymentCancelImpact` returns the regions and versions the dialog shows.

```sh
loco resource cancel web --env production
```

## Deployments and regions

A deployment is one request to run a version of a service in an environment: a `loco deploy`, a `loco infra apply`, a scale, a redeploy, a rollback, or a push to a GitHub branch a saved repository source tracks ([push-to-deploy](../reference/api-environment.md#push-to-deploy)). It rolls out to every enabled region of the service, or to the regions the request names, with one placement per region. Each placement has its own status, desired replicas and image, and the deployment's status follows them:

- `building` while the build runs, then `deploying` while any region rolls out.
- `failed` as soon as one region fails; regions that already run keep the new version. In a region that fails, its [failure policy](../deployment/loco-yaml.md#failure-policy) stops the new version and the previous one keeps serving.
- `running` once every region runs it, and `superseded` once newer deployments replace it in every region.
- `canceled` when someone [cancels](#cancel) it, or when a newer deployment replaced it before it ran anywhere.

A newer deployment never waits for one in flight. It cancels the older deployment's regions that have not started, and replaces the ones that run once its own replicas are ready there, so the previous version serves until then. A new `CreateDeployment` supplies `spec` and optional `regions`; an empty region list uses every enabled region of the selected environment. Its image, variables, command and args become the resource's stored run settings in that environment. A `CreateDeployment` without `spec` deploys those stored settings; it fails with `FailedPrecondition` when no image is stored yet. A redeploy or rollback supplies `trigger` and `source_deployment_id`, without a spec or commit. The API loads the saved snapshot and commit. An empty region list replays every region in that snapshot, including a region since removed from the desired settings. A spec without `health_check` uses the service's health-check default in the selected environment. `remove_health_check` clears that environment's default, so later deployments there run without an HTTP check. Other environments keep their own defaults. Each deployment stores its resolved settings, including its failure policy; later setting changes leave existing deployment snapshots unchanged. A client that may send a request twice, for example after a lost reply, sets `idempotency_key` (1 to 64 letters, digits, `_` or `-`) and resends the same key: a request whose key an existing deployment of the resource in that environment holds creates nothing and returns that deployment, and the same key with a different request fails with `FailedPrecondition`. The dashboard and `loco deployment redeploy` and `rollback` send a key.

## Redeploy and rollback

`loco deployment redeploy <id>` runs a deployment again, and `loco deployment rollback <id>` puts an earlier deployment back. Both create a new deployment from the stored snapshot of the deployment you name, in the regions it ran in, with its version, settings and variables. The new deployment replaces the current one in each region once its replicas are ready, like any newer deployment. Find the ID with `loco deployment list`.

```sh
loco deployment redeploy 0199b6c4-5d1e-7f00-8000-000000000001 --wait
loco deployment rollback 0199b6c4-5d1e-7f00-8000-000000000002 --yes -o json
```

Both ask for confirmation unless you pass `--yes`, and print the new deployment's ID. `--wait` follows the new deployment like `loco deployment get --follow` and fails if it does not run or the command cannot reconnect for 5 minutes. With `-o json` the command prints the API's `CreateDeploymentResponse`, followed by one status event per line with `--wait`. The history records the new deployment with the trigger `redeploy` or `rollback`. The dashboard offers the same actions.

## Restart

`loco resource restart` starts a rolling restart of the current replicas in one environment, preserving the deployment spec and ID. It uses the same `--env` and `LOCO_ENV` selection as scale. Without `--region`, it restarts every region in that environment. Restart requires write access. A restart during a rollout rolls the replicas again.

```sh
loco resource restart web --env production
loco resource restart web --env staging --region us-ca-1
```

The dashboard's **Restart all replicas** action restarts the environment selected in the breadcrumb. The event history records the request as `resource.restarted`.

## Jobs

A [job](../deployment/loco-yaml.md#jobs) has runs instead of replicas. Without a schedule, it runs only when started from Run now, `loco resource run` or the API. Each run is one Kubernetes Job in one region, and a run with retries has one attempt per try. Every command below takes `--env` or `LOCO_ENV` like scale.

`loco resource status` on a job shows its schedule, time zone, timeout, retries and whether it is paused, then for each region the next scheduled time, the last finished run and the run going now, then the newest runs. A scheduled time that started no run is a run with the result `missed` and a reason: the cluster was down, the previous run was still going (with that run's ID), too many finished runs waited to be saved, or the schedule changed. A paused job records no missed runs; a pause the cluster's controller never saw, because it was down for the whole pause, can still record the paused times as missed with the reason cluster down. Missed runs count toward the organization's job run history limit like other runs, and `loco resource runs --status missed` lists only them. The next scheduled time is not a promise: a time can still be missed. A region's status is `Paused` while the job is paused, `Degraded` when its newest finished run failed or timed out, and `Healthy` when it succeeded or no run has finished yet.

```sh
loco resource status nightly-backup --env production
loco resource runs nightly-backup --env production --status failed,timed-out
loco resource runs nightly-backup 0199b6c4-5d1e-7f00-8000-000000000001
```

`loco resource runs` lists runs, newest scheduled first, with their region, trigger, duration, result, exit code and attempts; `--region`, `--status` and `--limit` narrow the list. With a run ID it shows that run and each attempt with its replica, exit code and reason, such as `OOMKilled`.

`loco resource run` is Run now: it queues one run in each region the job runs in, or in `--region`. A run that starts while a newer version builds uses the deployed version. A run still queued when that build finishes uses the new one. A region that has never had a version deployed refuses the run. A region runs one run at a time, so a queued run starts once the active run ends. A paused job runs too and stays paused. Run now is not held to the 5-minute minimum between scheduled times. With `--wait` the command prints each run's result and exits with an error when one does not succeed.

```sh
loco resource run nightly-backup --env production --region us-ca-1 --wait
loco resource pause nightly-backup --env production
loco resource resume nightly-backup --env production
loco resource cancel nightly-backup --run 0199b6c4-5d1e-7f00-8000-000000000001
loco resource logs nightly-backup --run 0199b6c4-5d1e-7f00-8000-000000000001
```

`pause` stops scheduled runs in one environment without recording the scheduled times as missed; a run already going finishes. `resume` starts the schedule again without running the times it missed. `cancel --run` stops a pending or running run; a running run shows `canceled` once its cluster has stopped it, and a run that already ended stays as it is. `logs --run` prints the logs of every attempt of one run, from a minute before it started to a minute after it ended: the lines the log query `run:<run ID>` selects. A run that has not started yet has no logs.

`restart` refuses a job, and `scale` refuses `--replicas` on one; `--cpu` and `--memory` change the size of its runs.

## Secrets

`loco secret` manages the secrets of one environment; `--env` or `LOCO_ENV` selects it. Any service in the environment reads a secret through a variable that refers to it as `${{ secrets.NAME }}`; see [Variables and secrets](../deployment/loco-yaml.md#variables-and-secrets). `push` sends every `KEY=VALUE` line of a `.env` file (or stdin) in one call, `set` takes assignments on the command line, `unset` removes names and `list` shows names, versions, the services that read each one and who set it. No command prints a value, and `$NAME` in a `.env` file stays literal. Saving secrets leaves running replicas unchanged. Services get new values on their next deploy or restart. Jobs get them on their next run after a deploy, settings change, Run now, pause or resume. `set` and `push` name the resources whose latest deployment reads a changed value. They print `loco resource restart` for each service and `loco resource run` for each job, grouped by kind. `unset` refuses a name that the latest deployment of a service reads, and names those services; remove the reference and deploy them first. Setting, pushing and removing secrets needs write access to the workspace, and deploying a service whose variables read a secret needs read access to the workspace.

```sh
loco secret push --env production .env
loco secret set --env production API_KEY=abc123
loco secret unset --env production API_KEY
loco secret list --env production
```

## Container requirements

Applications run under Kubernetes' `restricted` Pod Security profile in a user namespace (`hostUsers: false`). The image's declared user can be a name, a numeric ID or root; an image without a `USER` runs as root inside the pod. Kubernetes maps each pod's users to a separate unprivileged range on the node. Privilege escalation remains disabled, all capabilities are dropped and seccomp uses the runtime default. The pod sets the `net.ipv4.ip_unprivileged_port_start=0` sysctl, so the process can listen on any port from 1 to 65535 without root or extra capabilities.

## Runtime environment

By default, the controller sets these variables in every application container:

| Variable | Value |
|---|---|
| `LOCO_APP_NAME`, `LOCO_RESOURCE_ID`, `LOCO_WORKSPACE_ID`, `LOCO_DEPLOYMENT_ID` | the application's identifiers |
| `LOCO_REGION`, `LOCO_ENVIRONMENT` | the region and environment the deployment targets |
| `LOCO_INTERNAL_DOMAIN`, `LOCO_PUBLIC_DOMAIN` | the in-cluster hostname, and the public hostname or an empty string |

The `LOCO_*` variables cannot be overridden. Automatic application SDK environment configuration is enabled by default. Set `observability.injectOtel: false` in `loco.yaml`, or turn off **Configure SDK environment** in the resource's Observability settings, to manage SDK configuration yourself.

When automatic environment configuration is enabled, Loco supplies these variables to instrumented applications whose SDK supports environment configuration:

| Variable | Value |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_PROTOCOL` | the region's OpenTelemetry collector over OTLP/HTTP (`http/protobuf`) |
| `OTEL_SERVICE_NAME` | the resource's slug, such as `checkout`; changing the slug restarts every replica |
| `OTEL_RESOURCE_ATTRIBUTES` | `deployment.environment.name` and `loco.deployment.id` |
| `OTEL_METRICS_EXPORTER`, `OTEL_LOGS_EXPORTER` | `none`, unless the application sets its own OTLP endpoint; Loco does not take [metrics or logs an application sends](#metrics-and-logs-an-application-sends) |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | `parentbased_traceidratio` at the resource's [trace sampling](#trace-sampling) rate, such as `0.1` for 10 percent |

A variable with the same name replaces that one default; Loco still injects the others. An endpoint the application sets for its metrics or logs also leaves that signal's exporter variable unset. Other OpenTelemetry variables, such as signal-specific exporter settings like `OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE` and `OTEL_LOG_LEVEL`, leave all the defaults in place.

Setting `injectOtel` to `false` removes the injected set on rollout and preserves user-supplied variables. It does not disable an SDK configured by the application or its image, or stop Loco from collecting telemetry sent to it. Loco does not inspect configuration inside the application or its image.

For data sent to Loco, the collector attaches workspace, environment and resource IDs from pod labels and drops application-supplied values for those IDs.

The collector preserves application-provided service identity. It does not infer `service.name`, `service.namespace`, `service.version` or `service.instance.id` from Kubernetes labels, workload names, namespaces or container images. Kubernetes identity remains available under the `k8s.*` attributes.

Each deployment records the variables it runs with, with their references to secrets unresolved. A redeploy or rollback runs the variables of the deployment it copies, and a canceled deployment's regions go back to the variables of the deployment that served them before. In `CreateDeployment`, the spec's environment map is the full set of variables; an empty map runs none.

The **Variables** row of the **Environment** group in a resource's settings lists the variables the active deployment runs with, as written. For a service deployed from the dashboard, it adds, edits and removes them, and saving redeploys every region of the environment with the new environment map. A variable reads a secret of the environment through `${{ secrets.NAME }}`. When regions of the environment run different variables, the section says so, and saving applies the list it shows to every region. For a service deployed from `loco.yaml`, the variables come from the file's `env` map and are read-only.

### Metrics and logs an application sends

Of the telemetry an application's SDK sends, Loco takes only traces. It measures CPU, memory, network and gateway traffic itself and reads logs from what containers print to stdout and stderr. An application that sends its logs with an SDK and prints none shows none in Loco. See [Collected log levels](#collected-log-levels) for the lines Loco reads and [Link a log line to its trace](#link-a-log-line-to-its-trace).

With `injectOtel` on, `OTEL_METRICS_EXPORTER=none` and `OTEL_LOGS_EXPORTER=none` turn those exporters off in SDKs that read the variables. The region's collector accepts metrics and logs from any other SDK without an error and drops them.

To send metrics or logs to a backend of your own, set the endpoint under `env`, as a plain value or a secret:

```yaml
services:
  web:
    env:
      OTEL_EXPORTER_OTLP_METRICS_ENDPOINT: https://otel.example.com/v1/metrics
      OTEL_EXPORTER_OTLP_LOGS_ENDPOINT: https://otel.example.com/v1/logs
```

With a signal's endpoint set, Loco leaves that signal's exporter variable unset and the SDK uses its own default. `OTEL_EXPORTER_OTLP_ENDPOINT` does this for both signals and moves traces to that backend too. An `OTEL_METRICS_EXPORTER` or `OTEL_LOGS_EXPORTER` the application sets always applies.

### Trace sampling

Each resource has one trace sampling rate in each environment, the percent of new traces Loco keeps. It defaults to 100. Set it with `observability.traceSampling` in `loco.yaml`, or, for a service deployed from the dashboard, in the **Trace sampling** field of the resource's **Observability** settings. Saving the field redeploys the service. For a service deployed from `loco.yaml`, or with `loco deploy` without a file, the settings show the rate read-only.

```yaml
services:
  web:
    observability:
      traceSampling: 10
```

Loco applies the rate in two places:

- The gateway decides whether to trace each request that reaches a public service from the internet, and passes that decision to the application in the `traceparent` header. When the caller already sends a `traceparent`, the gateway follows the caller's decision.
- With `injectOtel` on, Loco sets `OTEL_TRACES_SAMPLER` to `parentbased_traceidratio` and `OTEL_TRACES_SAMPLER_ARG` to the rate. The SDK follows the parent's decision for traced requests and samples new root traces, such as those from private services, jobs and app-to-app calls, at the same rate.

Setting `OTEL_TRACES_SAMPLER` or `OTEL_TRACES_SAMPLER_ARG` under `env` replaces Loco's value for the SDK; the gateway keeps the resource's rate. Check your SDK's configuration support and any sampler set in application code, which overrides the environment.

The gateway's spans, access logs and metrics belong to the application they route to, under the service name `loco-gateway` and with the resource attribute `loco.platform.component: loco-gateway`. They carry no Kubernetes identity of the gateway's pods. The gateway names a span after the request method: `GET` for the request it receives and `GET upstream` for the request it sends to the application. The trace viewer shows the gateway's spans as their own resource, `loco-gateway`, with its own colour. The workload collector stores only the gateway metrics `envoyProxy.metrics` lists: `cluster.upstream_rq_completed`, `cluster.upstream_rq_xx`, `cluster.upstream_cx_rx_bytes_total` and `cluster.upstream_rq_time`, which the Metrics page and `loco metrics` read. On a self-hosted worker, `envoyProxy.serviceName` sets the name, and `platformServices` lists the service names and the attributes the workload collector drops from their records.


## Collected log levels

Container stdout and stderr records keep their original message. When a record has no severity, the collector extracts a string `level`, `severity` or `severityText` from a JSON object, a leading level such as `[WARNING]`, or a `level=warn` field. A timestamp such as `2026-10-19T12:00:00Z`, `2026/10/19 12:00:00` or `[2026-10-19 12:00:00 +0000]`, and after it an optional bracketed process ID such as `[1]`, can precede a leading level, as in nginx and gunicorn logs; terminal color codes do not affect detection. `warning` becomes `WARN`, `notice` becomes `INFO`, and a leading `panic` becomes `FATAL`; trace, debug, info, error and fatal levels are also recognized, without regard to case. Existing severity is preserved.

The collector drops empty lines and joins a multi-line entry into one record: lines that start with whitespace, Java `Caused by:` lines and the lines of a Go panic or goroutine trace continue the line before them. A Go panic therefore arrives as one `FATAL` record that holds its whole stack trace.

A stderr line that names no level is `ERROR`; one that names a level, such as `INFO`, keeps it. Other lines with malformed JSON, an unknown level or no recognized level remain unclassified and appear as INFO in the dashboard. A word such as “warning” inside an ordinary message does not set its severity.

### Link a log line to its trace

Print each log entry as one line of JSON with the active span's IDs in top-level `trace_id` and `span_id` strings, 32 and 16 hexadecimal characters:

```json
{"level":"info","message":"order placed","trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"b7ad6b7169203331"}
```

The dashboard then links the line to its trace, and `trace:` in a [log query](../reference/log-queries.md) finds it. The stored message is the whole line. Other field names, IDs nested in another object and IDs in a plain text line set no link; such a line is still stored and can be searched by its text.

## Public, private and worker applications

An application with a domain is public: the gateway routes its hostname to the application. An application with a `port` and without a domain is private: it accepts connections only from inside its workspace, through its [private hostname](../deployment/loco-yaml.md#private-service-discovery). To deploy a private application, leave `domains` off the service in `loco.yaml`:

```yaml
services:
  cart:
    image: ghcr.io/acme/cart:2.1.0
    port: 7070
    regions:
      us-ca-1: { cpu: 100m, memory: 256Mi, replicas: { min: 1, max: 1 } }
```

An application without a `port` is a worker, such as a queue consumer: it runs, scales and writes logs like any other and makes outbound connections, but it has no hostname, takes no traffic and gets no readiness probe. Leave out `port` to deploy one:

```yaml
services:
  worker:
    image: ghcr.io/acme/worker:1.4.2
    regions:
      us-ca-1: { cpu: 100m, memory: 256Mi, replicas: { min: 1, max: 1 } }
```

`loco deploy` prints that a private application has no public URL and that a worker takes no traffic, and `loco resource status` shows `URL: none` for both. In the dashboard, the New service drawer on the Resources page offers the same choice with its Public switch. Its Port field starts with the port the application declares with `EXPOSE`: the image config's for a container image, or the Dockerfile's on the chosen branch for a repository. With several exposed TCP ports, it takes the lowest. From a Dockerfile it reads the port numbers in the last stage: a port written as a variable, one only an earlier stage or the base image exposes, and one in a repository built with Railpack leave the field empty. Type another port to change it. A public service needs a port; with Public off, clear the field to create a worker. Adding, changing or removing the domain of a running application updates its route right away; removing the domain makes it private.

Every public hostname is served over HTTPS. The gateway answers a plain HTTP request with a 308 redirect to the same host and path over HTTPS, which keeps the method and body, and the application never receives it.

The Loco gateway serves a branded HTTP 404 page when no application route matches a hostname under an app domain. The page distinguishes an unknown application domain from a registered domain with no matching route. The browser URL stays unchanged. Responses from deployed applications, including their own 404 pages, pass through without replacement.

## Investigate a rollout

Use application status to find whether a deployment is progressing or ready. Each environment section shows its public URL, or `none` when it has no domain. `loco resource open <name>` prints that URL for the environment `--env` or `LOCO_ENV` names and opens it in the browser. `loco resource status` shows a status for each environment the application runs in, and for each region its ready and desired replicas, its deployment and the reason a region is not ready. The ready count covers the ready replicas of every version and stops at the desired count, so a region with one desired replica reads `1/1`, not `2/1`, while a rollout overlaps old and new replicas. The region status also names its serving deployment: the one with the most ready replicas, the live deployment and then the newest on a tie.

- Healthy: ready replicas of any version cover every desired replica.
- Deploying: a first rollout has no ready replica yet.
- Degraded: some replicas or regions are not ready.
- Unavailable: no replica is ready.
- Unknown: the cluster running a region has missed three heartbeats, or reports that it is unhealthy, so its last report is not trusted. The agent sends its heartbeats on the same stream as its replica reports, at the interval the API sets with `LOCO_AGENT_HEARTBEAT_INTERVAL` (30 seconds by default), so a region goes Unknown 90 seconds after that stream drops. Loco places no new deployments on such a cluster until it heartbeats again.

A replacement keeps the previous running deployment running until the replacement is fully available. The previous deployment then becomes superseded. If the replacement fails, the previous deployment stays running. Replacing a deployment that never had every replica available cancels it, even one that shows `running`. A restart returns a deployment to deploying until its new revision is available.

Below each environment, `loco resource status` lists every replica of each region: its state, restarts, last exit (such as `OOMKilled (137) 5m ago`), age and node. A replica that restarted and is not serving reads `Restarting (2/5)`: the restarts its [failure policy](../deployment/loco-yaml.md#failure-policy) counts against the `on-failure` budget, or `Restarting (2)` under `always`. While a region reads Unknown, the list keeps the cluster's last report and ends with when it was sent. `--output json` includes the same replicas, with each replica's start time and last exit reason, exit code and finish time.

The controller reports each replica's state and the rollout's current problem, availability and deploy deadline. Replica states include scheduling, starting, serving, failing and shutdown outcomes. A problem carries one reason, a fixed message and specific diagnostic detail. Region messages and runtime notices use that problem. Reconciliation continues after a failure. A stopped version stays stopped until a restart, redeploy or rollback places a new revision.

The status comes from the replicas the cluster reports ready, not from the deployment record. A rollout stops no previous replica before a new one has stayed ready for the worker cluster's `controller.minReadySeconds` (5 seconds by default), so a redeploy whose new replicas fail leaves the application Healthy while every previous replica still serves, and the region shows the failure. Public routes and private port 80 continue reaching each ready replica on its own application port during port changes. The failed deployment remains the region's current deployment, and the region status names the previous one as its serving deployment. See [Failure policy](../deployment/loco-yaml.md#failure-policy). Read Loco events for runtime problems, then inspect logs for application startup failures. The dashboard provides another view of the same applications.

The dashboard shows **Desired deployment** separately from **Serving deployments**. The serving list counts the ready, non-terminating replicas in each cluster's latest accepted report and identifies each replica's own deployment. An older deployment can keep serving while a new build is pending, after a failed rollout, or while a retiring cluster finishes deleting its workloads. Several deployments can serve during a rollout. Until a cluster reports the new revision, the dashboard keeps its last reported serving identities. Suspension clears those identities until a fresh report arrives after resumption. A replacement placement starts without a serving report. Historical deployment details keep their historical replica snapshots. Deployment-history and build-image retention preserve the last reported deployment context and versions with live replicas, including replicas that may become ready later. Those versions become eligible for cleanup after a newer report replaces them or workload deletion is acknowledged.

During a successful rollout, Kubernetes delays signaling a retiring service container by the worker chart's `controller.drainSeconds` (5 seconds by default). This native preStop sleep lets routing withdraw the endpoint while the process still accepts traffic. The process then retains Kubernetes' normal 30-second shutdown budget. Portless workers have no added delay. Increase the cluster's drain window when routing needs longer; a stalled control plane or routing update can outlast it. The hook applies to replacement Pods, so changing the controller setting rolls serving Pod templates and cannot protect old Pods retroactively.

A service or job with a [volume](volumes.md) gets the stop signal at once and has 120 seconds to write its data out before Kubernetes kills it. A process that exits sooner is not held up. The next replica starts only after the old one has ended, so nothing serves in between. A database that is killed recovers from its log on the next start.

`loco resource events <name>` lists one resource's Loco events in the selected environment, oldest first; `loco event list` lists every resource's events, or those of the resources it names, and adds a resource column when it shows more than one. `--env` or `LOCO_ENV` selects the environment; a workspace with a single environment uses it, and a workspace with several fails without one. Use `--limit 20` to show the 20 newest events, `--since 1h` to show events from the last hour, `--type` (repeatable) to keep the events of those types, such as `--type resource.degraded --type resource.recovered`, `--request` to keep the events one request caused, or `--output json` for event IDs, producers, observation times and structured data. The table shows each event's time, type, producer and message. `--follow` prints the events, then checks for new ones every 5 seconds and prints them, one JSON object per event with `--output json`; it carries on after a dropped connection without repeating an event, and Ctrl-C stops it. The event history records transitions: `resource.degraded` when a runtime problem changes, and `resource.recovered` when it clears. Repeated reports of the same problem do not add events. A `resource.degraded` event's `message` is the problem's sentence, and its `data` carries `detail`, the cause in plain words, and `exitCode`, `restarts` and, under a restart limit, `maxRestarts` when the replica reported them. `loco event list` and `loco resource events` print those numbers after the message. A replica that restarted keeps its `restarting` or `out_of_memory` problem until it has gone the worker cluster's `controller.healthyAfterSeconds` (5 minutes by default) without another restart. A replica that restarts more often than its service's [failure policy](../deployment/loco-yaml.md#failure-policy) allows, 2 times without staying up for the health window by default, reports `restarts_exhausted`. Until its version proves itself, that stops the version; once the version has served on every replica for the health window without a restart, the replica keeps running and the deployment is `degraded` until the replica stays up for the health window again. A new version with `InvalidImageName` stops immediately and its deployment fails, even under the `always` restart policy. Loco removes its replicas and keeps the previous version serving when one is available. Fix the image or settings, then restart, redeploy or roll back. `CreateContainerConfigError`, image pull failures, scheduling shortages and runtime errors can recover, so they keep retrying under the failure policy and deploy timeout. A new version that is not healthy within its deploy timeout, 10 minutes by default and configurable from 1 to 60 minutes, stops with `deploy_timeout`. The deadline stop carries the current problem's detail, including the kubelet message for a config error. The previous version takes its place, and the deployment fails, when its replicas are still running or when it proved itself by serving on every replica for the health window without a restart. A deploy timeout with nothing to fall back to also fails the deployment. A restart stop with nothing to fall back to, including a version restarted after it stopped, leaves the service with no replicas, and its deployment fails until `loco resource restart`, a redeploy or a rollback starts it again with a fresh budget. A running deployment whose replica restarted or stopped being ready is `degraded` until the controller reports it healthy again.

Each restart adds an activity entry that names its cause and, under `on-failure`, the budget, printed by `loco deploy --wait` as `Restarted (exit code 1, 1 restart, limit 2)` after an exit, `Restarted after failing its health check (2 restarts, limit 2)` or `Restarted after running out of memory (1 restart, limit 2)`; the API returns the sentence, the exit code, the restarts and the budget as separate fields. The kubelet records the liveness kill as an event that can arrive after the restart, so an entry written before it arrives names the exit instead.

Runtime events use the deployment's problem reason, such as `restarting`, `restarts_exhausted`, `deploy_timeout`, `out_of_memory`, `image_pull_failed`, `unschedulable` or `health_check_failing`. Each event names its producer, the cluster's agent for runtime events, and carries its reason and message beside a placement ID and region in its data, with organization, workspace, resource and environment IDs for filtering. The dashboard's events drawer and warning count use this history; its restarts card shows recent logs for the affected resource, environment and region. Kubernetes reasons and replica names are not included in events.

`EventService.ListEvents` reads the operational events of one organization, workspace or resource, optionally one environment and a time range. Its `filter` field keeps the events whose type, severity, region, reason, producer or resource name is one of the values given for that key; keys combine, and values of one key are alternatives. `include_facets` counts the values of each key, ignoring `filter`. An operational event is what a component observed, such as a build failing or a replica crashing. It names its producer, never a person: a cluster's `agent`, `builder` or `controller` with the cluster's ID, the `api`, or the `scheduler` that runs Loco's background jobs. The dashboard grades an event `error` for a failed build or deployment, `warning` for a degraded resource and `normal` otherwise. Who did what is in the [audit log](audit-log.md) instead.

Each build and deployment names the audit record that requested it, and the one that canceled it. Their `requested_by` and `canceled_by` fields carry that record's principal: its type, ID, name, email and credential as they were when the record was written, so renaming or deleting the user or revoking the token leaves them unchanged. Only `avatar_url` is read live: the user's current picture, empty once the user is deleted or for a token. A deployment that a newer one replaced before it ran is canceled by principal `system`. A build or deployment a GitHub push started is requested by principal `system` with the pusher's GitHub login as its name. An event about a build or deployment carries its `initiator`, the principal that requested that build or deployment; the event's producer is still what observed it.

```sh
loco web
```

To define services and their domains, see [loco.yaml](../deployment/loco-yaml.md).
