---
title: "Deploy to Loco"
name: loco-deploy
description: Deploy an application to Loco's multi-tenant platform with the CLI. Use when a user asks to deploy or update an application on Loco.
---

Install the CLI on Linux or macOS (amd64 or arm64), then sign in. Set `LOCO` to the scheme and host of this guide's URL, such as `https://loco.build` for `https://loco.build/skills.md`. The copy on `docs.loco.build` is for `https://loco.build`.

```sh
LOCO="https://<host of this guide's URL>"
curl -fsSL "$LOCO/install.sh" | sh
loco login --host "$LOCO/api" --web-host "$LOCO"
```

Inspect the project before deploying. Decide whether it has one service (like a single web-server) or several (like separate ui / backend). Run deployment commands from the project directory.

## Quick deploy

For one service without `loco.yaml`, run `loco deploy`. Loco turns the directory name into a safe service name and builds from `Dockerfile`, or with Railpack when the directory has none, with API defaults for the region and resources. Nothing defaults a port: pass `--port` for a service that listens, which also gets a hostname under an app domain reported by the API, such as `web-fytr.onloco.app`. Without `--port` the service runs as a worker. A terminal prompts for the service name and deployment confirmation. For an agent or CI, pass `--yes` and any values that differ from the defaults:

```sh
loco deploy --name web --port 8080 --env production --yes
```

Use `--region`, `--domain`, `--dockerfile`, or `--context` when needed. `--private` omits the public hostname; `--image` deploys a public image without a source build. `--no-file <name>` ignores a `loco.yaml` in the directory. Check `loco deploy --help` for the installed release's flags.

Tell the user about two defaults that set cost and telemetry volume:

- Every service runs at least one replica in each region at all times; Loco has no scale to zero. The [service defaults](https://docs.loco.build/reference/api-environment/#service-defaults) set `replicas.min` and `replicas.max` to 1, and `replicas.min` cannot be lower than 1.
- Loco keeps 100 percent of traces. The gateway traces every public request at the service's [trace sampling](https://docs.loco.build/operations/applications/#trace-sampling) rate, 100 by default, and [`injectOtel`](https://docs.loco.build/deployment/loco-yaml/#observability), on by default, sets an instrumented application's OpenTelemetry SDK to the same rate.

To change them, set `replicas` per region and `observability.traceSampling` (0 to 100) or `observability.injectOtel: false` in `loco.yaml`. For a service first deployed without a file, `loco infra init --name <service>` writes a file whose `partial` takes over that service; add its `port` and `domains` before deploying.

## Configuration in the repository

For multiple services, create `loco.yaml` even when none exists. Run `loco infra init --name <service>` to create a starter file, then define each service under `services` with its own `context`, `dockerfile` or `image`, `port`, and regions as needed. The dashboard serves the JSON Schema at `$LOCO/schemas/loco.v1.json`; `loco infra init` writes its URL into the file for editor validation. For file storage, declare a bucket under `buckets`, or create one with `loco bucket create <name> --region <region>`; `loco bucket list`, `upload`, `download`, `link` and `delete` work with [its objects](https://docs.loco.build/operations/buckets/#work-with-objects). For a database or any service that keeps files on disk, define a volume in the service's `volume` with `size` and `path`, or declare it under `volumes` and name it there to keep it when the service is removed; without one, every deploy and restart loses the files. [Volumes](https://docs.loco.build/operations/volumes/#run-a-database) lists the folder and user of PostgreSQL, Redis and MongoDB. Follow the [loco.yaml reference](https://docs.loco.build/deployment/loco-yaml/) for the fields and environment overrides. Run `loco infra validate`, `loco infra plan`, and `loco deploy`. If `loco.yaml` already exists, update it and deploy from the directory that holds it.

After either path, run `loco resource status <service>` to check the deployment. A service is one kind of Loco resource; `resource` is the current CLI command for status. Report the service, environment, status, and public URL if one was assigned.
