---
title: "API environment"
---

The API reads its configuration from environment variables at startup. This page lists every variable it reads, with its default and effect. An invalid value stops the API at startup with an error naming the variable. Durations are Go durations such as `30s`, `5m` or `168h`.

The `loco-control-plane` chart sets some of these from typed values and passes the rest from the `api.env` values or the API environment Secret; its [README](https://github.com/team-loco/loco/blob/main/charts/loco-control-plane/README.md) names which. `api/config.go` holds the defaults.

## Server

| Variable | Default | Effect |
| --- | --- | --- |
| `APP_ENV` | empty | `PRODUCTION` writes JSON logs to stdout at `LOG_LEVEL` and refuses CORS requests from loopback origins. Any other value writes human-readable logs to stderr. The installer supplies this through `api.env` or the API environment Secret. |
| `APP_PORT` | empty | Listen address, such as `:8000`. Empty listens on port 80. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`, for the JSON logs of `APP_ENV=PRODUCTION`. |
| `GOMEMLIMIT` | none | Go runtime soft memory limit, such as `900MiB`. The chart sets it to the container memory limit. `GOMAXPROCS` follows the container CPU limit, at least 2, without being set. |
| `PPROF_ADDR` | empty | Address of a Go pprof server. Empty runs none. |
| `CORS_ALLOWED_ORIGINS` | empty | Comma-separated browser origins allowed to call the API. The `WEB_URL` origin is always allowed. |
| `WEB_URL` | empty | Dashboard origin. Required when `AUTH_ISSUERS` configures a dashboard client; invitation links point at it. |
| `LOCO_TRUSTED_PROXY_HOPS` | `0` | How many proxies in front of the API append the address they received a request from to `X-Forwarded-For`. The API shows the entry that many places from the right as a session's address; `0` uses the connection's address. The chart sets `1` for its gateway. The gateway must itself see the client's address: see [Client addresses](installation.md#client-addresses). |
| `LOCO_TRUST_TRACE_PARENT` | `false` | Continue the trace a request arrives with: the API's spans become children of the caller's span. Set it only when every request passes through a gateway that strips the client's `traceparent` and starts the trace itself. The chart sets it when gateway tracing is on. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | empty | OTLP/HTTP endpoint for the API's own traces and Go runtime metrics. Tracing is off while this and `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` are both empty; metrics are off while this and `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` are both empty. A backend that accepts only traces belongs in `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, which leaves metrics off. The OpenTelemetry SDK reads its other `OTEL_*` variables too. |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | empty | OTLP/HTTP endpoint for traces only. |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | empty | OTLP/HTTP endpoint for metrics only. The API exports Go runtime metrics: memory, garbage collection goal, goroutine count and scheduler latency (`go.schedule.duration`). |
| `OTEL_PROPAGATORS` | `tracecontext,baggage` | Trace context formats the API reads from requests and writes to outgoing calls: `tracecontext`, `baggage`, `b3`, `b3multi`, `jaeger`, `xray`, `ottrace` or `none`. Each request starts its own trace and links to the caller's span, so a client cannot choose the trace a request joins or whether it is sampled. |

## Database

The API's client connection pool connects directly to PostgreSQL unless `DATABASE_POOL_ADDRESS` is set. For external PostgreSQL, this variable is unset by default and PgBouncer is optional. The bundled PostgreSQL chart enables PgBouncer and supplies this variable by default; set `postgres.pooler.enabled: false` to disable its pooler. See [PostgreSQL connection pooling](installation.md#postgresql-connection-pooling) for configuration examples.

| Variable | Default | Effect |
| --- | --- | --- |
| `DATABASE_URL` | required | PostgreSQL connection string. Startup migrations run over it, so use a direct connection. |
| `DATABASE_POOL_ADDRESS` | unset | Optional transaction pooler address (`host:port`). Ordinary queries use this address with `DATABASE_URL`'s credentials, database and TLS settings. Startup migrations still connect directly. PgBouncer needs `max_prepared_statements > 0`. The API sets default statement and transaction timeouts for its role in this database; all API replicas must use the same statement timeout. |
| `DATABASE_LISTEN_URL` | `DATABASE_URL` | Direct connection for notification listeners, including River, and River migrations. |
| `DATABASE_MAX_CONNS` | `25` | Largest connection pool size. Each API replica also opens up to 2 direct connections to record system elevation reaches. |
| `DATABASE_MIN_CONNS` | `20` | Connections the pool keeps open, so a burst of queries from a page load finds them ready. Must not exceed `DATABASE_MAX_CONNS`; unset, it is 20 or `DATABASE_MAX_CONNS`, whichever is smaller. Each API replica holds this many client connections; a transaction pooler shares fewer PostgreSQL backends among them. |
| `DATABASE_STATEMENT_TIMEOUT` | `15s` | PostgreSQL `statement_timeout` for ordinary queries. When pooling, recycle PgBouncer server connections after changing it; startup refuses a backend with the old timeout. PostgreSQL also ends any API transaction after one minute, whatever this is set to. |

## Sign-in and tokens

| Variable | Default | Effect |
| --- | --- | --- |
| `AUTH_ISSUERS` | empty | JSON array of OpenID Connect issuers, each with `issuer`, `audience` and `web`, the client people sign in with. Everyone signs in through the first issuer that has `web`; the API ignores the others. If no issuer has `web`, nobody can sign in. API calls take Loco sessions and tokens, not tokens the issuer signs. See [installation](installation.md#register-the-dashboard-with-your-identity-provider). |
| `AUTH_SIGNUP_MODE` | `open` | `closed` refuses sign-in to anyone without an account. |
| `LOCO_SYSTEM_ADMINS` | empty | Comma-separated emails that become system admins on their first verified sign-in. See [installation roles](../operations/self-hosting.md#installation-roles). |
| `LOCO_SYSTEM_READERS` | empty | Comma-separated emails that become system readers on their first verified sign-in. An email cannot appear in both lists. |
| `INVITATION_TTL` | `168h` | How long an organization invitation stays open. |
| `LOCO_API_TOKEN_MAX_LIFETIME` | `8760h` | Longest lifetime of an API token, at least one second. See [API token lifetime](../operations/access.md#api-token-lifetime). |
| `LOCO_SESSION_ACCESS_TOKEN_LIFETIME` | `1h` | Lifetime of a session access token. |
| `LOCO_SESSION_REFRESH_TOKEN_LIFETIME` | `168h` | Lifetime of a session refresh token, and so of a session nobody uses. |
| `LOCO_SESSION_REFRESH_REUSE_GRACE` | `10s` | How long after a session refresh the old refresh token still counts as a concurrent refresh, such as a second browser tab, and keeps the session. Later reuse revokes the session. |
| `LOCO_TOKEN_LAST_USED_INTERVAL` | `5m` | Least time between two writes of a token's last-used time or a member's last sign-in. |
| `LOCO_STREAM_AUTH_INTERVAL` | `5s` | Time between access rechecks of an open stream. See [open streams](../operations/access.md#open-streams-and-access-changes). |
| `LOCO_STREAM_AUTH_TIMEOUT` | `2s` | Limit on each stream access recheck; at most `LOCO_STREAM_AUTH_INTERVAL`. |
| `LOCO_MAX_STREAMS` | `500` | Log tails and deployment watches one API instance holds open; it refuses more with `ResourceExhausted`. The chart sets it from `api.streams.maxPerReplica`. |
| `LOCO_MAX_CALLER_STREAMS` | `50` | Streams one caller holds open on one API instance; it refuses more with `ResourceExhausted`. The chart sets it from `api.streams.maxPerCaller`. |

### Sign-ins in progress

A dashboard sign-in, `loco login` and `loco login --device` keep their state in PostgreSQL between requests, so any API replica can finish a sign-in another one started. A dashboard sign-in stays open for 5 minutes and a device sign-in for 10, until it finishes. At most 1,000 sign-ins are in progress at once; starting one more drops the oldest, which then has to start again. The table holding them is not written to the write-ahead log, so sign-ins in progress are lost if the database restarts after a crash or fails over; users start them again.

## Clusters and agents

| Variable | Default | Effect |
| --- | --- | --- |
| `LOCO_TARGET_PLATFORM` | `linux/amd64` | Processor applications are built for and run on: `linux/amd64` or `linux/arm64`. |
| `LOCO_AGENT_HEARTBEAT_INTERVAL` | `30s` | Interval agents send heartbeats at. A cluster that misses three is treated as silent. An agent that receives nothing from the API for three intervals opens a new sync stream. |
| `LOCO_AGENT_ASSERTION_MAX_LIFETIME` | `5m` | Longest lifetime the API accepts on an agent's signed cluster assertion. |
| `LOCO_CLUSTER_JOIN_TOKEN_TTL` | `1h` | Default lifetime of a cluster join token. See [cluster enrollment](cluster-attachment.md). |
| `LOCO_CLUSTER_JOIN_TOKEN_MAX_TTL` | `168h` | Longest lifetime a join token may request. Must be at least `LOCO_CLUSTER_JOIN_TOKEN_TTL`. |
| `LOCO_APPLY_ATTEMPTS` | `2` | Times the API sends a deployment a cluster fails to apply before it marks the deployment failed, 1 to 10. |
| `LOCO_APPLY_RETRY_DELAY` | `300` | Seconds between those sends. |
| `LOCO_WORKSPACE_NAMESPACE_GRACE` | `24h` | How long an environment keeps its namespace after its last placement leaves a cluster. The agent deletes the namespace once its Applications finish cleanup. Deleted environments are excluded immediately. |
| `LOCO_DNS_NAMESPACE` | empty | Namespace of the control plane's cluster where the API writes the workers' DNS records as external-dns `DNSEndpoint` objects. Empty writes none. See [DNS records](installation.md#dns-records). |
| `LOCO_DNS_DOMAINS` | empty | Comma-separated domains the workers' DNS records may be under, required with `LOCO_DNS_NAMESPACE`. The API skips and logs a record for any other name. |

## Buckets

| Variable | Default | Effect |
| --- | --- | --- |
| `LOCO_BUCKET_LINK_TTL` | `1h` | Default lifetime of a download link to a bucket object, from `1m` to `168h`. It applies when `GetBucketObjectURL` is called without a `lifetime`, as the console's **Download** does, and the console preselects it for **Copy link**. It is not a maximum: a request may ask for up to 7 days. |

## Builds and images

| Variable | Default | Effect |
| --- | --- | --- |
| `LOCO_SOURCE_BUCKET` | empty | S3 bucket that holds uploaded build sources. Empty turns source builds off. |
| `LOCO_SOURCE_BUCKET_ENDPOINT` | empty | S3 endpoint URL. Empty uses the AWS S3 endpoint of the region. |
| `LOCO_SOURCE_BUCKET_REGION` | empty | Bucket region. Required with a bucket. |
| `LOCO_SOURCE_BUCKET_ACCESS_KEY_ID` | empty | Access key ID. Required with a bucket. |
| `LOCO_SOURCE_BUCKET_SECRET_ACCESS_KEY` | empty | Secret access key. Required with a bucket. |
| `LOCO_SOURCE_BUCKET_FORCE_PATH_STYLE` | `false` | Use path-style bucket URLs. |
| `LOCO_SOURCE_MAX_BYTES` | `209715200` | Largest source upload in bytes (200 MiB). |
| `LOCO_SOURCE_MAX_CONTEXT_BYTES` | `1073741824` | Largest extracted size of a source the API downloads from GitHub, in bytes (1 GiB). Keep it at the worker's `builds.maxContextSize`, which bounds uploaded sources. |
| `LOCO_SOURCE_MAX_CONTEXT_FILES` | `200000` | Most entries in a source the API downloads from GitHub. Keep it at the worker's `builds.maxContextFiles`. |
| `LOCO_SOURCE_SWEEP_INTERVAL` | `10m` | How often the source sweeper runs. |
| `LOCO_SOURCE_SWEEP_UPLOAD_GRACE` | `1h` | Time after the upload URL expires before a build still waiting for its source fails. |
| `LOCO_SOURCE_SWEEP_BUILD_BATCH` | `100` | Builds the source sweeper expires, and finished builds whose source it deletes, per run. |
| `LOCO_SOURCE_SWEEP_ORPHAN_MIN_AGE` | `24h` | Age a bucket object with no build must reach before the sweeper deletes it. |
| `LOCO_SOURCE_SWEEP_ORPHAN_PAGE_SIZE` | `1000` | Bucket objects listed per page when looking for orphans. |
| `LOCO_SOURCE_SWEEP_ORPHAN_MAX_PAGES` | `5` | Pages of bucket objects checked per run. |
| `LOCO_PUBLIC_IMAGE_MAX_BYTES` | `1073741824` | Largest compressed size of a prebuilt public image in bytes (1 GiB). |
| `LOCO_IMAGE_RESOLVE_TIMEOUT` | `15s` | Limit on resolving a prebuilt image to its digest. |
| `LOCO_IMAGE_RETENTION` | `5` | Newest succeeded build images kept per resource. `0` turns image deletion off. |
| `LOCO_IMAGE_SWEEP_INTERVAL` | `6h` | How often the image sweeper runs. |
| `LOCO_IMAGE_SWEEP_BUILD_BATCH` | `100000` | Most builds whose image the sweeper deletes per run. |
| `LOCO_IMAGE_SWEEP_REPOSITORY_BATCH` | `100` | Registry repositories the sweeper lists per request. Each run checks every repository for stale tags. |
| `LOCO_IMAGE_SWEEP_TAG_BATCH` | `100000` | Most stale tags the sweeper deletes per run. |
| `LOCO_IMAGE_SWEEP_TAG_MIN_AGE` | `1h` | Age a stale build tag must reach before the sweeper deletes it. |

## GitHub

Set all five `LOCO_GITHUB_APP_*` and `LOCO_GITHUB_CLIENT_*` variables to turn GitHub deploys on; with none set they are off. `locoadm github-app create` creates the GitHub App with the settings below and writes these variables and `LOCO_GITHUB_WEBHOOK_SECRET` to a new file:

```sh
locoadm github-app create --api https://api.example.com --web https://app.example.com \
  --name "Example Loco" --org example-org --output ./github.yaml
```

It opens a page in your browser that sends GitHub the app's settings; create the app there and GitHub returns to the command, which writes the file with mode `0600` and prints the app's install URL and the matching [`api.github` chart values](https://github.com/team-loco/loco/blob/main/charts/loco-control-plane/README.md). Paste the file's lines under `stringData` in the API environment Secret, `secrets/api-env.yaml` in the directory `locoadm init` writes. Without `--org` your personal account owns the app; `--public` lets other GitHub accounts install it. `--github-url` and `--github-api-url` take the same values as `LOCO_GITHUB_URL` and `LOCO_GITHUB_API_URL` for GitHub Enterprise Server, and the file sets those variables too when they differ from the defaults. The command refuses an output path that exists and prints no secret.

To create the app by hand instead, give it these settings:

- Setup URL and callback URL: `<dashboard URL>/github/setup`, with **Request user authorization (OAuth) during installation** off. Connecting an account starts on GitHub's authorize page, which returns to the callback URL; the dashboard then lists the accounts the app is installed on and opens the install page when there is none to connect. An install returns to the setup URL, and the dashboard sends the user through the authorize page again to check the new account.
- Permissions: **Contents** (read), **Metadata** (read) and **Pull requests** (read and write, to comment on a pull request where its preview runs) on repositories, and **Members** (read) on organizations. Only an admin of the account the app is installed on can connect it, and **Members** lets the API check that user's role.
- Webhook and the **Push** and **Pull request** events, as [push-to-deploy](#push-to-deploy) and [pull request previews](../deployment/previews.md#pull-requests) describe.

| Variable | Default | Effect |
| --- | --- | --- |
| `LOCO_GITHUB_APP_ID` | empty | The GitHub App's ID. |
| `LOCO_GITHUB_APP_SLUG` | empty | The app's URL name, as in `https://github.com/apps/<slug>`. |
| `LOCO_GITHUB_APP_PRIVATE_KEY` | empty | The app's private key in PEM, as GitHub downloads it. |
| `LOCO_GITHUB_CLIENT_ID` | empty | The app's OAuth client ID. |
| `LOCO_GITHUB_CLIENT_SECRET` | empty | The app's OAuth client secret. |
| `LOCO_GITHUB_API_URL` | `https://api.github.com` | GitHub's REST API, or a GitHub Enterprise Server's. |
| `LOCO_GITHUB_URL` | `https://github.com` | GitHub's web host, for the authorize and install pages and the OAuth code exchange. |
| `LOCO_GITHUB_WEBHOOK_SECRET` | empty | The app's webhook secret. Set it to turn push-to-deploy on; it needs the five app variables. |

### Push-to-deploy

With `LOCO_GITHUB_WEBHOOK_SECRET` set, the API receives the app's webhook deliveries at `POST /github/webhook`; without it that path answers 404, and the rest of the GitHub integration works as before. Push-to-deploy also needs builds: a source bucket and `LOCO_REGISTRY_HOST`. `locoadm github-app create` sets up the app's webhook. For an app created by hand, open its settings on GitHub and:

1. Turn **Webhook** on and set the webhook URL to `<API URL>/github/webhook`, where the API URL is the address the CLI uses (`https://<dashboard host>/api/github/webhook` when the dashboard and the API share a hostname).
2. Set the content type to `application/json` and the webhook secret to the value of `LOCO_GITHUB_WEBHOOK_SECRET`.
3. Under **Permissions & events**, subscribe to the **Push** event. The app's existing **Contents** permission (read) covers it. For [pull request previews](../deployment/previews.md#pull-requests), also grant **Pull requests** (read and write) and subscribe to the **Pull request** event; each installation then accepts the new permission on GitHub before its pull requests get previews.

A push to a branch builds the pushed commit and deploys it to every service and job whose saved repository source tracks that repository and branch with auto-deploy on, in the source's environment, in every organization connected to the installation. It deploys to the regions that run the resource there, the way the dashboard's deploy of a saved source does, and deploys nothing to an environment where the resource does not run. Pushes count in the order they arrive, whatever order their deploys run in, so the environment ends on the last one. A push deploys nothing once the environment got another version of the resource after the push arrived: a later build, a rollback to another version or a deploy of another image. A push the API refuses, for example when no cluster accepts builds, shows as a failed build of the pushed commit with the refusal as its message and `build.failed` reason `push_refused`. The deploy resolves the variables of the deployment it replaces with read access to the resource's workspace, since the pusher has no Loco identity; the pushed code runs with those variables either way. Auto-deploy is on for a new source; `autoDeploy: false` in [`loco.yaml`](../deployment/loco-yaml.md#deploy-from-github), or `GitHubService.SetSource` with `auto_deploy: false` for a service no file manages, turns it off. Tag pushes, branch deletions and other events deploy nothing.

The API answers a delivery before it builds anything and refuses one without a valid `X-Hub-Signature-256` for the secret (401) or with a body over GitHub's 25 MB payload limit (413). It records each delivery's ID for seven days, longer than GitHub lets a delivery be redelivered, so a redelivery deploys nothing again. Deployments a push starts show the trigger `push` and the commit; their audit records name the system acting for the pusher's GitHub login, and their `deployment.created` events carry `githubLogin` and `commit`.

## Registry

| Variable | Default | Effect |
| --- | --- | --- |
| `LOCO_REGISTRY_HOST` | empty | Registry host that builds push to and applications pull from. |
| `LOCO_REGISTRY_PREFIX` | empty | Repository path prefix under the host. |
| `LOCO_REGISTRY_URL` | `https://` and `LOCO_REGISTRY_HOST` | Base URL the image sweeper calls. |
| `LOCO_REGISTRY_USERNAME` | empty | Registry user of the image sweeper in `static` mode. Without it, build images are never deleted. |
| `LOCO_REGISTRY_PASSWORD` | empty | Password of `LOCO_REGISTRY_USERNAME`. |
| `LOCO_REGISTRY_TIMEOUT` | `30s` | Limit on each registry request of the image sweeper. |
| `LOCO_REGISTRY_AUTH` | `static` | `static` or `token`. See [registry access](architecture.md#registry-access). |
| `LOCO_REGISTRY_TRANSIT_KEY` | empty | Transit key that signs registry access tokens. Required for `token`. |
| `LOCO_REGISTRY_TRANSIT_KEY_VERSION` | empty | Version of `LOCO_REGISTRY_TRANSIT_KEY` the API signs with. Required for `token`. |
| `LOCO_REGISTRY_TOKEN_SERVICE` | empty | Registry `service` name the token endpoint accepts. Required for `token`. |
| `LOCO_REGISTRY_ACCESS_TOKEN_LIFETIME` | `5m` | Lifetime of a registry access token. |
| `LOCO_REGISTRY_PULL_CREDENTIAL_LIFETIME` | `24h` | Lifetime of a workspace pull credential. |
| `LOCO_REGISTRY_CREDENTIAL_SWEEP_INTERVAL` | `10m` | How often the API deletes expired registry credentials. |

## Secrets and signing keys

[The secrets key provider](../operations/secrets-key-provider.md#configure-the-api) describes the Transit settings in full.

| Variable | Default | Effect |
| --- | --- | --- |
| `LOCO_SECRETS_TRANSIT_ADDR` | required | Base URL of the OpenBao or Vault server. |
| `LOCO_SECRETS_TRANSIT_MOUNT` | `transit` | Mount path of the Transit secrets engine. |
| `LOCO_SECRETS_TRANSIT_KEY` | required | Transit key that wraps secret data keys. |
| `LOCO_SECRETS_TRANSIT_AUTH` | required | `kubernetes` or `token`. |
| `LOCO_SECRETS_TRANSIT_KUBERNETES_MOUNT` | empty | Kubernetes auth mount. Required for `kubernetes`. |
| `LOCO_SECRETS_TRANSIT_KUBERNETES_ROLE` | empty | Kubernetes auth role. Required for `kubernetes`. |
| `LOCO_SECRETS_TRANSIT_KUBERNETES_TOKEN_FILE` | empty | ServiceAccount token file. Required for `kubernetes`. |
| `LOCO_SECRETS_TRANSIT_TOKEN` | empty | Server token. Required for `token`. |
| `LOCO_SECRETS_TRANSIT_CA_FILE` | system roots | PEM bundle that signs the server's certificate. |
| `LOCO_SECRETS_TRANSIT_TIMEOUT` | `10s` | Limit on each request to the server. |
| `LOCO_SECRETS_TRANSIT_STARTUP_TIMEOUT` | `30s` | Limit on the first login and the key checks at startup. |
| `LOCO_SECRETS_TRANSIT_RENEW_MARGIN` | `5m` | How long before the server token expires the API renews it. |
| `LOCO_SECRETS_TRANSIT_RENEW_RETRY` | `10s` | Wait after a failed renewal or login. |
| `LOCO_SECRETS_TRANSIT_CACHE_TTL` | `5m` | How long the API keeps an unwrapped data key in memory. |
| `LOCO_SECRETS_MAX_VALUE_BYTES` | `65536` | Largest secret value in bytes. |
| `LOCO_SECRETS_MAX_PLACEMENT_BYTES` | `786432` | Largest total size of the secrets one placement delivers, in bytes. |
| `LOCO_SECRETS_LOCK_TIMEOUT` | `10s` | How long a secret write waits for the locks on its environment and its environment key. |
| `LOCO_INGEST_TRANSIT_KEY` | required | Transit key that signs ingest tokens. |
| `LOCO_INGEST_TOKEN_LIFETIME` | `1h` | Lifetime of an ingest token. |

## Observability queries

| Variable | Default | Effect |
| --- | --- | --- |
| `CLICKHOUSE_URL` | empty | Read-only ClickHouse DSN. Empty makes the observability RPCs answer `Unavailable`. |
| `CLICKHOUSE_DB` | empty | ClickHouse database. Required with `CLICKHOUSE_URL`. |
| `CLICKHOUSE_MAX_CONNS` | `16` | Largest ClickHouse connection pool size, and the most queries one API replica runs at once. |
| `CLICKHOUSE_QUERY_TIMEOUT` | `10s` | Limit on each ClickHouse query, in whole seconds. |
| `LOCO_OBSERVABILITY_DEFAULT_LIMIT` | `1000` | Rows a query returns when it sets no limit. |
| `LOCO_OBSERVABILITY_MAX_LIMIT` | `10000` | Most rows a query may request. |
| `LOCO_OBSERVABILITY_MAX_BUCKETS` | `1440` | Most buckets of a bucketed query. |
| `LOCO_REQUEST_METRICS_MAX_GROUPS` | `10000` | Most time/region/path groups a path breakdown may produce. The query fails if it exceeds the limit. |
| `LOCO_REQUEST_METRICS_MAX_MEMORY_BYTES` | `268435456` | ClickHouse memory limit for one path breakdown. |
| `LOCO_REQUEST_METRICS_MAX_ROWS_READ` | `10000000` | Most log rows one path breakdown may scan. |
| `LOCO_OBSERVABILITY_MAX_TAIL_DURATION` | `30m` | How long a log tail stays open. |
| `LOCO_SYSTEM_RETENTION_DAYS` | `30` | Days the system tenant keeps each signal; installation-scope queries start no earlier. `GetConfig` reports it as `system_retention_days`. The chart sets it and the proxy's `SYSTEM_RETENTION_DAYS` from `platformTelemetry.retentionDays`. |

## Telemetry purge

| Variable | Default | Effect |
| --- | --- | --- |
| `LOCO_OBS_PROXY_URL` | empty | Base URL of the observability proxy's `PORT`, where the API calls `TelemetryService.Purge`. Deleting a resource, workspace or organization queues purges of its telemetry. Empty queues none. The chart sets it while `obsProxy.enabled` is true. |
| `LOCO_TELEMETRY_PURGE_DELAY` | `5m` | How long after a delete the purge of its telemetry runs. The proxy admits a deleted scope's records until it refreshes its cached placements, at most its `INGEST_PLACEMENT_CACHE_TTL` plus a 5-second control-plane call after the delete, or up to an hour while it cannot reach the API, and ClickHouse can flush an admitted asynchronous insert after the proxy's 5-second write has timed out. The purge covers only rows that exist when it starts, so keep the delay well above that cache time. |

## Events and webhooks

| Variable | Default | Effect |
| --- | --- | --- |
| `EVENTS_RETENTION` | `2160h` | How long operational events are kept. |
| `AUDIT_RETENTION` | `8760h` | How long audit records, closed invitations and ended [elevations](../operations/self-hosting.md#elevation) are kept. The API refuses to start when it is shorter than `EVENTS_RETENTION`. An audit record is deleted only after this time and only when nothing references it. |
| `WEBHOOK_TIMEOUT` | `10s` | Limit on each delivery attempt. |
| `WEBHOOK_RETRY_DELAYS` | `30s,2m,10m,1h,6h,24h` | Comma-separated waits between delivery attempts. |
| `WEBHOOK_ALLOW_PRIVATE_NETWORKS` | `false` | Allow workspace webhooks to use `http` URLs and deliver to private, loopback and link-local addresses. |

## Installation alerts

See [installation alerts](../operations/alerts.md) for the rules these thresholds set.

| Variable | Default | Effect |
| --- | --- | --- |
| `LOCO_ALERT_PENDING_FOR` | `5m` | How long a condition holds before its alert fires, and how long a firing alert's condition stays gone before it resolves. |
| `LOCO_ALERT_COLLECTOR_QUEUE_PERCENT` | `80` | Fill of a collector's export queue, in percent of its capacity, that alerts. |
| `LOCO_ALERT_POD_LIMIT_PERCENT` | `90` | CPU or memory use of a Loco pod, in percent of its limit, that alerts. |
| `LOCO_ALERT_AGENT_RECONNECTS` | `3` | Sync stream reconnects of one agent within the 5-minute lookback that alert. |
| `LOCO_ALERT_CLICKHOUSE_DISK_PERCENT` | `85` | Share of a ClickHouse disk in use, in percent, that alerts. |
| `LOCO_ALERT_OBJECT_STORE_PERCENT` | `80` | Share of a cluster's object store in use, in percent, that alerts. |
| `LOCO_ALERT_POSTGRES_CONNECTIONS_PERCENT` | `80` | Connections open to the database server, in percent of `max_connections`, that alerts. |
| `LOCO_ALERT_VOLUME_POOL_PERCENT` | `80` | Share of a server's volume pool in use, in percent, that alerts. |

## CLI and dashboard

`ConfigService.GetConfig` returns these to the CLI and the dashboard.

| Variable | Default | Effect |
| --- | --- | --- |
| `LOCO_RELEASE_VERSION` | the image's build version | Loco release the API reports as its version. Each release sets it through the control-plane chart value `api.releaseVersion`. |
| `MIN_CLI_VERSION` | empty | Oldest `loco` version the API supports, such as `v0.0.61`. Older CLIs print an update hint. |
| `LOCO_SCHEMA_URL` | `https://loco.build/schemas/loco.v1.json` | loco.yaml JSON schema that `loco infra init` references. The control-plane chart sets it to `/schemas/loco.v1.json` on the dashboard's hostname while the dashboard is enabled. |
| `LOCO_DEFAULT_REGION` | empty | Region code new services default to, such as `us-ca-1`. Empty uses the only region that has a cluster, and none once a second region has one. Ignored while no active cluster runs applications there; see [regions](regions.md#default-region). |
| `LOCO_DEPLOYMENT_MODE` | `self-hosted` | Who runs this install: `self-hosted` (an operator runs Loco themselves), `dedicated` (a single-tenant install run by the Loco team) or `multi-tenant` (the hosted service shared by many organizations). In `multi-tenant` the dashboard shows its landing page at `/` and a Spend card on the dashboard; in the others `/` goes to sign-in. The control-plane chart value `deploymentMode` sets it. Any other value stops the API at startup. |
| `ORG_LINKS` | empty | JSON array of up to 10 `{"label", "url"}` links the dashboard sidebar shows for each organization. A URL may contain `{orgId}`. |

## Service defaults

The API fills these into a service that leaves the field out. See [loco.yaml](../deployment/loco-yaml.md).

| Variable | Default |
| --- | --- |
| `LOCO_DEFAULT_CPU` | `100m` |
| `LOCO_DEFAULT_MEMORY` | `256Mi` |
| `LOCO_DEFAULT_DISK` | `128Mi` (see below; no service or job can set it) |
| `LOCO_DEFAULT_MIN_REPLICAS` | `1` |
| `LOCO_DEFAULT_MAX_REPLICAS` | `1` |
| `LOCO_DEFAULT_CPU_TARGET` | `70` (percent) |
| `LOCO_DEFAULT_PATH_PREFIX` | `/` |
| `LOCO_DEFAULT_IDLE_TIMEOUT` | `60` (seconds) |
| `LOCO_DEFAULT_HEALTH_PATH` | `/health` |
| `LOCO_DEFAULT_HEALTH_INTERVAL` | `30` (seconds) |
| `LOCO_DEFAULT_HEALTH_TIMEOUT` | `5` (seconds) |
| `LOCO_DEFAULT_HEALTH_FAIL_THRESHOLD` | `3` |
| `LOCO_DEFAULT_HEALTH_STARTUP_GRACE_PERIOD` | `0` (seconds) |
| `LOCO_DEFAULT_MAX_RESTARTS` | `2` (1 to 5, under the default `on-failure` restart policy) |
| `LOCO_DEFAULT_DEPLOY_TIMEOUT` | `600` (seconds, 60 to 3600) |
| `LOCO_DEFAULT_JOB_TIMEOUT` | `3600` (seconds a job's run may take, retries included, 1 to 86400) |
| `LOCO_JOB_MIN_INTERVAL` | `300` (seconds, at least 60; the shortest gap a job's schedule may leave between two scheduled times) |

`LOCO_DEFAULT_DISK`, `128Mi` by default, is the local disk every service and job container requests and is evicted past. No service or job can set it.

## Count limits

[Count limits](../operations/access.md#count-limits) describes what each limit counts.

| Variable | Default |
| --- | --- |
| `LOCO_LIMIT_ORGS_PER_USER` | `10` |
| `LOCO_LIMIT_WORKSPACES_PER_ORG` | `100` |
| `LOCO_LIMIT_MEMBERS_PER_ORG` | `500` |
| `LOCO_LIMIT_INVITATIONS_PER_ORG` | `100` |
| `LOCO_LIMIT_ENVIRONMENTS_PER_WORKSPACE` | `10` |
| `LOCO_LIMIT_RESOURCES_PER_WORKSPACE` | `100` |
| `LOCO_LIMIT_WEBHOOKS_PER_WORKSPACE` | `20` |
| `LOCO_LIMIT_TOKENS_PER_ENTITY` | `50` |
| `LOCO_LIMIT_SECRETS_PER_ENVIRONMENT` | `256` |
| `LOCO_LIMIT_DEPLOYMENT_HISTORY` | `100` |
| `LOCO_LIMIT_BUILD_HISTORY` | `100` |
| `LOCO_LIMIT_LOG_RETENTION_DAYS` | `365` |
| `LOCO_LIMIT_TRACE_RETENTION_DAYS` | `365` |
| `LOCO_LIMIT_METRIC_RETENTION_DAYS` | `365` |
| `LOCO_LIMIT_EXPIRED_TOKEN_RETENTION_DAYS` | `30` |
| `LOCO_LIMIT_SERVICES_PER_FILE` | `100` |
| `LOCO_LIMIT_JOB_RUN_HISTORY` | `1000` |
| `LOCO_LIMIT_BUCKET_STORAGE_GIB` | `1024` |
| `LOCO_LIMIT_VOLUME_STORAGE_GIB` | `1024` |
| `LOCO_LIMIT_MAX_VOLUME_SIZE_GIB` | `1024` |
| `LOCO_LIMIT_PREVIEWS_PER_WORKSPACE` | `5` |
| `LOCO_LIMIT_CONCURRENT_BUILDS_PER_ORG` | `5` |
