---
title: "Preview environments"
---

A preview environment runs one branch of an application next to the environment it copies, so a change can be tried at its own URL before it merges. Previews are made from the CLI, or for each pull request of a GitHub repository. Previews are isolated from every other environment like any environment is, and Loco deletes each one when it expires.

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

A preview resolves the `preview` key of each service's, job's, bucket's and volume's `environments` overrides, whatever its own slug, so one override covers every preview:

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

`list` shows each preview with its ref, base and expiry. `extend` moves an expiry later. `delete` removes a preview now, with its deployments, domains, secrets, volumes and bucket objects; `--env ref-1a2b3c` also targets a preview from other commands.

## Pull requests

With the GitHub App's webhook set up for push-to-deploy and its **Pull requests** permission and event ([API environment](../reference/api-environment.md#push-to-deploy)), each open pull request gets a preview `pr-<number>`. It is made in every workspace whose `base` environment builds a service or job from the pull request's repository through the installation. It deploys the `loco.yaml` at the repository's root at the pull request's head:

- A service or job that builds from the pull request's repository builds the pull request's branch; any other builds the branch its file names. Pushes to the pull request's branch rebuild and redeploy the preview, and push-to-deploy leaves its sources alone.
- The `previews` block comes from the `loco.yaml` of the branch the pull request merges into, so a pull request cannot change which environment it copies or which secrets it gets. Without a `loco.yaml` or a `previews` block there, the pull request has no preview.
- Closing the pull request, merging it or turning it back into a draft deletes the preview. Reopening it or marking it ready makes it again. Changing the branch it merges into reads the `previews` block of the new branch.
- Each event that updates the preview moves its expiry to `ttlHours` from then, unless `extend` already set it later. An open pull request that gets no push for `ttlHours` loses its preview when it expires; its next push makes it again.
- A `loco.yaml` on that branch that does not parse leaves the previews as they are until a valid one replaces it.
- When that branch's `base` names another environment, the pull request's next event deletes its previews in workspaces whose environment `base` no longer names.

Updates of one organization's previews of a pull request run one at a time across API replicas, and each reads the pull request from GitHub once it starts, so a late delivery cannot bring back a closed pull request's preview. A commit that drops a service removes it from the preview; the environment it copies keeps it.

The pull request's own `loco.yaml` decides what its preview runs, including services and jobs built from other repositories the installation can read, next to the copied secrets. Pull requests from forks and drafts get no preview: a fork's author could otherwise run their code with the copied secrets. A preview the API refuses, such as one past the workspace's preview limit, one whose head has no `loco.yaml` or one larger than 1 MB, with a file whose plan has errors, or whose `pr-<number>` another environment holds, is tried again at the pull request's next event.

The app keeps one comment on each pull request for each Loco organization that previews it. Everyone who can read the pull request can read these comments, including members of the other organizations. For each workspace of the organization, the comment gives the commit, the preview's public URLs and a link to it in the dashboard, or the reason the API refused it as inline code; a preview refused before it was made has no dashboard link. When the pull request closes, turns into a draft, its base branch's `loco.yaml` drops the `previews` block, or its `base` names an environment no workspace has, the comment says the preview was deleted and why, also when the preview had already expired. A pull request that never had a comment gets none then. A comment GitHub refuses, such as from an installation that has not accepted the **Pull requests** write permission, is logged and the preview still deploys. A workspace that previews two repositories has one `pr-<number>` per number: while one repository's pull request has it, another repository's pull request with the same number is refused. The audit records of a pull request's preview name the system acting for the GitHub user whose action updated it, such as the one who pushed. A repository no workspace previews costs no GitHub requests: its pull request events stop at the webhook.

## In the dashboard

The workspace's **Previews** page lists each preview with what it runs (a pull request or a ref), the environment it copies and when it expires. Its menu extends a preview by 24 hours, with Write on the workspace, or deletes it, with Admin. Each preview opens like any other environment, from the environment switcher or its link on the page. The **Environments** settings list only the environments people made.

## Limits and expiry

A workspace has at most 5 previews at once (`LOCO_LIMIT_PREVIEWS_PER_WORKSPACE`; see [count limits](../operations/access.md#count-limits)). Previews do not count toward its environment limit. Every 5 minutes the API deletes the previews whose expiry has passed, the same way `loco preview delete` does, and records each deletion in the audit log with principal `system`. A preview's logs, metrics and traces stay until the organization's retention removes them.

The slugs `preview`, `pr-<number>` and `ref-<6 hex digits>` are reserved for previews. No domain outside a preview can take a label ending in one, and a preview's domains end in its own slug.
