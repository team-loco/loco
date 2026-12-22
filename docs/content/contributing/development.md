---
title: "Local development"
---

The local environment runs Loco's control plane and cluster components for development. Install mise and Docker or OrbStack, then use the pinned repository tools:

```sh
mise run setup
```

Tool versions live in `mise.toml` and `mise.lock`. Start the platform and host dashboard with:

```sh
mise run dev
```

`dev` checks Docker with `mise run doctor` before starting the platform. If `DOCKER_HOST` is unset, it uses the OrbStack socket when available. Team members can run `infisical login` once to supply `GH_OAUTH_CLIENT_ID` and `GH_OAUTH_CLIENT_SECRET` for Dex’s GitHub connector. `dev` checks access with `infisical sm secrets export` and injects the credentials with `infisical sm run`. These variables can also be exported directly. Without credentials, the stack starts with password login and prints a message about the missing GitHub button.

`dev` runs `locoadm init --flux --single-cluster` on the first start to generate an operator repository under the stack state directory’s `repo/`. It deep-merges `dev/flux/values/loco-control-plane.yaml` and `loco-worker.yaml` into the generated per-release values. Each publish merges current fixture overrides into those values and preserves fields outside the overrides. Generated Secrets persist across starts. Flux runs in kind and pulls the platform bundle and generated repository from the local registry. Postgres, Dex, the registry and source bucket use `dev/compose.local.yaml`. OpenBao and ClickHouse run in Kubernetes. Device login and worker enrollment run automatically. Sign in as `dev@loco.test` with password `loco-dev`.

Each worktree receives an isolated stack slot, private kubeconfig and credential home. Run `mise run stack` for its URLs. Slot N adds 100×N to the base ports: API 8000, dashboard 5173, Dex 5556 and apps 8443. The dashboard runs at `http://loco-dev-N.localhost:<port>` and the API at `http://api.loco-dev-N.localhost:<port>`; slot 0 drops the `-N`. Open the dashboard at that address, not at `localhost`, or the browser drops the sign-in cookies. Platform state and the image cache live beneath the shared git directory's `loco-stacks/state/<slot>/`.

```sh
mise run dev:deploy
mise run locoadm status
mise run loco whoami
```

`dev:deploy` rebuilds images whose Docker inputs changed, pushes the bundle, updates the generated `releases/control-plane.yaml` digest, publishes the repository and reconciles Flux. Uncommitted changes are included. `--suspend` pauses platform releases for manual Helm iteration; resume them through Flux before returning to automatic reconciliation.

`mise run stop` keeps state while stopping the dashboard, fixtures and kind node. `mise run dev` starts them. `mise run down` deletes the stack and frees its slot. Apps use self-signed certificates; export the CA with `mise run stack:ca > apps-ca.pem`. The application verification command requires port 443 and is exercised by installation acceptance.

## UI changes against staging

`mise run ui:staging` runs the local dashboard with hot reload and uses staging for API requests, storage and telemetry. It starts no local platform services.

Sign in once with the CLI, then start the dashboard:

```sh
loco login --host https://api.staging.loco.build --web-host https://staging.loco.build
mise run ui:staging
```

Open the localhost URL printed by the command. Each run gets a free port from the OS. The development proxy uses the saved CLI login and refreshes it before expiry. Credentials stay in the local proxy process; they are not compiled into the dashboard. The command refuses a login for another API host.

Actions in this dashboard change real staging data. This mode tests signed-in screens; use the full local platform to test browser sign-in, session refresh and sign-out.

## Charts

A chart change starts with a [helm-unittest](https://github.com/helm-unittest/helm-unittest) test that fails on the current chart. [`charts/TESTING.md`](https://github.com/team-loco/loco/blob/main/charts/TESTING.md) describes the static and unit tests and how to run one suite. Run both before opening a pull request:

```sh
mise run lint:charts
mise run test:charts
```

## Tasks

```sh
mise tasks
mise run test:cli
mise run lint:go
mise exec -- ruff check
mise exec -- ruff format
mise run docs:serve
```

Use the repository's tasks for builds, tests, code generation, and linting so local tools match CI. See [documentation maintenance](documentation.md) to edit this site.

## Tests under load

Some races only show when the machine is busy. `test:stress` runs Go test packages with the race detector, one test process per CPU beside two CPU burners per CPU, each process running every test `--count` times on one CPU. Without packages it runs the ones whose Go files differ from `--base` (default `origin/main`). It prints the output of every failing process and how often each test failed. ClickHouse-backed packages and tests are not stress-tested: it skips the packages under `internal/clickhouse` and starts no ClickHouse, so tests that need one skip.

```sh
LOCO_TEST_DATABASE_URL=postgres://... mise run test:stress api/service cmd/loco
mise run test:stress --count 20 internal/...
```

CI runs it on the packages a ready pull request changes, reporting failures without blocking the merge, and every night on every Go module but `tests/e2e`.

## Installation end-to-end suite

`e2e:installation` installs the checkout with `locoadm install`, interrupts it and runs it again, upgrades it with `locoadm upgrade`, checks retained identities and encryption keys, then exercises login, source deployment, verification and recovery. `e2e:installation-flux` installs the newest published release through Flux, upgrades it to the checkout and checks that the platform is ready and kept its identities and credentials. CI runs both, each on its own cluster.

```sh
mise run e2e:installation --no-teardown
mise run e2e:installation --skip-build
mise run e2e:installation-flux
```

Both generate their settings with `locoadm init --single-cluster` and merge the overrides in `tests/e2e/fixtures/installation/values/` into them. `e2e:installation` publishes the checkout's Loco charts twice, as release 0.1.0 under a lower chart version and as release 0.2.0, with the same images. `e2e:installation-flux` applies the checkout's Goose migrations and runs the checkout's API image in both phases, because migrations can change between releases. Each suite of a checkout owns its kind cluster; `--no-teardown` keeps it for inspection and `--skip-build` reuses its images. Default cleanup removes fixtures after success or failure.
