---
title: "Environments"
---

An environment separates an application's configuration, secrets and deployment history within a workspace. Each new workspace starts with an environment named `production`. Add environments in workspace settings. An environment has a name and a slug. The name is free text of 1 to 63 characters, such as `Staging EU`, which the dashboard shows and workspace settings can change. The slug is 1 to 63 lowercase letters, digits and hyphens, starting with a letter and ending with a letter or digit, such as `staging-eu`; `localhost`, `resource-<UUID>`, `preview`, `pr-<number>` and `ref-<6 hex digits>` are reserved. [Preview environments](previews.md) are environments Loco makes and deletes for one branch each. The dashboard derives it from the name, dropping accents. `loco.yaml` `environments` keys, `--env`, `LOCO_ENV` and dashboard links use the slug, and it is fixed once the environment exists. Names are unique within a workspace regardless of case, and so are slugs. Select the API instance first, then the workspace and environment within that instance.

## Loco's hosted endpoints

| Surface | Production | Staging |
| --- | --- | --- |
| Dashboard | `https://loco.build` | `https://staging.loco.build` |
| API | `https://api.loco.build` | `https://api.staging.loco.build` |
| Documentation (canonical) | `https://docs.loco.build` | `https://docs.loco.build/staging/` |
| Documentation on the dashboard | `https://loco.build/docs/` | `https://staging.loco.build/docs/` |

The staging docs display a banner and tell search engines not to index them. These endpoints describe Loco's own hosted services; self-hosted installations choose their own domains.

## Application environments in loco.yaml

Plan, apply, deploy and `loco resource scale` act on one environment of a workspace. Choose it with a flag or an environment variable:

```sh
loco deploy --workspace my-team --env staging
LOCO_WORKSPACE=my-team LOCO_ENV=production loco infra plan
```

With a user session, `--workspace` overrides `LOCO_WORKSPACE`, which overrides the workspace saved by `loco use`. [API tokens](../operations/access.md#deploy-from-ci-with-an-api-token) require an explicit workspace ID. `--env` overrides `LOCO_ENV` and both accept an environment name or ID. Without either, a workspace with a single environment uses it, and a workspace with several asks in a terminal and fails otherwise.

The same `loco.yaml` serves every environment. A service's `environments` block overrides its fields for one environment, or turns the service off there with `enabled: false`; see [loco.yaml](loco-yaml.md#environment-overrides). Staging and production share resource identities and keep separate runtime configuration, workloads and deployment history. A service keeps one name and slug across the workspace. Its regions, CPU, memory, routing, health check and failure policy belong to each environment. Editing production's regions or sizing leaves staging unchanged. A public domain routes to one environment of the service, so staging and production can use different hostnames.

## Copy settings from another environment

A service or job without settings in an environment can take them from another environment of the workspace. The API's `EnvironmentService.AddResource` copies its regions, CPU, memory, routing, health check, failure policy, job schedule, image, variables, command, args and GitHub source. It also copies the secrets that its variables in the source environment read, re-encrypted inside the API. A secret the target environment already has keeps its own value. The copy deploys nothing and gives the target no hostname, and its settings start at revision 1. It needs write on the resource and on the workspace, and it refuses a target where the resource already has settings. Creating an environment with `source_environment_id` runs the same copy for every service and job with settings in the source, in the same transaction as the new environment. Buckets are not copied: a bucket gets its storage and keys in an environment when it is deployed there. Adding one service or job that uses a [volume](../operations/volumes.md#environments-and-previews) gives the target environment its own, empty volume of the same region and size, or the one the environment already has, with its files. Creating an environment from another one gives every copied service and job that uses a volume its own, empty one the same way, and leaves out volumes that nothing uses. When the new volumes do not all fit in their regions or in the organization's [volume limits](../operations/access.md#count-limits), the request fails and creates no environment. A preview environment is neither a source nor a target of a copy; it takes its settings from its base environment.

In the dashboard, a service or job without settings in the selected environment shows **Not in <environment> yet** on its page, with **Add to <environment>**. When several environments have settings for it, pick the one to copy from first. The **New environment** dialog in workspace settings offers **Copy services from**, which creates the environment with every service and job copied from the picked environment; it starts empty by default.

When `loco deploy` generates a public hostname, it reuses the hostname assigned to the selected environment. A first deployment to another environment gets its own hostname.

Source builds started by `loco deploy` record the selected environment. The dashboard shows those builds and their activity in that environment. A build's image remains reusable in other environments; a deployment can still open its source build and logs there. Builds created through the API without an origin appear only in unfiltered build history, including `loco build list`.

A service accepts changes at any time, including while a deployment is building or rolling out. A change that creates a deployment, such as scaling, a deploy or a configuration change, replaces the deployment in flight in the same region: that deployment ends `canceled` and the version that was serving before it keeps serving until the new one is ready. A restart during a rollout rolls the replicas again.

Saving secrets starts no rollout; new values take effect on the next restart or deploy. Setting a secret to its existing value is a no-op.

## Promote the dashboard and documentation

The UI image includes the documentation it serves at `/docs/`. Repository merges build production and staging UI images for the same commit. The existing staging workflow deploys that commit automatically. The production workflow promotes the selected commit's production UI image, including the docs, after staging verification. `docs.loco.build` is published separately: the two newest releases, and `main` at `/staging/`. See [documentation maintenance](../contributing/documentation.md).
