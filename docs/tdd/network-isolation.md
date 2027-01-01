# TDD: Environment Network Isolation

## Problem

Without network policies, any pod can reach any other pod cluster-wide via `.cluster.local`
DNS, so a compromised or misbehaving app could reach other workspaces' apps, platform
internals, or cloud metadata.

## Model

Each environment has one namespace per cluster, named by the `loco-worker` chart value
`global.workspaceNamespacePrefix` (`loco-ws-` by default) followed by the environment ID. It holds
that environment's apps and carries the workspace ID label `loco.io/workspace-id` and the
environment ID label `loco.io/environment-id`.

- Apps in one environment's namespace can reach each other on any port. Apps in other
  environments, including other environments of the same workspace, cannot.
- Nothing else can reach an app, except the Envoy Gateway proxies on the app's container
  port when the app has a route.
- Apps can reach DNS, the telemetry collector's OTLP ports, and public addresses. They
  cannot reach other environments, platform namespaces, private address ranges, or cloud
  metadata.
- Cross-environment traffic, and so cross-workspace traffic, is never allowed and has no
  configuration option.

---

## Cluster namespace inventory

| Namespace | Role |
|---|---|
| `loco-ws-*` | environment namespaces, one per environment per cluster, holding its apps |
| `loco-system` | agent, controller, Envoy Gateway proxies (`gateway.envoyproxy.io/owning-gateway-name=eg`) |
| `loco-obs` | workload-collector (OTLP receiver), cluster-collector; the `loco-worker` chart's `workloadCollector.namespaceOverride` |
| `kube-system` | kube-dns |
| `cert-manager` | cert-manager |

---

## Allowed traffic

### Ingress into an environment namespace

| Source | Port | Reason |
|---|---|---|
| pods in the environment's namespace | any | apps of one environment talking to each other |
| Envoy Gateway proxies in `loco-system` | the app's container port, routed apps only | HTTP traffic forwarding |

### Egress from an environment namespace

| Destination | Port | Reason |
|---|---|---|
| pods in the environment's namespace | any | apps of one environment talking to each other |
| `kube-system` kube-dns pods | 53 UDP + TCP | DNS resolution |
| `workload-collector` in the observability namespace | 4317, 4318 TCP (`workloadCollector.ports` in the `loco-worker` chart) | traces and metrics |
| `0.0.0.0/0` and `::/0`, except reserved ranges and the cluster's own ranges (below) | any | external APIs |

Everything else is denied.

### Internet egress exclusions

Loco must work on any Kubernetes cluster, so the internet policy does not assume the
cluster's addresses are private. It excludes two sets:

- **Reserved ranges**, fixed: `0.0.0.0/8`, `10.0.0.0/8`, `100.64.0.0/10`,
  `169.254.0.0/16` (includes cloud metadata), `172.16.0.0/12`, `192.168.0.0/16`,
  `198.18.0.0/15`, `224.0.0.0/4`, `240.0.0.0/4`, `64:ff9b::/96` (NAT64, can reach internal
  IPv4), `fc00::/7`, `fe80::/10`, `ff00::/8`.
- **The cluster's own ranges**, discovered at reconcile time: every Node's
  `spec.podCIDRs` (or `spec.podCIDR`), every Node's `InternalIP` as a /32 or /128, and
  the CIDRs of `networking.k8s.io/v1` `ServiceCIDR` objects. If the ServiceCIDR API is not
  served, service ranges are skipped. This covers clusters whose pod or node addresses are
  publicly routable, such as IPv6 global unicast pod ranges.

Each range goes under its family's block (IPv4 under `0.0.0.0/0`, IPv6 under `::/0`).
Ranges already inside a reserved range are left out, and the lists are deduplicated and
sorted, so the policy only changes when the cluster's ranges do. The controller watches
Nodes and, when a node is added, removed, or its pod CIDRs or internal addresses change,
reconciles one Placement per environment, which re-applies that namespace's policies.

### Private egress for build pods

Build pods get the policies above and no private destination. An operator opens one with
the `loco-worker` chart value `builds.privateEgress`, a list of `{cidr, port}` entries, each
rendered as a TCP egress rule to that CIDR on that port. The `allow-private-egress`
policy is applied on every reconcile, so removing an entry revokes it.

When `agent.controlPlaneAddress` names a Service, the `loco-worker` chart adds
`allow-control-plane-egress`: TCP egress to the Envoy Gateway proxies in that Service's
namespace, except the worker's own, on the address's port. The bundled registry is served
there. The policy matches pods, so it covers connections the cluster routes to them itself: to
the Service, and to its load balancer IP unless the Service's status has `ipMode: Proxy`.

---

## Implementation

The controller owns the namespace and creates the policies with server-side apply under
its field owner, before any workload.

### Environment policies

Fixed names, identical for every app in the namespace, so the apps sharing it apply the
same object and never overwrite each other. They go away with the namespace, which the agent
deletes when the environment or its workspace is deleted.

| Policy | Effect |
|---|---|
| `default-deny` | all pods, ingress and egress, no rules |
| `allow-environment` | all pods, ingress from and egress to every pod in namespaces labelled with the environment's ID, managed by the controller and marked as Loco app namespaces |
| `allow-dns-egress` | egress to kube-dns on 53 UDP and TCP |
| `allow-telemetry-egress` | egress to `workload-collector` on 4317 and 4318 |
| `allow-internet-egress` | egress to public addresses, excluding the ranges above |

The `allow-environment` peer selects namespaces by the environment ID label that the controller
sets on each environment namespace, so it cannot open traffic to another environment, including
another environment of the same workspace. The controller deletes any `allow-workspace` policy,
which admits every environment of the workspace, after it applies `allow-environment`, so traffic
inside the environment is never cut.

### Per-app gateway policy

`resource-<resourceId>-gateway` selects the app's pods (`app: resource-<resourceId>`) and
allows ingress from the Envoy Gateway proxy pods in `loco-system` on the app's container
port. It exists only while the app has a route: the controller deletes it when routing is
removed and when the app is deleted.

### Pod hardening

The namespace enforces, audits and warns the `restricted` Pod Security profile. App pods
use the image's chosen user inside a user namespace, with the `RuntimeDefault` seccomp
profile, no privilege escalation and all capabilities dropped. Neither the pod nor its
ServiceAccount mounts an API token.

---

## Out of scope

- Per-app isolation inside an environment. If needed, an app could opt out of `allow-environment`
  with its own deny policy.
- L7 / HTTP-level policies.
- Egress to `loco-system` from app pods: apps call the API through its public domain.
