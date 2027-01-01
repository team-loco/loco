# Agent Guidelines

## Overview

Loco is a container orchestration platform that simplifies application deployment. Loco's goal is to be an OSS competitor to Vercel and Railway.

Loco turns application configuration into Kubernetes resources. Users deploy source or container images; the control plane records desired state, cluster agents apply `Placement` CRs, and controllers reconcile workloads, services and routing. Loco handles environment network isolation through NetworkPolicy, ingress through Envoy Gateway, TLS certificates through cert-manager, and logs, metrics and traces through OpenTelemetry.

Clients can use infrastructure as code through `loco.yaml`: a declarative file describing services, images or source builds, regions, sizing, domains and environment overrides. `loco infra plan/apply` previews and applies changes; `loco deploy` also builds source services. See [the field reference](docs/content/deployment/loco-yaml.md).

## Definitions

- **Organization**: Billing boundary; owns workspaces and organization membership.
- **Workspace**: Groups related resources and environments, with its own membership.
- **Environment**: Network boundary; an isolated deployment target within a workspace, such as staging or production, with its own configuration, secrets and deployment history. It cannot reach the other environments of its workspace over the cluster network.
- **Resource**: A named application component in a workspace, such as a web service or worker; can run in multiple environments and regions.
- **Resource environment**: A resource's desired runtime defaults in one environment, keyed by resource and environment; regions, sizing, routing, health checks and failure policy are independent across environments.
- **Build**: A source-to-container-image job; its output image can be deployed to environments.
- **Deployment**: One rollout request for a resource in an environment: an immutable runtime configuration snapshot that fans out to one placement per target region. Each placement has its own status, replicas and image; the deployment's status aggregates them.
- **Domain**: The hostname assigned to a resource in one environment for public routing; a resource has at most one per environment.

## Architecture

Loco separates the control plane (platform state and APIs) from the data plane (worker clusters running applications and builds).

### Clients

