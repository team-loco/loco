---
title: "Connect to Loco"
---

A CLI session belongs to a Loco API host. Sign in to the instance that operates your applications:

```sh
loco login
```

The default API host is `https://api.loco.build`; the default dashboard is `https://loco.build`. Follow the sign-in instructions printed by the installed CLI. For noninteractive deployments, configure a [scoped API token in CI](../operations/access.md#deploy-from-ci-with-an-api-token).

With `loco login --device`, the CLI prints a link that opens the approval page with the code filled in, and the page's address with the code to type into it. The code expires 10 minutes after the CLI starts the sign-in; the CLI shows the time left, or the clock time without a terminal, and stops when it runs out. In terminals that support OSC 52 it also copies the code to the clipboard.

An account that belongs to no organization gets one on its first sign-in from the CLI or the dashboard, named after the account (`Ada's Org`, or `ada@example.com's Org` without a profile name), with a `default` workspace.

An account signs in through the identity that created it: the same identity-provider account each time. If sign-in fails, check that you selected the correct identity-provider account and verified its email address, or contact the instance administrator.

If your account is suspended, the dashboard shows “Your account is suspended” and stops sign-in. Contact your Loco administrator to restore access.

Create API tokens with a saved login; a token in `LOCO_TOKEN` cannot create tokens. Organization, workspace and resource tokens require `admin` on their owner; personal tokens require `user:write` on the caller's own account. Requested scopes cannot exceed the caller's current permissions or the owner's hierarchy.

## Staging

```sh
loco login --host https://api.staging.loco.build
loco config set webHost https://staging.loco.build
loco web
```

The CLI saves the host used for login. Later commands use that host. Sign in again when switching instances; a staging session does not sign you into production.

## Dedicated and self-hosted instances

Use `loco login --host` with the API URL supplied by the instance operator, and set `webHost` to that instance's dashboard URL. [Deployment modes](../deployment/modes.md) explains who operates each instance.

## Return to production

```sh
loco login --host https://api.loco.build
loco config set webHost https://loco.build
```

For commands supported by your installed release, run `loco help`.

## Deploy without a file

Run `loco deploy` in an application directory that has no `loco.yaml` to deploy one service with API defaults, without writing a configuration file:

```sh
loco deploy
loco deploy --name web --port 8080 --yes
```

The CLI uses the API's default region and resources. Without `--port` the service runs as a worker and takes no traffic. With `--port` it also gets a public hostname under an app domain: the service name with a four-letter suffix. In a terminal it asks for the service name; without a terminal it uses the directory name unless `--name` is set, and needs `--yes`. It uploads the directory and builds it with the `Dockerfile` at its root when there is one, and with [Railpack](https://railpack.com) otherwise; see [`loco.yaml`](../deployment/loco-yaml.md#plan-apply-and-deploy) for what the upload leaves out.

| Flag | Effect |
| --- | --- |
| `--name` | Service name; defaults to the directory name |
| `--port` | Port the application listens on; the service gets a public hostname |
| `--region` | Region; defaults to the API's region |
| `--domain` | Public hostname in place of the generated one |
| `--private` | No public hostname |
| `--dockerfile` | Dockerfile to build with |
| `--context` | Build context directory |
| `--image` | Deploy a public image without a build |
| `--repo` | Build a GitHub repository; see [Deploy from GitHub](../deployment/loco-yaml.md#deploy-from-github) |

Two of these defaults set what the service costs and how much telemetry it sends:

- Replicas: the service runs one replica in its region at all times. The API's [service defaults](../reference/api-environment.md#service-defaults) set `replicas.min` and `replicas.max` to 1, and `replicas.min` cannot be lower than 1, so a service never scales to zero.
- Tracing: Loco keeps 100 percent of traces. The gateway traces every public request at the service's [trace sampling](../operations/applications.md#trace-sampling) rate, which defaults to 100, and [`injectOtel`](../deployment/loco-yaml.md#observability), on by default, points an instrumented application's OpenTelemetry SDK at Loco with the same rate.

The dashboard shows a service deployed this way read-only. To change either setting, run `loco infra init --name web` to write a `loco.yaml` whose `partial` is the service's name, add the service's `port` and `domains`, set `replicas` or `observability.traceSampling` and `observability.injectOtel`, and deploy from the file. `loco deploy --no-file web` deploys the defaults again.

A directory that has a `loco.yaml` deploys this way with `--no-file <name>`, which neither reads nor changes the file and needs a service name, as an argument or `--name`. A name the file's services use plans changes to that service. A later deploy from the file plans the deletion of that service when its name matches the file's `partial` and the file does not declare it. To keep service configuration in the repository, write a [`loco.yaml`](../deployment/loco-yaml.md).
