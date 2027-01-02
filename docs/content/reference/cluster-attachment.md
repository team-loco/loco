---
title: "Cluster enrollment"
---

Cluster enrollment binds a worker's agent identity to its API registration. `locoadm install` registers the cluster, delivers the single-use join token and installs the worker software. With Flux, `locoadm cluster create` does the first two.

## Register a worker

[`locoadm install`](installation.md#install) registers a worker in the region its `global.region` names and delivers its token. For a worker that Flux installs, wait until Flux creates `loco-system`, sign in as a system administrator, then deliver the one-time join-token Secret directly to the worker:

```sh
locoadm login --api https://api.example.com --web https://app.example.com
locoadm cluster create --name worker-staging --country us --subdivision ca --kube-context worker-staging
```

The command creates the cluster's region from its country and state or province, in lowercase letters and digits, and prints the region code the API builds: `us-ca-1` for the first region in California. The worker chart's `global.region` must hold that code. A region's first cluster takes the region code as its name when `--name` is omitted. Add another cluster to an existing region with `--region us-ca-1` in place of `--country` and `--subdivision`, and a `--name`; running `--country` and `--subdivision` again creates a new region, `us-ca-2`. For a development cluster, `--local` uses the region `local-1`. [Regions](regions.md) explains the codes.

The agent reports its chart's `global.region` when it registers, and the API refuses a registration from a chart that names another region.

`--kube-context` creates or updates the Secret through the Kubernetes client and prints only a confirmation and the region. A missing namespace fails with instructions to run `locoadm install`, or to bootstrap Flux when Flux installs the worker. `-o secret` prints a plaintext Kubernetes Secret manifest for operator-managed delivery and cannot be combined with `--kube-context`. `--namespace` defaults to `loco-system`; `--secret-name` defaults to `loco-agent-join-token`. Reference that Secret through the worker chart's `agent.joinToken.existingSecret`. The token is bootstrap material outside the operator repository. Core requires no SOPS executable or recipient flags.

Default output is the JSON API response, including the token. Keep both forms out of logs.

Tokens default to one hour. A positive `--ttl` is capped by `LOCO_CLUSTER_JOIN_TOKEN_MAX_TTL`, which defaults to seven days. Operators configure the default through `LOCO_CLUSTER_JOIN_TOKEN_TTL`. The API stores a hash of each token and accepts it once.

For fully unattended installs through Flux, an encrypted token committed to the worker configuration is an option. Use a longer `--ttl`, encrypt the manifest with operator tooling, add its resource entry and configure Flux decryption. Remove the spent file after enrollment.

## Reconcile and inspect

Provision any decryption key your chosen Secret tooling requires. The agent reads the mounted token file and retries enrollment with backoff while the token is missing, empty or rejected. Its retained identity supports restarts without another join token. An agent whose key the API enrolled but whose cluster ID never reached its key Secret recovers the cluster ID by signing with that key, also without a join token.

When the API rejects the agent's stored cluster ID, because the cluster was removed or the API lost its registration, the agent enrolls with the mounted join token and saves the cluster ID that enrollment returns. Without a token, or with one the API rejects, it keeps retrying and logs a warning. Restore a removed cluster with `locoadm cluster restore CLUSTER_UUID`; it keeps its agent key and needs no token. Register a lost cluster again with `locoadm cluster create --kube-context`, which delivers a new token to the waiting agent.

A cluster keeps an environment's namespace while the environment has a placement there or its last placement left within `LOCO_WORKSPACE_NAMESPACE_GRACE` (24 hours by default). At connect and every `agent.inventoryInterval` (10 minutes by default), the agent reports the environment namespaces that hold no `Placement`, and the API answers with the ones to delete. A deleted environment goes at once. The agent deletes only namespaces the API names, and checks again right before deleting that each still holds no `Placement`. One answer deletes at most 100 namespaces; the next report covers the rest. From the agent's inventory, sent at the same interval, the API identifies orphan placements, and the agent deletes their `Placement` objects. Their namespaces wait until that cleanup has finished. Namespace deletion uses UID and resource version preconditions. Other environments in the workspace stay. Loco owns each environment namespace and everything in it, so deleting the namespace deletes any object an operator added there. The agent picks namespaces by Loco's management and environment labels, so namespaces without them stay. A known Placement stays until its per-placement Delete finishes. An orphan Placement is removed even in a kept environment, except one that holds data: the agent never deletes an orphan bucket, which also keeps its namespace, and logs it on each inventory. See [Releases and operations](../operations/self-hosting.md#releases-and-operations) for deleting one.

```sh
locoadm cluster list
locoadm status
```

Status reports pending or enrolled clusters, last heartbeats, API and agent versions and unclaimed administrators. Read the gateway’s load balancer address from Kubernetes or the provider:

```sh
kubectl --context worker-staging get gateway -n loco-system
```

With [DNS records](installation.md#dns-records) on, the control plane points the application wildcard, such as `*.apps.example.com`, at that address once the agent reports it. Otherwise point it there yourself. [Regions](regions.md#hostnames) describes the record. Wait for certificates. Application environments can share a worker cluster. Each keeps separate workloads, secrets and deployment history. Loco’s own staging and production installations use separate clusters.

## Path from the agent to the API

The agent and the API exchange heartbeats, inventories and deployments over one HTTP/2 stream that stays open and carries messages both ways at once. Every proxy between them must pass the agent's messages on as they arrive. Behind a proxy that holds them back, the agent registers but its heartbeats never reach the API, and the region stays unavailable. Hostnames on a Cloudflare Tunnel do this. Give the agent a path to the control plane's gateway that avoids the tunnel.

### Control plane and worker on one cluster

The public name of the API may not work well from inside the cluster: it can lead through a proxy that holds messages back, or to a load balancer that pods cannot reach. On one cluster, `agent.controlPlaneAddress` has the agent connect to the Service of the control plane's gateway. With both charts in `loco-system`, the worker's values are:

```yaml
env:
  CONTROL_PLANE_URL: https://api.example.com
agent:
  controlPlaneAddress: loco-control-plane.loco-system.svc:443
```

The control plane's values need nothing for it:

```yaml
controlPlaneHostname: api.example.com
```

`locoadm init --single-cluster` writes the address. By default the agent connects to the address of `CONTROL_PLANE_URL`. The Service has the name in the control plane's `gateway.service.name`, or in `gateway.name`, `loco-control-plane` by default, and the namespace in `gatewayNamespace`.

`CONTROL_PLANE_URL` stays the public HTTPS URL. The agent asks the gateway for that hostname and verifies its certificate, so the gateway needs a certificate for the API's public hostname that the agent trusts, such as one from Let's Encrypt. Remove the address when only an outside proxy trusts the certificate, such as a CDN's origin certificate: `locoadm` cannot check that. The agent refuses to start when the address is not a host and a port, or when `CONTROL_PLANE_URL` is not HTTPS.

The address covers what the agent sends to the API: registration, the sync stream and requests for registry credentials and ingest tokens. Telemetry collectors, builds and image pulls connect to the public hostnames of the ingest, the registry and the API.

Build pods reach no private address, and on one cluster the registry's hostname can lead to one. When `agent.controlPlaneAddress` names a Service, such as `loco-control-plane.loco-system.svc:443`, the worker chart also lets build pods reach the control plane's gateway on that port, which serves the [bundled registry](installation.md#bundled-registry). This covers a hostname that leads to the gateway Service's load balancer IP when the cluster routes that IP straight to the gateway's pods, as it does for MetalLB and Cilium. When the connection leaves the cluster for a load balancer at a private address (the Service's status has `ipMode: Proxy`, or a hostname in place of an IP), add that address to the worker's `builds.privateEgress`. Do the same for any other registry at a private address.

Do not set it together with the control plane's [`gateway.proxyProtocol.mode`](installation.md#client-addresses), `optional` or `required`: the gateway then admits only the load balancer. `locoadm check` and `install` refuse the two in one directory. There they also refuse an address that names another Service than the gateway's, and a gateway that is off or serves no TLS. They cannot compare the values files when they are in different directories, as in a Flux repository.

### Check the stream

The agent logs `sync stream connected` once the API answers its first message. When three [heartbeat intervals](api-environment.md) pass without a message from the API, the agent closes the stream and opens a new one. If the API never answered on that stream, the logged error says `the API has not answered on the sync stream`, and a proxy that does not carry two-way HTTP/2 streams is the likely cause:

```sh
kubectl --context worker-staging logs -n loco-system -l app.kubernetes.io/name=loco-agent --tail=-1
```

## Renew a pending token

```sh
locoadm cluster join-token CLUSTER_UUID --kube-context worker-staging
```

If a pending token expires, re-run `locoadm cluster join-token CLUSTER_UUID --kube-context worker-staging`. A fresh token invalidates the preceding one. Apply the new Secret directly to the pending worker. The agent identity remains in the cluster after enrollment.

`CreateCluster` requires a UUID request ID. Programmatic callers persist it and reuse it after a lost response: retries recover the same registration and region, while changed identity fields fail. Each CLI create invocation generates a fresh request ID. Use `join-token` for an existing registration.

## List regions

```sh
locoadm region list
```

`list` prints every region's code and the number of its clusters that are not removed. The API's `LOCO_DEFAULT_REGION` names the [default region](regions.md#default-region).

The dashboard's **System** area shows the same clusters to users with a system role: switch it on in the user menu. **Overview** lists every cluster by region with its state, last heartbeat and agent version, problems first, **Storage** lists every volume and bucket with a problem and the storage totals of each cluster, and **Clusters** adds a row menu for system admins to issue a join token, pause, resume, remove and restore a cluster. **Add cluster** creates a cluster and shows its join token, masked until revealed, with the commands that give it to the worker chart. A cluster is *not reporting* when its agent has missed three heartbeats, or has sent none for as long after it enrolled.

Cluster pause, resume, remove and restore are also API operations. Removing an API registration does not provision or destroy Kubernetes infrastructure. Manage the cluster and its software through the operator's own infrastructure tools.
