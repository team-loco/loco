# Installation acceptance

Two suites install Loco on a disposable kind cluster. `tools/installation-e2e` owns the runner; this directory owns its external fixtures: PostgreSQL, an identity provider, a registry and S3 buckets.

- `mise run e2e:installation` installs and upgrades with `locoadm install` and `locoadm upgrade`, then runs the public operator and application commands.
- `mise run e2e:installation-flux` installs the newest published release through Flux, upgrades it to the checkout and checks its identities, credentials and a source deploy.

Both write their settings with `locoadm init --single-cluster --name installation`, deep-merge the per-release overrides under `values/` into them and add the registry Secrets of `values/secrets.yaml`. An operator pod in the cluster runs every command; fixture DNS points at cloud-provider-kind LoadBalancers, including wildcard application routing. `locoadm` runs `install` and `upgrade` with an empty `PATH`. A secret audit searches command output, subprocess arguments, operator files and Helm's records for the values of every credential Secret, after the worker attaches and at the end.

## `locoadm install` and `locoadm upgrade`

This suite runs `locoadm init` with `--homelab`, so the installation it upgrades and rolls back has one replica of each service, a 2 GiB ClickHouse without its unread system log tables, and 7-day retention. The Flux suite keeps the default sizing.

The runner publishes the checkout with `release:local` and writes two release files. `head.json` is version 0.2.0. `baseline.json` is version 0.1.0: the same images, with the two Loco charts published again under a lower chart version. An upgrade between them exercises the version rules, chart upgrades and the survival of identities and credentials, and cannot find a break between two real releases.

The first `install` gets a SIGINT while the control-plane chart installs and must report the interruption. The second finishes the installation. While it waits for DNS, the runner creates the certificate issuer and the control plane's DNS records, then approves the command's device sign-in through a verified Dex identity under closed signup. The secret audit also runs before and after the sign-in.

`upgrade` runs without a directory and keeps the installed values. A transit ciphertext created before the upgrade must decrypt afterwards, the ingest signing key must keep its public identity, and the agent identity, seal material, initialization material and ClickHouse credentials must be unchanged. The API and the agent must report the installed version before and after. A fresh sign-in and a 72-hour join token exercise the CLI against the upgraded API.

The application workflow checks that the installation's only region is the API's default, builds source, checks CA-verified HTTPS and enforces build-network isolation. With `DOCKER_HUB_MIRROR` set, the worker's `builds.buildkitdConfig` mirrors `docker.io` to that address and `builds.privateEgress` lets build pods reach it. `locoadm verify` creates its own source service and checks secret and log delivery. An upgrade whose only change is one variable added to the API environment and one removed must reach the running API through one new Helm revision of the control-plane chart, and repeating it must add no revision. `helm rollback` of the worker and then the control plane to their 0.1.0 revisions must bring both back with the same credentials and identities. Last, `locoadm upgrade` with changed control-plane values upgrades to 0.2.0 again and turns on TLS, and the gateways must accept TLS 1.3 with HTTP/2 only.

Recovery exports ciphertext to separate throwaway age custodians. A disposable OpenBao instance restores the raft snapshot with the exported seal key, restarts to exercise auto-unseal, decrypts an existing ciphertext and signs data with the original ingest identity. Temporary roots are revoked and disposable resources are removed after success or failure.

## Flux

The baseline is the newest stable published release, read with `gh api`. Its bundle must have the `control-plane`, `worker` and `all` entry points; otherwise the suite fails with the release's version. The checkout supplies the API image and Goose migrations for both phases, through a Flux patch on the baseline's control-plane chart. After the upgrade the suite recreates the ClickHouse database from the checkout's migrations.

After the upgrade every platform workload must run its current revision with all replicas ready, the API and the agent must run the checkout's image digests and report its release, the worker must send a heartbeat under the same registration and agent key, and the OpenBao and ClickHouse credentials must be unchanged. The three copies of the system ingest token must keep their UIDs. The recovery checks above run around this upgrade too, followed by a fresh sign-in, a source deploy served over HTTPS and `locoadm verify`.

## Not covered

- A control plane and a worker on separate clusters, and a second worker.
- The Helm commands of the installation guide.

## Running

The kind cluster has one control-plane node and two workers. Every node reports the host's CPUs, so each adds that many schedulable CPUs without adding real CPU; the three nodes leave room for the platform's CPU requests and the source build pod.

`--no-teardown` keeps the fixture for inspection. `--skip-build` reuses built images. The default path removes the fixture after success or failure. The run records its kind cluster, its cloud-provider-kind project and its registry port-forward port under a lease of the shared test-resource registry (`internal/testres`), owned by its run directory, so any test harness removes a kept run once its worktree is gone. External credentials are public test identities. The operator image's Docker context excludes run directories, kubeconfigs and local credentials.

`--timeout` bounds host setup and acceptance. Cleanup has a separate deadline after cancellation. Failures report allowlisted build, pod, event and node states plus numeric capacity; stdout, specs and provider response bodies stay private. Failed operator execution includes bounded stderr and identifies administrator-status checks separately from login approval.
