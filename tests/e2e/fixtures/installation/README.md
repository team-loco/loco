# Installation acceptance

Four suites install Loco on a disposable kind cluster. `tools/installation-e2e` owns the runner; this directory owns its external fixtures: PostgreSQL, an identity provider, a registry and S3 buckets.

- `mise run e2e:installation` installs and upgrades with `locoadm install` and `locoadm upgrade`, then runs the public operator and application commands.
- `mise run e2e:installation-flux` installs older versions of both charts through Flux from `examples/gitops`, upgrades them to the checkout and checks its identities, credentials and a source deploy.
- `mise run e2e:installation-helm` installs and upgrades the packaged charts with the `helm` and `kubectl` commands of the [installation guide](../../../../docs/content/reference/installation.md#install-the-charts-with-other-tools).
- `mise run e2e:installation-argocd` installs and upgrades the packaged charts through Argo CD from the Applications in [`examples/argocd`](../../../../examples/argocd).

Each writes its settings with `locoadm init --single-cluster --name installation`, deep-merges the per-release overrides under `values/` into them and adds the registry Secrets of `values/secrets.yaml`. An operator pod in the cluster runs every command; fixture DNS points at cloud-provider-kind LoadBalancers, including wildcard application routing. `locoadm` runs `install` and `upgrade` with an empty `PATH`. A secret audit searches command output, subprocess arguments, operator files and Helm's records for the values of every credential Secret, after the worker attaches and at the end.

## `locoadm install` and `locoadm upgrade`

The runner publishes the checkout with `release:local` and writes two release files. `head.json` is version 0.2.0 and `baseline.json` version 0.1.0. Both hold the same images, with the two Loco charts published again at the release's version. An upgrade between them exercises the version rules, chart upgrades and the survival of identities and credentials, and cannot find a break between two real releases.

The first `install` gets a SIGINT while the control-plane chart installs and must report the interruption. The second finishes the installation. While it waits for DNS, the runner creates the certificate issuer and the control plane's DNS records, then approves the command's device sign-in through a verified Dex identity under closed signup. The secret audit also runs before and after the sign-in.

`upgrade` runs without a directory and keeps the installed values. A transit ciphertext created before the upgrade must decrypt afterwards, the ingest signing key must keep its public identity, and the agent identity, seal material, initialization material and ClickHouse credentials must be unchanged. The API and the agent must report the installed version before and after. A fresh sign-in and a 72-hour join token exercise the CLI against the upgraded API.

The application workflow checks that the installation's only region is the API's default, builds source, checks CA-verified HTTPS and enforces build-network isolation. With `DOCKER_HUB_MIRROR` set, the worker's `builds.buildkitdConfig` mirrors `docker.io` to that address and `builds.privateEgress` lets build pods reach it. `locoadm verify` creates its own source service and checks secret and log delivery. An upgrade whose only change is one variable added to the API environment and one removed must reach the running API through one new Helm revision of the control-plane chart, and repeating it must add no revision. `helm rollback` of the worker and then the control plane to their 0.1.0 revisions must bring both back with the same credentials and identities. Last, `locoadm upgrade` with changed control-plane values upgrades to 0.2.0 again and turns on TLS, and the gateways must accept TLS 1.3 with HTTP/2 only. A build pod must reach the Service of the control plane's gateway and still not the Kubernetes API. The agent must then register and sync through `agent.controlPlaneAddress`, with the public API hostname resolving to an unroutable address in its pod, and must refuse the gateway once it serves the certificate of another host.

Recovery exports ciphertext to separate throwaway age custodians. A disposable OpenBao instance restores the raft snapshot with the exported seal key, restarts to exercise auto-unseal, decrypts an existing ciphertext and signs data with the original ingest identity. Temporary roots are revoked and disposable resources are removed after success or failure.

## Flux

The runner copies `examples/gitops`, adds the settings and Secrets of `locoadm init`, moves the worker to the control plane's cluster and points the chart repository at the fixture's registry. It pushes three states of that repository as OCI artifacts: the control plane at `0.0.0-baseline`, the same with the worker, and both charts at the checkout's version. Switching the source's tag stands in for a Git push.

After the upgrade every platform workload must run its current revision with all replicas ready, the API and the agent must report the checkout's version, the worker must send a heartbeat under the same registration and agent key, and the OpenBao and ClickHouse credentials must be unchanged. No Loco or ClickHouse operator CRD may hold a baseline description. The three copies of the system ingest token must keep their UIDs. The recovery checks above run around this upgrade too, followed by a fresh sign-in, a source deploy served over HTTPS and `locoadm verify`.

## Helm

The operator pod runs the shell blocks of the guide's section as written, with the fixture's context, settings directory and registry in place of the guide's, and the checkout's `release.json` and namespace manifest in place of the downloads. `helm` runs with `--plain-http`, since the fixture's registry serves no TLS. The suite picks each block by the command it must contain, and fails when a block is missing, repeated or out of order.

`release:local` packages the head charts. The runner pulls both, sets `0.0.0-baseline` as their version, their `releaseVersion` and every description in the Placement, Build and ClickHouse operator CRDs, and publishes them again as the charts to upgrade from. ClickHouse runs in the cluster, as `locoadm init` configures it.

The suite registers the worker with the API call the dashboard's **Add cluster** makes. The baseline must report its version from the API and the agent, build and serve an application over HTTPS and pass `locoadm verify`. The upgrade reruns the cert-manager, Envoy Gateway, control-plane and worker blocks. Then the API and the agent must report the head version, every workload must be ready, the credentials and the worker's identity must be unchanged, the application must answer, and no Loco or ClickHouse operator CRD may hold a baseline description. The ClickHouse operator's CRDs reach that state through its hook Job alone.

The suite then adds a variable to the API environment, removes another and runs the guide's restart block, after which the API must use both changes. Last, a second source deploy must build, serve over HTTPS and pass `locoadm verify` on the upgraded platform.

`locoadm` writes the settings, signs in, and reads the reported versions. It installs and upgrades nothing.

## Argo CD

The operator pod installs the Argo CD version `operator.Dockerfile` pins and serves a Git repository over HTTP with `git http-backend`. The repository holds the example as written, with the fixture's Git, registry and chart version in place of the placeholders, and the fixture's values files. The versions of cert-manager and Envoy Gateway stay the example's, so the suite fails when `release:local` does not publish them. The baseline charts are those of the Helm suite.

The suite creates the namespaces, the Secrets and the worker's join token with the guide's blocks and applies `root.yaml`; Argo CD applies everything else. The upgrade is two commits, the control plane's version and then the worker's. Every Application must be Synced and Healthy at the committed version. The new version must run a new OpenBao setup Job. The checks of the Helm suite on versions, CRDs, credentials and serving apply.

Two more changes must each run a new setup Job: a commit to a setting only that Job reads, and the deletion of the finished Job. The suite pauses Argo CD before that deletion, and no Job may run until it resumes. A new `collectionInterval` for each Loco chart must replace every collector pod. The suite then deploys a second application, and no Application may sync again.

Last, a commit takes the build namespace out of the worker's settings. Argo CD must wait for an approval with the namespace in place, and the suite ends that sync. It then deletes the worker's Application. The agent must stay until the suite approves the deletion, which must remove it and leave the namespaces and CRDs the chart keeps.

## Not covered

- A control plane and a worker on separate clusters, and a second worker.
- The guide's Helm blocks for the bundled PostgreSQL and the external-dns CRDs.
- An upgrade between different images with Helm or Argo CD. The baseline charts run the head's images; no published release has complete charts to upgrade from.
- Argo CD with a worker on another cluster, the bundled PostgreSQL or the bundled registry.
- cert-manager in the control-plane chart, which the fixture turns off: its ACME ClusterIssuer, the certificates and HTTPS listeners of the API, dashboard and ingest, and the worker's use of the control plane's issuer. The worker uses an issuer of the fixture.
- The dashboard's **Add cluster** form. The Helm suite makes its API call.

## Running

The kind cluster has one control-plane node and two workers. Every node reports the host's CPUs, so each adds that many schedulable CPUs without adding real CPU; the three nodes leave room for the platform's CPU requests and the source build pod.

`--no-teardown` keeps the fixture for inspection. `--skip-build` reuses built images. The default path removes the fixture after success or failure. The run records its kind cluster, its cloud-provider-kind project and its registry port-forward port under a lease of the shared test-resource registry (`internal/testres`), owned by its run directory, so any test harness removes a kept run once its worktree is gone. External credentials are public test identities. The operator image's Docker context excludes run directories, kubeconfigs and local credentials.

`--timeout` bounds host setup and acceptance. Cleanup has a separate deadline after cancellation. Failures report allowlisted build, pod, event and node states plus numeric capacity; stdout, specs and provider response bodies stay private. Failed operator execution includes bounded stderr and identifies administrator-status checks separately from login approval.
