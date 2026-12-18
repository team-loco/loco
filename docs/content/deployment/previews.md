---
title: "Preview environments"
---

A preview environment runs one branch of an application next to the environment it copies, so a change can be tried at its own URL before it merges. Previews are isolated from every other environment like any environment is, and Loco deletes each one when it expires.

## Configure previews

The `previews` block of `loco.yaml` turns them on:

```yaml
previews:
  base: staging
  ttlHours: 48
  secrets: [DATABASE_URL, STRIPE_KEY]
```

| Field | Meaning |
| --- | --- |
| `base` | Slug of the standard environment every preview copies. Required. |
| `ttlHours` | Hours a preview lives after it was last deployed, from 1 to 720. Defaults to 72. |
| `secrets` | Names of the base environment's secrets each preview copies. A preview has no other secrets. Bucket keys, the secrets whose names start with `LOCO_BUCKET_`, are never copied. |

A preview resolves the `preview` key of each service's, job's and bucket's `environments` overrides, whatever its own slug, so one override covers every preview:

```yaml
services:
  web:
    image: ghcr.io/acme/web:1
    port: 8080
    domains: [storefront.example.com]
    regions:
      us-ca-1: { cpu: 250m, memory: 512Mi, replicas: { min: 1, max: 3 } }
    environments:
      preview:
        regions:
          us-ca-1: { replicas: { max: 1 } }
```

Each domain of a preview takes its service's label followed by the preview's slug, under the same app domain: `storefront.example.com` becomes `storefront-ref-1a2b3c.example.com`. When the label and the slug together pass 62 characters, the result has exactly 63: the start of the label, a hyphen, 8 characters of the label's hash and the slug. A preview takes only the domains its base environment holds; the plan refuses any other domain the file gives a service. A preview's domains come from the file alone: the console and `DomainService` refuse to add or change one. Previews are public, like the environment they copy. Their buckets start empty, and their jobs run on the schedule the file gives them; set `paused: true` under `environments.preview` to stop them.

## Deploy a branch

```sh
loco preview deploy
loco preview deploy --ref feature/checkout --yes
```

`loco preview deploy` makes the preview of the current branch, and deploys the file to it the way `loco deploy` does, with the same flags: it builds the checkout, and a service that builds from a repository builds the branch its file names. `--ref` names the preview of a checkout that is on no branch, such as a detached HEAD in CI; on a branch, it must name that branch. The same ref always names the same preview, `ref-` followed by 6 hex digits of its hash. When another ref's preview already has that name, the deploy is refused until that preview is deleted. After the deploy it prints each service's preview URL. Every deploy copies the listed secrets from the base environment again, deletes the preview's secrets the file no longer lists, and moves the expiry to `ttlHours` from then unless `extend` already set it later. A secret the base environment does not have stops the deploy before the preview is made.

```sh
loco preview list
loco preview extend ref-1a2b3c --hours 24
loco preview delete ref-1a2b3c --yes
```

`list` shows each preview with its ref, base and expiry. `extend` moves an expiry later. `delete` removes a preview now, with its deployments, domains, secrets and bucket objects; `--env ref-1a2b3c` also targets a preview from other commands.

## Limits and expiry

A workspace has at most 5 previews at once (`LOCO_LIMIT_PREVIEWS_PER_WORKSPACE`; see [count limits](../operations/access.md#count-limits)). Previews do not count toward its environment limit. Every 5 minutes the API deletes the previews whose expiry has passed, the same way `loco preview delete` does, and records each deletion in the audit log with principal `system`. A preview's logs, metrics and traces stay until the organization's retention removes them.

The slugs `preview`, `pr-<number>` and `ref-<6 hex digits>` are reserved for previews. No domain outside a preview can take a label ending in one, and a preview's domains end in its own slug.
