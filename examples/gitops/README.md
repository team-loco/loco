# Loco GitOps repository

This repository installs Loco with Flux 2.10 or later. Copy it into your own Git repository and follow [Install through Flux](https://docs.loco.build/reference/installation#install-through-flux).

```text
clusters/          What each cluster's Flux applies; the --path of flux bootstrap
  control-plane/
  worker/
infrastructure/    Namespaces, the chart repository, cert-manager and Envoy Gateway, for every cluster
  cloudnative-pg/  The operator of the bundled PostgreSQL, off by default
control-plane/     The loco-control-plane HelmRelease, its values and its Secrets
worker/            The loco-worker HelmRelease and its values
```

`infrastructure` becomes ready before Flux applies `control-plane/` or `worker/`.

To upgrade Loco, change `spec.chart.spec.version` in `control-plane/release.yaml`, wait until the release is ready, then change it in `worker/release.yaml`.

Every cluster shares the prerequisite versions in `infrastructure/`, so changing one upgrades it on all of them. To upgrade one cluster at a time, give each its own copy of the directory and set `spec.path` in its `infrastructure.yaml`.

Run `locoadm check .` before you push; it names the settings you have not filled in.

The Secrets in `control-plane/secrets/` hold example credentials. `locoadm init` generates real ones. Encrypt them before you commit them.
