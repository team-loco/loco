---
title: "CLI and API"
---

Loco's command help and protobuf definitions are the reference for the installed release's interface. Use the CLI's own help to see current arguments and defaults:

```sh
loco help
loco resource --help
loco config --help
```

## CLI commands

| Command | Purpose |
| --- | --- |
| `locoadm update` | Update the installed operator CLI |
| `locoadm init` | Write starter Helm values and plaintext Secrets of a new [installation](installation.md#write-the-settings) |
| `locoadm check DIR [--kube-context CONTEXT] [--release FILE]` | [Check](installation.md#check-the-settings) the settings of every installation directory under `DIR`, and with `--kube-context` the cluster of one, without changing anything |
| `locoadm install DIR --kube-context CONTEXT [--name CLUSTER] [--release FILE] [--device]` | [Install](installation.md#install) the control plane, a worker or both on a cluster |
| `locoadm upgrade [DIR] --kube-context CONTEXT [--release FILE] [--allow-unknown-version]` | [Upgrade](installation.md#upgrade) the Loco charts on a cluster |
| `locoadm github-app create --api URL --web URL --name NAME --output FILE [--org ORG] [--public]` | Create the [GitHub App](api-environment.md#github) and write its credentials to a new YAML file |
| `locoadm status --host API_URL` | Read clusters, enrollment, heartbeats, version skew and unclaimed admins from the API |
| `locoadm login` | Sign in with explicit `--api` and `--web` URLs with the same session as `loco login`; a configured email's first sign-in gives it its installation role |
| `locoadm admin list`, `grant <user-id> [--role read\|admin]`, `revoke <user-id>` | List, grant and revoke [installation roles](../operations/self-hosting.md#installation-roles) |
| `locoadm elevate --reason TEXT [--for DURATION]`, `elevate status`, `elevate end` | Start, show or end an [elevation](../operations/self-hosting.md#elevation) of your installation role (1 hour by default) |
| `locoadm user list [--query TEXT]` | List users with their state and last active time |
| `locoadm cluster create`, `list`, `join-token`, `pause`, `resume`, `remove`, `restore` | Register workers, creating their [region](regions.md), and manage their API records |
| `locoadm region list` | List [regions](regions.md) and their cluster counts |
| `locoadm verify` | Build disposable source and verify secret delivery, HTTPS and logs |
| `locoadm recovery export --context CONTEXT --namespace NAMESPACE` | Encrypt seal material and individual recovery shares for separate custodians |
| `locoadm org list [--query TEXT] [--state active\|suspended]` | List every organization in the installation, with its owners and counts |
| `locoadm audit [--org ORG_UUID \| --installation-only] [--action ACTION]... [--actor-id ID] [--actor-type TYPE] [--limit N]` | List recent audit records of every organization and the installation as a table; needs [system admin](../operations/self-hosting.md#installation-audit-log) |
| `locoadm org limits get`, `set`, `unset` | Show or override an organization's [count limits](../operations/access.md#count-limits) |
| `loco login`, `loco logout`, `loco whoami` | Sign in to a Loco instance, sign out, show the signed-in user |
| `loco org`, `loco workspace`, `loco use` | Manage organizations and workspaces and choose the current one |
| `loco org limits`, `loco org member list\|set-role\|remove`, `loco org invitation list\|create\|resend\|revoke` | Show the organization's [count limits](../operations/access.md#count-limits), manage its [members](../operations/access.md#invite-and-remove-members) by email and its invitations |
| `loco infra init`, `validate`, `plan`, `apply`, `transfer` | Work with [`loco.yaml`](../deployment/loco-yaml.md) |
| `loco region list` | List the code and availability of each [region](regions.md) for an environment, and whether it can hold [volumes](../operations/volumes.md) and backs them up |
| `loco deploy` | Deploy from the current directory with API defaults, from a GitHub repository with `--repo`, or build and deploy the services and jobs of `loco.yaml`, building those with `repo` from GitHub unless `--local` is passed, and create or change its buckets and volumes |
| `loco resource` | Inspect and manage applications, the runs of [jobs](../operations/applications.md#jobs), the status, outputs and logs of [buckets](../operations/buckets.md), and the status of [volumes](../operations/volumes.md) |
| `loco bucket create <bucket> --region`, `list <bucket> [folder]`, `upload <bucket> <file> [object]`, `download <bucket> <object> [path]`, `link <bucket> <object>`, `delete <bucket> <object>`, `rotate-keys <bucket>` | Create a [bucket](../operations/buckets.md), work with [its objects](../operations/buckets.md#work-with-objects) and replace its keys |
| `loco volume list`, `create <volume> --region --size`, `create <volume> --from-backup`, `resize <volume> --size`, `delete <volume> [--now]`, `restore <volume>`, `backup <volume>`, `backups <volume>` | List, create, grow, delete and restore the [volumes](../operations/volumes.md) of an environment, back one up, list their [backups](../operations/volumes.md#backups) and create a volume from one |
| `loco build` | List, inspect, follow and cancel builds |
| `loco deployment` | List a resource's or the workspace's deployments, show one (following it with `--follow`), and `redeploy` or `rollback` to one |
| `loco environment` (`env`) | List, create and delete the workspace's environments |
| `loco preview deploy`, `list`, `extend <name> --hours`, `delete <name>` | Deploy the current branch to its [preview environment](../deployment/previews.md), and list, extend or delete previews |
| `loco logs [name...]` | Show or follow the logs of every resource in the workspace, or of the named ones |
| `loco metrics [name...]` | Show the latest CPU, memory, request rate and 5xx error rate of every resource in the workspace, or of the named ones |
| `loco trace list [name...]`, `loco trace get <trace-id>` | List or follow recent traces of the workspace or of the named resources, and show one trace's spans as a tree |
| `loco audit list` | List the current organization's [audit log](../operations/audit-log.md), newest first, narrowed by `--workspace`, `--since`, `--until`, `--actor`, `--actor-type`, `--action`, `--resource` and `--limit`; needs organization admin |
| `loco event list` | List and follow the [events](../operations/applications.md) of a workspace's resources in one environment |
| `loco secret` | Set, remove and list an environment's secrets |
| `loco token` | Manage API tokens; creating one requires a saved login, and owned tokens require owner admin access |
| `loco webhook create <url>`, `list`, `update <id>`, `delete <id>`, `rotate-secret <id>`, `deliveries <id>`, `redeliver <delivery-id> --webhook <id>` | Manage a workspace's [webhooks](../operations/webhooks.md#workspace-webhooks) and read their delivery history; `create` and `rotate-secret` show the signing secret once |
| `loco web` | Open the current workspace's dashboard |
| `loco config` | Manage local CLI settings |
| `loco update` | Update the installed CLI |
| `loco version` | Print the installed CLI version, and the newer release when there is one |
| `loco completion` | Generate shell completions |

`loco workspace` commands take organizations and workspaces by name or ID. `create`, `update` and `delete` use the organization from `--org`, `LOCO_ORG` or the current scope; `list --org` lists one organization's workspaces. A name that several organizations or workspaces share fails with an error; pass the ID instead.

Workspace updates change only supplied flags. To clear a description, pass an empty value:

```sh
loco workspace update my-workspace --description ""
```

## API schema

Browse [Loco on the Buf Schema Registry](https://buf.build/team-loco/loco) for service definitions and generated client options. The repository's `proto/` directory owns the schema.

```sh
mise run gen
```

That task regenerates Go and TypeScript clients, the OpenAPI 3.1 schema, and SQL query bindings. Do not hand-edit generated files.

The API serves its embedded schema at `GET /openapi.json` without authentication. Its `info.version` reports the version the API reports; the generated file in the repository contains an `(unbuilt)` placeholder. The schema describes the Connect RPC routes, including streaming methods and the observability service. Streaming methods use Connect framing and require a compatible client.

Open `/` on the API host to browse the schema and try unary RPCs with Scalar. The page includes searchable navigation, request examples, and light and dark themes. It loads Scalar from jsDelivr; the API embeds only the HTML page and schema. Requests go directly to the API. Browsing needs no authentication; RPC calls retain their authentication requirements.

```sh
curl --fail https://api.loco.build/openapi.json -o openapi.json
```

Settings update requests use optional fields. Omitted fields and JSON `null` preserve the stored value. An explicit empty description clears it; an empty profile name or avatar URL clears that field. Organization, workspace, environment and application names must remain nonempty.

`ClusterAdminService.CreateCluster` takes either `region`, the code of a region that has a cluster or `local-1`, or `new_region` with a `country` and a `subdivision` in lowercase letters and digits. The response carries the cluster's `name` and `region`; `name` defaults to the region code for a region's first cluster. `CreateCluster` requires a UUID `request_id`. Persist it before sending and reuse it to recover a lost response. A retry returns the same cluster ID and region; changed name or region, or a removed cluster, fails. Pending enrollment gets a new join token, invalidating the previous token. An enrolled cluster returns no join token and keeps its agent identity. `locoadm cluster create` generates a fresh request ID for each invocation. Administrative cluster reads include `role`, which the agent reports from its install: `apps`, `builds` or `all`.

`RegionAdminService` lists regions with their cluster counts; `locoadm region list` calls it. `ConfigService.GetConfig` returns `default_region`, the installation's [default region](regions.md#default-region). `DomainService.ListAppDomains` lists the app domains the clusters of an environment serve, the domains service names go under.

`ClusterAdminService.CreateCluster` and `IssueJoinToken` accept an optional positive `ttl` duration, bounded by `LOCO_CLUSTER_JOIN_TOKEN_MAX_TTL` (default `168h`). Omission uses `LOCO_CLUSTER_JOIN_TOKEN_TTL` (default `1h`).

`DeploymentService.WatchDeployment` streams a deployment and its activity entries. The first message is a snapshot: the whole deployment and the entries after `after_seq`. Each later message carries the whole deployment again, sent when it changes or new entries arrive. Entries come in batches of at most 200; `has_more_activity` indicates another batch is ready. An entry's `seq` increases within its deployment and stays valid for as long as the deployment exists.

The stream ends once the deployment is canceled or superseded. A failed deployment can still recover to running, so the stream continues after `FAILED`. Every stream ends after 30 minutes with `DeadlineExceeded`. To resume after any disconnect, open a new stream with `after_seq` set to the last `seq` received; the first message brings the deployment up to date. The API answers `ResourceExhausted` when the caller already holds `LOCO_MAX_CALLER_STREAMS` streams (watches and log tails together) on one API instance, or the instance holds `LOCO_MAX_STREAMS`; retry once one closes. `NotFound` means the deployment does not exist, was deleted, or is not visible to the caller; reconnecting does not help.

`ListDeployments` returns summaries by default: deployment identity, status, placements and a compact `build` identity. Set `view` to `DEPLOYMENT_LIST_VIEW_FULL` when a client needs each deployment’s immutable runtime `spec`, such as its environment variables and region sizing. `GetDeployment` and `WatchDeployment` include the full spec and current replicas; both list views omit replicas.

## Installation files

`locoadm init` writes starter settings and Secrets to a new directory for you to fill in; [Installation](installation.md#write-the-settings) describes the files.

`locoadm cluster create` and `cluster join-token` accept `--kube-context CONTEXT` to write the token directly to the worker and print only a confirmation. The target namespace must exist. `--ttl` sets its lifetime. `-o secret` prints a plaintext Kubernetes Secret manifest for operator-managed delivery and is mutually exclusive with `--kube-context`. Default output is JSON. `--namespace` defaults to `loco-system`; `--secret-name` defaults to `loco-agent-join-token`. For an expired pending token, re-run `cluster join-token CLUSTER_UUID --kube-context CONTEXT`.

```sh
locoadm cluster create --name worker-staging --country us --subdivision ca --kube-context worker-staging
```

`status` requires a system read or system admin session. It reports `pending` or `enrolled` for each cluster and compares agent and API versions: the API supports its own minor version and the preceding minor; agents ahead of the API are flagged. Development versions report `unknown`.

With [DNS records](installation.md#dns-records) on, the control plane points the apps wildcard at each worker's gateway. Otherwise read a worker gateway’s load balancer address with `kubectl --context WORKER get gateway -n loco-system` or through the provider, and point the apps wildcard at it yourself.
