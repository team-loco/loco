# Platform releases

The release CLI is Go code in `tools/platform-release`, split by command execution, registry publication, artifact packaging, bundle rendering and local builds. The `mise run release:*` tasks run it with `go run ./tools/platform-release`.

A release publishes the two Loco charts at the Loco version, with their image digests as defaults. The Gateway CRD bundle and each mirrored chart are versioned on their own and published as immutable OCI artifacts. A Flux OCI bundle, published with each release, pins chart, CRD bundle and image digests for control-plane and worker clusters.

## Charts and the CRD bundle

A release packages `loco-control-plane` and `loco-worker` at version `X.Y.Z`. It writes the image digests, `releaseVersion` and the worker's `gateway-helm.enabled: false` into the packaged `values.yaml`, and sets `appVersion` to the same version. In the source, `Chart.yaml` stays at `0.0.0`, without an `appVersion` or a default Loco image tag.

The worker chart holds the Placement and Build CRDs. The Gateway CRD bundle takes its version from `tools/platform-release/crds.yaml` and holds the CRDs of the `gateway-helm` dependency `charts/loco-worker/Chart.yaml` pins, which are too big for a Helm release. The cert-manager and CloudNativePG charts are mirrored at the upstream versions `charts/cert-manager.yaml` and `charts/cloudnative-pg.yaml` pin. Envoy Gateway is mirrored as its own chart at the `gateway-helm` version the worker chart pins.

Bump the CRD bundle's version when the `gateway-helm` dependency changes. Pull requests run these checks:

```sh
mise run lint:charts
mise run lint:crd-versions
mise run lint:published-versions OWNER/REPOSITORY
```

`lint:charts` runs `ct lint` on the changed charts. `lint:crd-versions` compares against the merge base with `origin/main`; pass another ref as its argument for a stacked branch. `lint:published-versions` packages the CRD bundle and every mirrored chart and compares each with the same version in the registry, the comparison below; it fails a pull request that changes their content without a version bump.

Every push to `main` that touches charts, CRDs or this tooling runs `mise run release:artifacts`. It publishes each version the registry does not hold yet and skips a version already published with the same content. A version already published with different content fails the run. The check compares the files inside the published layer with the new package and ignores tar metadata and compression, so repackaging the same content compares equal. A failure names the differing files.

## Releases

A release publishes one Loco version: the Loco charts and the platform bundle `X.Y.Z`, and release `vX.Y.Z`, whose assets are the `loco` and `locoadm` binaries, `checksums.txt` and the bundle's `release.json`. Nothing releases on push. Start one by hand from `main`; it releases the head of `main` at that moment:

```sh
gh workflow run release.yml --ref main \
  -f version=0.7.0 \
  -f summary="Dashboard sign-in works with plain-HTTP identity providers."
```

`summary` is required: plain prose saying what changed, which opens the release notes above the generated list of merged pull requests. `version` takes `X.Y.Z` without a `v` prefix and defaults to the latest `v*` tag with its patch bumped. It must be 0.13.0 or higher, because the registry holds chart versions up to 0.12.83. The binaries report `vX.Y.Z` as their version.

Before publishing anything, the workflow fails unless it was dispatched from `main`, `summary` is not blank and tag `vX.Y.Z` does not exist. It then calls `ci.yml` on the commit with every check selected, whatever files the commit changed: the e2e and installation e2e suites, chart lint of every chart, and the mirrored chart and CRD bundle publication a push to `main` runs, which fails when a published version holds different content. A pass a push to `main` saved for the same inputs does not stand in for a check. Nothing publishes unless that run's `CI Gate` passes. Then the workflow builds the binaries and publishes the charts and the bundle, which fails when bundle version `X.Y.Z` exists, chart version `X.Y.Z` holds different content, a mirrored chart or CRD bundle version is not published, or a `sha-<commit>` image lacks a linux/amd64 or linux/arm64 manifest or a provenance attestation. The commit's own `CI` push run publishes those images once its `CI Gate` passes, so a failed push run needs a successful re-run first. Last, it creates release `vX.Y.Z` as a draft, uploads its assets and publishes it, which tags the commit. A run that fails after the bundle is published leaves no tag; rerun it with the next version.

The bundle pins the Loco charts of the release, and the mirrored chart and CRD bundle versions in the source, by digest. Its `release.json` records the release version, source commit, artifacts and images. Bundle publication accepts stable releases. Configure the `platform-release` GitHub environment to permit only `main`. Publishing requires package write access; it never connects to Kubernetes.

Artifacts use these repository paths under `ghcr.io/<owner>/<repository>`:

```text
charts/loco-worker
charts/loco-control-plane
charts/cert-manager
charts/cloudnative-pg
charts/gateway-helm
crds/gateway
platform
```