- **`cmd/`**: Two Go CLIs running on client/operator machines, using Cobra + Charm (Fang, Lipgloss; Bubble Tea for `loco`'s interactive UI):
  - `loco`: For clients connecting to Loco: deploy applications and manage resources, environments, workspaces and organizations.
  - `locoadm`: For administrators running their own Loco installation: write an installation's settings, install and upgrade it, manage system admins, clusters and users, verify deployments and export recovery material.

### Control plane (`charts/loco-control-plane/`)

- **`api/`**: Go API for platform state, authentication, deployment orchestration and agent sync; ConnectRPC v2 (`connectrpc.com/connect/v2`) and PostgreSQL.
- **`web/`**: React dashboard for application teams to manage applications and inspect logs, metrics and traces; calls the control-plane API.
- **`observability-proxy/`**: OTLP ingest: runs the ClickHouse schema migrations and writes OpenTelemetry logs, metrics and traces to ClickHouse. The API serves the reads and live log tails from ClickHouse itself.

### Data plane (`charts/loco-worker/`)

- **`agent/`**: In-cluster bridge to the control plane: apply desired applications and builds, report rollout replicas, problems, build stages and job runs, and renew telemetry credentials.
- **`controller/`**: Kubebuilder operators: reconcile `Placement` CRs into workloads, services, routing and network policies; reconcile `Build` CRs into BuildKit jobs.
- **`builder/`**: Runs inside build jobs: fetch source, restore build cache, and push built images and cache to the registry. BuildKit builds the images.
- Application workloads run here, alongside Envoy Gateway for ingress, cert-manager for certificates and OpenTelemetry collectors exporting to the control plane.
- **Platform staging and production use separate clusters.** User environments within an installation can share worker clusters. A resource has at most one placement per environment and cluster; each user environment has its own workload namespace.

### Shared code and tooling

- **`k8sapi/`**: Shared Kubernetes API types and validation for `Placement` and `Build` CRs, plus resource labels.
- **`proto/loco/`**, **`gen/`**: Protobuf service definitions and generated Go/TypeScript types and clients; do not edit generated code directly.
- **`internal/`**: Shared Go packages, including `loco.yaml` parsing and validation, RPC clients, authentication and session helpers, and the ClickHouse telemetry queries, schema migrations and migration lock. CLI-only packages live in `cmd/internal/`.
- **`charts/`**: Helm charts for the control plane and worker clusters.
- **`tests/e2e/`**: End-to-end tests in Go. Each shard package (`builds`, `apps`, `jobs`, `telemetry`) brings up one install on a kind cluster in its `TestMain` through `tests/e2e/platform`, and its tests share it, each in its own organization and workspace. The `controlplane` shard installs the charts on a bare kind cluster through `platform.Cluster`, each suite in its own namespaces.
- **`tests/ui/`**: Dashboard suites that each start a throwaway API, database and production UI build and drive it with Playwright; `mise run test:ui` runs them.
- **`tools/`**, **`mise-tasks/`**: Go development/release tools and mise task scripts for builds, generation, checks and local environments.
- **`docs/content/`**, **`schemas/`**: User documentation and the JSON Schemas editors load, including `loco.yaml`'s, which `loco infra validate` embeds through the `schemas` package.

The root Go module holds only `internal/`, `gen/`, `tools/` and `schemas/`; CLI-only dependencies belong in `cmd/go.mod`.
The terminal evidence tool has its own Go module under `tools/terminal-evidence/` to keep terminal
emulation and font dependencies out of the platform modules.

## Build/Lint/Test Commands

Builds, tests, code generation, linting and the local environment are mise tasks: `mise tasks` lists them, `mise run <task>` runs one. Every tool (go, bun, golangci-lint, buf, sqlc, helm, kind, ...) is pinned in `mise.toml` and `mise.lock`, and CI installs the same versions; `mise run setup` installs them, the web dependencies and the git hooks. `controller/Makefile` is the kubebuilder scaffold and stays; the root tasks call into it. Add a task to `mise.toml` (or a script under `mise-tasks/`) for commands you find yourself running often.

Run web formatting with `mise run fmt:web` from the repository root. `bun fmt` runs in the current directory; running it at the root rewrites unrelated files.

In a fresh worktree, install JavaScript dependencies from the repository root with `mise exec -- bun install --frozen-lockfile` before running the UI.

Open every PR ready (`gh pr create`). Use draft only when explicitly requested. Complete required checks, evidence and review before handoff. Draft PRs run no CI. Run deterministic browser suites in CI with `mise run ci:evidence`, as the `ci-evidence` skill describes.

The agent setup (`AGENTS.md`, skills, hooks, scripts, mise tasks, the harness) changes as agents learn what works. When an agent makes a mistake, sees itself repeat one, hits an obstacle, or finds something that would help other agents, it fixes the cause in a PR labelled `agent-enhancement`. A reviewer evaluates every `agent-enhancement` PR before it merges; no agent merges one, and none is set to merge automatically.

For UX/UI-only changes, use `mise run ui:staging` for the local preview. It runs the dashboard with hot reload and a local proxy using the saved staging CLI login; it starts no local API, PostgreSQL, OpenBao or Kubernetes services. Sign in with `loco login --host https://api.staging.loco.build --web-host https://staging.loco.build` when needed. Open the localhost URL printed by the command. Each run gets a free port from the OS. Actions change real staging data, so capture existing data without changing it unless the task authorizes those changes. Use an isolated fixture for browser sign-in, sign-out, web-session refresh, backend changes, seeded edge cases and repeatable automated suites.

Prefer taking UX/UI-only PR screenshots locally against this staging-backed preview. Capture before and after in light and dark mode, plus a narrow viewport for layout changes; inspect every image and attach it to the PR using the UI evidence upload workflow. Label the source as real staging data and explain that live data can change between captures. Keep screenshots and authentication state out of commits, and do not upload browser traces or recordings containing staging credentials or private response data. If local browser access or suitable staging data is unavailable, report the limitation and use `mise run ci:evidence` with an isolated fixture. A screenshot of one revision is preview evidence, not a before/after comparison.

For visible CLI changes, attach before and after terminal screenshots in light and dark mode to the PR. Capture actual CLI output with synthetic data, never live login codes or credentials.

For optional static UI audits, configure `sourceRoots` for the relevant frontend source area, such as `web/src/pages/resource`, instead of scanning the whole repository. Broad scans can spend minutes parsing unrelated files. Inspect findings against the actual code; report findings in untouched files separately and keep a small UI change scoped to its requirement. Static audits do not replace browser checks or screenshots.

## Principles

- **Prefer a test for each change**, one that fails before it and passes after it. It is not required: a wording or
  styling change can go without one, and a review doesn't block on it.
- **Own regressions.** A test that fails after your change is yours to diagnose; don't argue it was already broken without proof.
- **No assumptions.** Before implementing, state the assumptions the design rests on, and
  check each against the code, the docs or a test. If one can't be checked, or there is
  more than one reasonable reading of the request, stop and ask instead of picking one
  silently. This covers runtime assumptions most of all: what exists before what, event
  ordering, cache warmth, a single replica or a single region. A design that only works
  while one of those holds must either enforce it or survive its failure, and the PR names it.
- **Push back.** If a simpler approach exists, or the request rests on something untrue, say
  so before writing code.
- **Simplicity first.** The least code that solves the problem: no features, abstractions,
  configurability or error handling for cases nobody asked for or that can't happen. If
  200 lines could be 50, rewrite it.
- **Define done before starting.** Turn the task into checks that prove it: "fix the bug" is
  a test that reproduces it, "refactor X" is the suite passing before and after. For
  multi-step work, write the plan as steps, each with the check that verifies it.
- **Evidence over assumptions.** Reproduce a bug before fixing it, and find the root cause instead of patching the symptom.
- **Find files before reading them.** File and symbol names in issues, reviews and old notes
  go stale. Locate them with `rg --files | rg <name>` or `rg <symbol>` before opening one.
- **Fail fast on invalid states.** Assert invariants; don't hide defects behind defensive conditionals.
- **Clean as you go.** In the same PR, fix stale code in the files your change edits
  (unread fields, outdated comments, dead functions) and remove anything your change leaves
  unused, including whole files. Stale code in files you don't edit goes in an issue.
- **Features ship with an e2e test**: a test in the `tests/e2e/` shard whose install it needs,
  calling `t.Parallel()` unless it restarts the API or agent or changes what every workspace
  shares. `mise run e2e <shard> [test]` builds the shard's kind cluster from a clean machine
  and cleans up after itself.
- **Run e2e sparingly.** Unit and DB tests come first. Locally, run only the test your change
  affects, against a kept platform (`mise run e2e <shard> <test> --keep`, then rerun with
  `--skip-build`); the PR's CI is the from-scratch run. A setup failure is a harness bug to log and fix, not a reason to
  loop reruns.

## Dependencies and Configuration

- **Every version is pinned in a file Renovate tracks** (go.mod, package.json, mise.toml, chart
  values, Dockerfiles, workflows). Never write a version in code or a script; read it from the
  tracked file. New pins start at the latest release. Container images carry a tag and a
  digest; a version a Dockerfile or Makefile pins outside a `FROM` line takes a
  `# renovate: datasource=... depName=...` line above it. `mise run lint:versions` checks the
  images, and that tests/pyproject.toml requires the Python minor version mise.toml pins.
- **A build reports the version it was tagged as.** Every Go binary reads it from
  `-ldflags "-X main.version=..."`, which each Dockerfile fills from the `VERSION` build arg.
  `images.yml` passes the tag `ci.yml` publishes (`sha-<commit>`), the CLI release its git
  tag (`vX.Y.Z`), and e2e `e2e` for the images it builds itself. Without one, a binary reports its Go
  module version, `(devel)` inside Docker. The API and the agent report `LOCO_RELEASE_VERSION` when it is set, which
  the platform release and each main build set through each chart's `releaseVersion` value. The UI build reads the same `VERSION` build arg and
  serves it as `/version.json` and a `loco-version` meta tag, `(devel)` without one. The charts
  in this repository have no default tag for Loco images; a release and each main build set it in the charts they package.
- **One source per value.** Don't repeat a chart value as a Go default or a script constant.
- **Read configuration once at startup** into a config struct, like `newAPIConfig()` in
  `api/config.go`, with the typed env readers in `internal/envconfig` (shared) and `api/env.go` (API-only); no `os.Getenv` elsewhere. Invalid configuration panics. Limits, timeouts
  and defaults an operator sets are config fields; internal tuning no install sets is a named
  constant beside the code that uses it.

## Code Style

Load the user-level `go-review` skill before writing or reviewing Go.

- Write new tooling in Go under `tools/`; existing Python tooling can stay. Development tooling has no tests. Code that builds the published release, under `tools/platform-release`, keeps its tests.

## ConnectRPC traps

- Set response headers before calling the next interceptor: unary responses are
  written inside that call, so headers set afterward are lost. Server interceptors
  run before decoding; keep authentication at that boundary.
- Config and Agent stay outside the authenticated server. Preserve that interceptor
  boundary, and include both servers when deriving reflection's service list.
- Connect scrubs plain handler errors and errors forwarded from another RPC. Map
  forwarded errors explicitly. `rpcerr.New(code, err)` exposes `err.Error()` to the
  client; use explicit public messages with `WithCause` for private diagnostics.
- The 4 MiB per-message read limit is deliberate. Do not add
  `connecthttp.WithReadMaxBytes(0)` to work around a rejected request.

## Repo Hygiene

Read [CLAUDE.local.md](CLAUDE.local.md) when present for this checkout's Git and PR workflow.

## Generated Code

Do not edit generated files directly. Regenerate after changing their sources:

- Protobuf definitions, SQL queries or migrations: `mise run gen`.
- Kubernetes API types or controller markers: `mise run controller:gen` (deep copies, CRDs, RBAC and chart copies).

Review generated diffs; CI checks for drift. When the `gateway-helm` dependency changes, bump the
version of its CRD bundle in `tools/platform-release/crds.yaml`; CI checks it against the published version.

## Charts

Read [charts/AGENTS.md](charts/AGENTS.md) before chart work.

## loco.yaml

- **Types and validation**: `internal/locofile` (`types.go`, `job.go` for `jobs:`, `bucket.go` for `buckets:`,
  `volume.go` for `volumes:`,
  `validate.go`, `merge.go` for environment overrides). `schemas/loco.v1.json` is the JSON Schema editors load;
  `TestSchemaMatchesTypes` reflects over the types and fails when the schema drifts.
  `TestSchemaSizeBoundsMatchResourceValidation` in `api/pkg/configplan` fails when the schema's
  CPU, memory and replica bounds drift from `k8sapi/v1alpha1/validator.go`.
- **Commands**: `loco infra init|validate|plan|apply|transfer` and `loco deploy`. A file belongs to
  one `partial`; `transfer` moves a service between partials. `deploy` builds the source services
  once and calls `PlanService.Apply`.
- **Domains**: `domains` holds at most one full hostname under an app domain a cluster reports; without
  it the service is private. The app domain comes from the API, never from the CLI.
- **Defaults and limits**: the API owns them (`GetConfig`, plan validation); the CLI hard-codes no defaults. `loco infra validate` checks the bounds in `schemas/loco.v1.json` and `internal/locofile` offline.
- **Reference**: `docs/content/deployment/loco-yaml.md` documents every field.

## Frontend

Read [web/AGENTS.md](web/AGENTS.md) before frontend work.

## Code Review Rules

Codex reviews every PR on GitHub as `chatgpt-codex-connector[bot]`, again on each pushed commit, and posts
its findings as inline review comments. List them with
`gh api repos/team-loco/loco/pulls/<pr>/comments --jq '.[] | select(.user.login == "chatgpt-codex-connector[bot]")'`
after each push, before handoff and before merge. Every finding gets a fix or a reply: fix relevant findings
and verify the pushed change before resolving the thread; answer a finding that does not apply with
evidence in its thread. A PR with an unanswered Codex finding is not ready to hand off or merge.

A pull-request review runs three passes in this order. Every finding gives `file:line` and the evidence its pass asks
for. Material architecture, complexity and minmax findings are P1 even when nothing is broken; a design that cannot
work as built is P0. Cosmetic findings are not reported.

1. **Architecture.** Reconstruct the requirement from the PR description, any linked issue and the surrounding code
   before reading the diff. Judge where the change lives, which mechanism it uses, and what it reuses or duplicates.
   A finding names the design to use and what the current one costs: a duplicated mechanism, a wrong owner, a
   guarantee it breaks.
2. **Code.** Complexity first, then correctness, edge cases, regressions and the rules in this file. A correctness
   finding gives a concrete failure scenario: the input or state, and the wrong result. These are findings too, each
   with the clearer version written out: a condition with more than two clauses and no name, a branch per kind of
   user, a change that undoes an earlier fix in the same files without the PR body saying why, and a test that still
   passes when the behaviour it covers breaks. A branch that authorization or a business rule requires is not a finding.
3. **Minmax.** Look for a substantially smaller implementation with the same required behaviour. A finding says what
   to remove, what replaces it, and why behaviour is unchanged. In order of value:
    - A new mechanism that duplicates an existing one or solves a problem nobody has: a cache, retry loop, registry,
      background worker, config knob or compatibility layer.
    - New code where an existing package, dependency or UI component already does the job.
    - Redundant state: a field derivable from others, two representations of one fact.
    - One-implementation interfaces, pass-through layers, forwarding wrappers and single-use helpers.
    - Checks for unreachable states and fallbacks that hide broken invariants.
    - Tests that assert implementation details or repeat existing coverage.
    - Scope the requirement did not ask for.

   A reduction never weakens security, durability, error semantics, concurrency safety or compatibility. Cosmetic
   edits and line-count golf are not findings. When the change is already close to minimal, the review says so in one
   line.
