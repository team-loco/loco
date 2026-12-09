# Loco verification map

This directory is the maintained source for verifying what a Loco user sees in the dashboard and the `loco` CLI. Read this index before driving the app. Then use the matching feature file as the recipe.

## Baseline preconditions

- An instance started by this run with `tests/ui/evidence.py up`, and nobody else's.
- The doctor (`scripts/doctor.py --state "$state"`) exits 0.
- The scenario is `tests/ui/fixtures/deployment-history/scenario.json` unless a feature file names another.

## Driving conventions

- Write each journey as a script that imports `tests/ui/harness.py`. Run it with `PYTHONPATH=tests/ui` as `SKILL.md` shows.
- Prefer roles and accessible names over CSS selectors. Fall back to an `id` (such as `#set-general`) only when there is no other handle.
- Seed what a journey needs inside the journey, with per-run names. Never depend on rows that an earlier journey left behind.
- Drive the CLI with the seeded session token, using IDs for `LOCO_ORG` and `LOCO_WORKSPACE`.

## Proof and skip reporting

- Capture the state before, the action's RPC response, and the state after.
- Prove a mutation a second way: reload, `sql()`, or a CLI read.
- Write proof into `tests/ui/out/verify/<feature>/`.
- When an entry point cannot be reached on this instance (it needs real workloads, Dex sign-in or a GitHub App), report it as unverified with the reason. Never count it as verified through another path.

## Feature entry contract

Each feature file has an H1 title and one paragraph on what the user sees. Then come four H2 sections, in this order: `Sub-features`, `How to get to it (user POV)`, `Driving it with the tests/ui harness` (starting with `Preconditions:`) and `Gotchas`.

## Features

- [Resource settings](./resource-settings.md) covers rename, the save bar, settings sections and deletion. `scripts/resource_settings.py` drives the rename.
- [Deployments](./deployments.md) covers deployment history and deployment detail.
- [Organization access](./org-access.md) covers members, roles and invitations.
- [API tokens](./api-tokens.md) covers creating, scoping and revoking tokens.
- [Webhooks](./webhooks.md) covers workspace webhooks.
