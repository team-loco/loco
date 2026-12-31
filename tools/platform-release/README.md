# Platform releases

The release CLI is Go code in `tools/platform-release`, split by command execution, registry publication, artifact packaging and local builds. The `mise run release:*` tasks run it with `go run ./tools/platform-release`.

A release publishes the two Loco charts at the Loco version, with their image digests as defaults. The Gateway CRD bundle and each mirrored chart are versioned on their own and published as immutable OCI artifacts. `release.json`, an asset of each release, records all of them by digest.

## Charts and the CRD bundle

A release packages `loco-control-plane` and `loco-worker` at version `X.Y.Z`. It writes the image digests, `releaseVersion` and the worker's `gateway-helm.enabled: false` into the packaged `values.yaml`, and sets `appVersion` to the same version. In the source, `Chart.yaml` stays at `0.0.0`, without an `appVersion` or a default Loco image tag.

The worker chart holds the Placement and Build CRDs. The Gateway CRD bundle takes its version from `tools/platform-release/crds.yaml` and holds the CRDs of the `gateway-helm` dependency `charts/loco-worker/Chart.yaml` pins, which are too big for a Helm release. The cert-manager and CloudNativePG charts are mirrored at the upstream versions `charts/cert-manager.yaml` and `charts/cloudnative-pg.yaml` pin. Envoy Gateway is mirrored as its own chart at the `gateway-helm` version the worker chart pins.

Bump the CRD bundle's version when the `gateway-helm` dependency changes. Pull requests run these checks:

```sh
mise run lint:charts
mise run lint:published-versions OWNER/REPOSITORY
```

`lint:charts` runs `ct lint` on the changed charts. `lint:published-versions` packages the CRD bundle and every mirrored chart and compares each with the same version in the registry, the comparison below; it fails a pull request that changes their content without a version bump.

Every push to `main` that touches charts, CRDs or this tooling runs `mise run release:artifacts`. It publishes each version the registry does not hold yet and skips a version already published with the same content. A version already published with different content fails the run. The check compares the files inside the published layer with the new package and ignores tar metadata and compression, so repackaging the same content compares equal. A failure names the differing files.

## Releases

A release publishes one Loco version: the Loco charts at `X.Y.Z`, and release `vX.Y.Z`, whose assets are the `loco` and `locoadm` binaries, `checksums.txt` and `release.json`. Nothing releases on push. Start one by hand from `main`; it releases the head of `main` at that moment:

```sh
gh workflow run release.yml --ref main \
  -f version=0.7.0 \
  -f summary="Dashboard sign-in works with plain-HTTP identity providers."
```

`summary` is required: plain prose saying what changed, which opens the release notes above the generated list of merged pull requests. `version` takes `X.Y.Z` without a `v` prefix and defaults to the latest `v*` tag with its patch bumped. It must be 0.13.0 or higher, because the registry holds chart versions up to 0.12.83. The binaries report `vX.Y.Z` as their version.

Before publishing anything, the workflow fails unless it was dispatched from `main`, `summary` is not blank and tag `vX.Y.Z` does not exist. It then calls `ci.yml` on the commit with every check selected, whatever files the commit changed: the e2e and installation e2e suites, chart lint of every chart, and the mirrored chart and CRD bundle publication a push to `main` runs, which fails when a published version holds different content. A pass a push to `main` saved for the same inputs does not stand in for a check. Nothing publishes unless that run's `CI Gate` passes. Then the workflow builds the binaries and publishes the charts, which fails when chart version `X.Y.Z` holds different content, a mirrored chart or CRD bundle version is not published, or a `sha-<commit>` image lacks a linux/amd64 or linux/arm64 manifest or a provenance attestation. The commit's own `CI` push run publishes those images once its `CI Gate` passes, so a failed push run needs a successful re-run first. Last, it creates release `vX.Y.Z` as a draft, uploads its assets and publishes it, which tags the commit. A run that fails after the charts are published leaves no tag; rerun it with the same version from the same commit, or with the next version from a newer one.

`release.json` records the release version, source commit, artifacts and images, by digest. The artifacts are the Loco charts of the release and the mirrored chart and CRD bundle versions in the source. `locoadm install` and `locoadm upgrade` install from it, and the [Helm commands](../../docs/content/reference/installation.md#install-the-charts-with-other-tools) read the mirrored charts' digests from it. Flux reads the charts by version. A release takes a stable version. Configure the `platform-release` GitHub environment to permit only `main`. Publishing requires package write access; it never connects to Kubernetes.

Artifacts use these repository paths under `ghcr.io/<owner>/<repository>`:

```text
charts/loco-worker
charts/loco-control-plane
charts/cert-manager
charts/cloudnative-pg
charts/gateway-helm
crds/gateway
```

Set these GHCR packages to public. Artifact publication fails until every published chart and CRD bundle permits anonymous pulls, and a release fails until every artifact and image in its `release.json` does.

`release:platform` verifies each reused `sha-<commit>` image's GitHub attestation against the main source commit and `build-push.yml` signer. Helm dependency versions come from the chart lockfiles.

## Main builds

Every push to `main` also publishes the two Loco charts of its commit, once the `CI` push run's `CI Gate` passes and every image of the commit is published. The `Publish Main Charts` job runs `mise run release:main -- --run "$GITHUB_RUN_ID"`, which packages the charts as `release:platform` does, with the same checks on each `sha-<commit>` image, at a pre-release version. It writes no `release.json` and creates no tag or release. Pull requests and the run a release calls publish none.

The version is `X.Y.Z-main.N`, where `N` is the run number and `X.Y.Z` is the next patch after the newest `v*` tag reachable from the commit whose release was published before the run was created. After a release candidate `vX.Y.Z-rc.K` it is `X.Y.Z-rc.K.main.N`. A later commit's version sorts above an earlier one's, and every version sorts below a release that contains its commit. A re-run keeps the run number, its creation time and the images, so it publishes the same version with the same content.

Flux and Argo CD follow `main` with the version range `>=0.0.0-0` on the same registry; the range also matches every release candidate and release. These builds are untested pre-releases. The registry keeps every version.

## Releases from source

`locoadm install` and `locoadm upgrade` read a local `release.json` with `--release FILE`.

`release:local` builds the checkout, including uncommitted changes, into a registry you run. It packages the mirrored charts and the Gateway CRD bundle, builds and pushes the six images concurrently for the Docker daemon's platform, then publishes the Loco charts after every image succeeds. The version is always `0.0.0-local`, which replaces an earlier push of it. `--push` is the registry address on this machine, served over plain HTTP when it is `localhost:<port>`, a loopback or a private (RFC 1918) address. `--address` is the name the `release.json` gives the same registry, which both `locoadm` and the cluster's nodes must reach. The registry must allow anonymous pulls of the pushed repositories.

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
mise run lint:actions
```
