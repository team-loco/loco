# Platform delivery with Flux

Operators install Loco with `locoadm`, with Helm, or through Flux. All three install the same charts. This document describes the Flux path; [Install through Flux](../content/reference/installation.md#install-through-flux) has its steps.

## Ownership

| Concern | Owner |
|---|---|
| Charts and images, versioned per release | Core |
| Cluster inventory, values, Secrets, chart versions | Each operator's repository |
| Installation, upgrades, drift correction | Flux on each cluster |
| Cluster provisioning, networking, CNI | Operator's provisioning tools or provider |
| Registration, join tokens, verification, recovery | `locoadm` |
| Customer workloads | API, agent and application controllers |

Each cluster runs its own Flux and reads its own directory under `clusters/`. No cluster holds credentials for another. CI holds no kubeconfig.

Customer workloads follow the API → agent → `Placement` path and stay outside Flux's inventory.

## Repository

`examples/gitops` is the repository an operator copies. It holds plain Flux objects:

| Flux Kustomization | Contents | Depends on |
|---|---|---|
| `infrastructure` | `loco-system` with its Pod Security labels, `cert-manager`, the `HelmRepository` of Loco's charts, cert-manager, Envoy Gateway, optionally CloudNativePG | None |
| `loco-control-plane` | `HelmRelease`, values ConfigMap and Secrets | `infrastructure` |
| `loco-worker` | `HelmRelease` and values ConfigMap | `infrastructure` |

Each Kustomization waits until its objects are ready. A `HelmRelease` names its chart by version, and the Loco charts hold their release's image digests as default values. Values live in the repository; credentials are Secrets the values name.

`HelmRelease` objects live in the namespace they install into, and the `HelmRepository` in `flux-system`. Flux never prunes the namespaces, which hold the volumes.

## CRDs

| CRDs | Upgraded by |
|---|---|
| Placement and Build | Templates of the worker chart |
| ClickHouse operator | A Job of the control-plane chart |
| cert-manager | Templates of its chart |
| Gateway API and Envoy Gateway | `upgrade.crds: CreateReplace` on the `envoy-gateway` HelmRelease |
| external-dns | `upgrade.crds: CreateReplace` on the `loco-control-plane` HelmRelease |

CRD changes are additive because worker clusters upgrade independently.

## Secrets

Core has no SOPS dependency. The example lists plain Secret manifests; operators encrypt them or deliver Secrets of the same names with another tool. The Flux decryption key and the Git deploy key are bootstrap inputs. The OpenBao seal key also needs offline custody, because snapshots need it.

A worker's join token stays out of Git. `locoadm cluster create --kube-context` writes its Secret to the worker's cluster. An unenrolled agent retries until the token arrives and keeps its identity after enrollment.

## Upgrades

The control plane upgrades before staging workers, and those before production workers. API minor version N supports agents at N and N−1. Flux cannot order clusters; operators gate each on the previous one's health. Database migrations run at API startup, stay compatible with the previous version and do not roll back.

## Validation

`mise run test:gitops` builds the example with `flux build`, validates it with kubeconform and Flux's schemas, renders both charts with the example values, and requires the prerequisites' versions and values to equal a release's. The Flux installation suite installs both charts from the example at an older version, upgrades them by changing the version, and checks that registrations and credentials stay the same.
