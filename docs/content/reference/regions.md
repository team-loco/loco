---
title: "Regions"
---

A region is a place Loco runs services. Each region has a code, such as `us-ca-1`. `loco.yaml`, `--region` flags, the dashboard and the worker chart's `global.region` name a region by its code. The API stores regions separately from clusters. A region remains registered when its last cluster is deleted.

## Codes

The API builds a region's code when an operator registers the region's first cluster with a country and a state or province:

```sh
locoadm cluster create --country us --subdivision ca --kube-context worker
```

The code is `{country}-{subdivision}-{n}`. `--country` and `--subdivision` take lowercase letters and digits, so the code is a valid DNS label; the API checks them against no list. `n` is one more than the highest registered region number for that country and subdivision, so the first California region is `us-ca-1` and the next `us-ca-2`. Deleting clusters does not free their region codes.

Each `locoadm cluster create --country --subdivision` creates a new region. Add a cluster to an existing region with `--region` and a `--name`: `locoadm cluster create --region us-ca-1 --name us-ca-1-b`. A region's first cluster takes the region code as its name when `--name` is omitted. A number separates regions in one state or province that fail independently; two clusters in one data center are one region with two clusters.

`locoadm cluster create --local` uses the development region `local-1` for kind and Docker Desktop clusters.

`locoadm region list` prints every region's code and cluster count; `loco region list` prints the regions available to an environment, with available regions first. Its `VOLUMES` column says `daily backups` or `no backups` for a region that can hold [volumes](../operations/volumes.md), and `not available` for one that cannot. The region list keeps offline, silent and degraded regions visible as `offline`, including regions where a resource already runs. A region is `available` only when its cluster passes the same eligibility check as deploys: active, not removed, healthy, with a recent heartbeat and support for the application platform. The default eligible application cluster wins, then the oldest. A region is `full` when that cluster has no room for one replica of the smallest size `GetConfig` allows. The dashboard shows a full region as a disabled region card marked Full, except for a resource already configured there, which can still remove it.

## Default region

The default region is the code the API's `LOCO_DEFAULT_REGION` holds, set through the control-plane chart value `defaultRegion`. While the setting is empty, as `locoadm init` leaves it, the default is the only region with a cluster that is not removed. Creating a cluster in a second region ends that default, even before its worker connects, and deactivating that cluster does not bring it back; removing it does. To keep a default once you add a second region, set it to the `global.region` of the first worker, or to the code `locoadm cluster create` prints; that command suggests the setting for the first region. `loco infra init` writes the default region into new files, `loco deploy` without a `loco.yaml` deploys to it, and the dashboard preselects it for a new service, job or bucket and marks it in a service's region settings. A full default region stays selected, and its deploy fails until the region has room or you pick another. The default applies while its region has an active cluster that runs applications on the platform the installation builds for, even when that cluster is offline. Without a default that applies, nothing is preselected, `loco infra init` fails, and so does `loco deploy` without a `loco.yaml` and without `--region`. A `loco.yaml` that names its regions still deploys. The API logs a warning naming `LOCO_DEFAULT_REGION` the first time it finds that the configured region does not apply.

## Hostnames

Services get names under an app domain, such as `storefront.onloco.build` under `onloco.build`. Each worker's Gateway listens on `*.<app domain>` for every app domain in the worker chart's `global.domain.apps`, and each listener has its own Certificate for that one wildcard. Hostnames carry no region code: a service answers at the same name in every region it runs in. Point each app domain's wildcard, such as `*.onloco.build`, at the gateway of the region that serves the shared name. With [DNS records](installation.md#dns-records) on, the control plane points it at the first worker that serves the app domain, in the order deploys pick a region's worker.
