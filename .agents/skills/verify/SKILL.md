---
name: verify
description: Drive the Loco dashboard and the loco CLI against a throwaway API, database and production UI build of this checkout, and capture proof (screenshots, RPC bodies, SQL read-backs, CLI transcripts) that a change works the way a user sees it. Use to prove a web, API or CLI change before calling it done, and when a playbook asks for the project's verification or driver skill.
---

# Verify Loco

The primary surface is the web dashboard. The `loco` CLI drives the same API. Both run against an isolated instance that `tests/ui/evidence.py` starts: its own API process and database, the production UI build of one commit, and seeded users, organizations and workspaces. No Kubernetes cluster runs, so nothing deploys for real. Deployments, placements and replicas are seeded rows.

Changes that need real workloads (builds, rollouts, ingress, telemetry from a running app) need the full platform instead: `mise run e2e <shard> <test> --keep`, or the `local-stack` skill. This skill does not cover those.

Run every command from the repository root.

## Launch

1. Commit first. `up --ref HEAD` refuses tracked edits and untracked files.
2. Pick a scenario. `tests/ui/fixtures/deployment-history/scenario.json` gives users `owner`, `member`, `writer` and `resource_reader`, organization `acme` and workspaces `acme/shared` and `acme/sibling`. Other fixtures under `tests/ui/fixtures/` seed other states. The `ui-evidence` skill documents the scenario format.
3. Start it. Ready is the moment `up` exits 0: the API answered `/readyz`, the UI serves, and every user, organization and workspace is seeded. A commit that is not in `~/Library/Caches/loco-ui-builds` builds first, which takes a few minutes.

   ```sh
   run=$(mktemp -d "${TMPDIR:-/tmp}/loco-verify.XXXXXX")
   mise exec -- uv run --script tests/ui/evidence.py up --ref HEAD --name after \
     --scenario tests/ui/fixtures/deployment-history/scenario.json > "$run/state-path"
   state=$(cat "$run/state-path")
   ```

   The state file holds `api_url`, `ui_url`, `commit`, `users.<key>.token`, `orgs.<name>.id`, `workspaces["<org>/<workspace>"]` and `environments["<org>/<workspace>/<slug>"]`.

Instances are isolated by design. Each run has its own ports, database and lease, so several can run side by side. They share one Postgres server, one OpenBao and one headless Chromium per version.

## Doctor

Run this before driving, and again whenever anything looks wrong. It only reads. All three lines must succeed:

```sh
test "$(jq -r .commit "$state")" = "$(git rev-parse HEAD)"   # instance runs this commit
curl -fsS -o /dev/null "$(jq -r .api_url "$state")/readyz"  # API ready
curl -fsS -o /dev/null "$(jq -r .ui_url "$state")"          # UI serving
```

A commit mismatch means you committed after `up`. Run `down` and `up` again. A missing state file means the lease expired or someone ran `down`. Run `up` again.

## Drive

A journey is a Python script that imports the suite helpers from `tests/ui/harness.py`. Run it with `tests/ui` on the import path:

```sh
PYTHONPATH=tests/ui mise exec -- uv run --frozen --project tests python <journey>.py --state "$state" --out tests/ui/out/verify/<feature>
```

- `open_page(browser, user="owner", state=state)` gives a signed-in context and page. `user=None` gives a signed-out one. It also returns an `errors` list of page errors; assert it is empty at the end.
- `expect_rpc(page, "<Method>", lambda body: ...)` waits for the RPC response whose request body matches.
- `sql(state, "SELECT ...")` reads the run's database.
- `load_state(args, "after", None)` reads `--state` and registers the UI log. With it, `session(out)` saves a trace, screenshots and the UI log into `out` when the journey raises. Read the state through it, never with `json.load`.
- Seed helpers: `evidence.seed_resources`, `evidence.seed_cluster`, and `seed_settings_resource` in `tests/ui/settings_fixture.py`.
- Prefer `get_by_role` and accessible names. The existing suites in `tests/ui/*_ui.py` give working selectors for most pages.

To drive the CLI, give `loco` a seeded session token. It needs IDs, not names:

```sh
LOCO_HOST=<api_url> LOCO_TOKEN=<users.owner.token> LOCO_ORG=<orgs.acme.id> \
LOCO_WORKSPACE='<workspaces["acme/shared"]>' \
  mise exec -- go run ./loco <command> --output json   # run in cmd/
```

`scripts/resource_settings.py` is a complete journey covering browser, SQL and CLI. Copy it as the template for a new one. The features under `features/` list the journeys to drive.

## Evidence

Every journey writes into `tests/ui/out/verify/<feature>/`. Git ignores that directory, and cleanup never touches it.

- Capture the state before the action, the action's RPC (`expect_rpc`), and the state after it.
- Prove persistence a second way: reload the page, `sql()` the row, or read it back through the CLI.
- Save each CLI call to a `.txt` file holding the command, its exit code, stdout and stderr.
- Drive the real user path: buttons and fields, never a direct RPC in place of a click. Mock a response with `context.route` only for what the instance cannot produce, such as telemetry, live replicas or a GitHub App.
- Open every PNG and check that it shows the claimed state, not a loader or a half-finished save.

## Cleanup

Stop only the run you started:

```sh
mise exec -- uv run --script tests/ui/evidence.py down --state "$state"
```

`down` drops the run's database and releases its lease and ports. Shared servers stop once no run holds them. Never use `down --all`, which stops other sessions' runs. Leases expire after two hours, and the next `up` reaps them. Evidence in `tests/ui/out/verify/` survives cleanup.

## Gotchas

- `up --name` takes only `before` or `after`.
- `up --ref HEAD` rejects a dirty checkout, untracked files included. Commit, or start a detached worktree of the ref you want.
- Journeys mutate the run's database, and reruns on the same instance see earlier rows. Give anything with a unique constraint, such as a service's display name, a per-run value.
- Users, sessions and memberships are inserted with SQL. Sign-in through Dex and invitation acceptance are not exercised; `tests/ui/oidc_ui.py` and `mise run test:auth-invitations` cover those.

## Features

See [features/README.md](features/README.md).