Flux 2.10.0 is the minimum supported version; `mise.toml` pins the CLI used for validation. Select `./control-plane`, `./worker` or `./all` as the Flux Kustomization path. The worker entry point installs only worker services; the combined entry point runs both roles on one cluster. `./postgres-operator` is an opt-in entry point beside one of them: it installs the CloudNativePG operator for the control-plane chart's `postgres.enabled`. Without it the operator supplies Postgres.

Set these GHCR packages to public. Artifact publication fails until every published chart and CRD bundle permits anonymous pulls, and the bundle requires anonymous access to every artifact and image it pins.

The bundle publisher verifies each reused `sha-<commit>` image's GitHub attestation against the main source commit and `build-push.yml` signer. Helm dependency versions come from the chart lockfiles.

Point an `OCIRepository` named `platform-bundle` in `flux-system` at the `platform` repository. Reconcile its selected entry point. The bundle applies these layers with health checks and dependencies:

| Layer | Dependencies |
|---|---|
| `loco-namespaces` | None; creates namespaces and the `platform-reconciler` service account and cluster binding |
| `loco-crds` | Namespaces; retains CRDs, removes the Kustomizations and sources of retired CRDs and checks the expected artifact revision |
| `loco-infra` | CRDs; installs cert-manager and Envoy Gateway as separate releases |
| `loco-control-plane` | Infrastructure and operator-owned `loco-cluster-config` |
| `loco-worker` | Infrastructure and operator-owned `loco-cluster-config` |
| `loco-postgres-operator` | Namespaces; installs the CloudNativePG operator in `cnpg-system`, only from the `./postgres-operator` entry point. The operator's `loco-cluster-config` depends on it, so the control-plane release waits for its CRDs |

The namespace layer uses Flux's bootstrap permissions to create the reconciler identity. The other layers use that service account. The operator's `loco-cluster-config` Kustomization depends on `loco-namespaces`, decrypts standalone Secrets and can install an issuer. Each internal dependency checks the bundle content revision, observed generation and Ready condition, including during uncommitted local builds from one commit.

Each Helm release accepts an optional `<release>-values` ConfigMap and `<release>-secrets` Secret, with a `values.yaml` key. Values sources are operator-owned; credentials belong in standalone Secrets referenced by name. Bundle values pin Loco images and disable the gateway subchart in the worker release. Envoy Gateway runs separately in `GatewayNamespace` mode. The `loco-crds` layer prunes, so when a release stops shipping a CRD the upgrade removes that CRD's Kustomization and `OCIRepository`. The CRD and its objects stay: the Kustomization of a CRD bundle disables pruning, so deleting it deletes nothing it applied, and each CRD also carries prune protection.

CRD Kustomizations check for drift every hour, reducing repeated schema validation by the Kubernetes API server. Failed reconciliations retry every five minutes. Their OCI sources still poll every five minutes; Flux handles source revision and Kustomization spec changes immediately, outside the drift interval. Manual changes to installed CRDs can therefore persist for up to an hour before automatic correction.

Worker values set `agent.joinToken.existingSecret`, `global.region` and `global.exporter.endpoint` for enrollment and telemetry. Control-plane values supply the API environment Secret, identity provider, external Postgres, registry and object storage configuration. See `examples/gitops/` for the operator repository layout.

## Releases from source

`locoadm install` and `locoadm upgrade` read a local `release.json` with `--release FILE`.

`release:local` builds the checkout, including uncommitted changes, into a registry you run. It packages the mirrored charts and CRD bundles, builds and pushes the six images concurrently for the Docker daemon's platform, then publishes the Loco charts and the layered Flux bundle after every image succeeds. It uses version `0.0.0-local.g<commit>`, replacing an earlier push of that version. `--push` is the registry address on this machine, served over plain HTTP when it is `localhost:<port>`, a loopback or a private (RFC 1918) address. `--address` is the name the `release.json` gives the same registry, which both `locoadm` and the cluster's nodes must reach. The registry must allow anonymous pulls of the pushed repositories.

```sh
mise run release:local -- --repository team-loco/loco \
  --push localhost:15000 --address registry.example.localhost:15000 \
  --username push --password "$REGISTRY_PASSWORD" > release.json
```

Build `loco` and `locoadm` from the same commit, with the version the `release.json` names:

```sh
version=$(jq -r .version release.json)
for binary in loco locoadm; do
  go -C cmd build -ldflags "-X main.version=v$version" -o "../bin/$binary" "./$binary"
done
```

Validate packaging and failure paths without registry writes:

```sh
mise run test:platform-release
mise run test:platform-render
mise run lint:charts
mise run lint:crd-versions
mise run lint:actions
```
