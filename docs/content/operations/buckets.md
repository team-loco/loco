---
title: "Buckets"
---

A bucket is S3-compatible object storage in one region: a place for files, called objects, that services, jobs and any S3 client read and write over HTTPS. Each bucket runs as its own storage server on its region's cluster, with its own volume, so one bucket's load or failure does not reach another.

Declare a bucket in [loco.yaml](../deployment/loco-yaml.md#buckets) and apply the file:

```yaml
buckets:
  uploads:
    region: us-ca-1
    expire:
      - folder: tmp/
        days: 7
```

```sh
loco infra apply --env production
```

## Connect to a bucket

A bucket provides five outputs. A service or job reads them as `${{ uploads.KEY }}` references in its `env`, and an S3 client connects with them:

| Output | Value |
|---|---|
| `S3_ENDPOINT` | `https://` and the bucket's host, such as `https://uploads-1a2b3c4d.apps.example.com` |
| `S3_REGION` | the bucket's region, such as `us-ca-1` |
| `S3_BUCKET` | the S3 bucket name: the bucket's slug, with `-s3` added to a slug shorter than 3 characters |
| `S3_ACCESS_KEY_ID` | the access key |
| `S3_SECRET_ACCESS_KEY` | the secret key, which reaches the container as a secret and never appears in a plan, a deployment record or `ListResourceOutputs` |

The endpoint takes path-style requests, `https://<host>/<bucket>/<key>`, so set the client's path-style option, such as `forcePathStyle: true` in the AWS SDK for JavaScript or `addressing_style: path` in boto3. Every request needs the keys: a signed S3 request, or a presigned URL made with the keys. There is no public read. The keys reach this one bucket and nothing else: they can list, read, write and delete its objects, and cannot change its settings or reach another bucket.

Print a bucket's outputs in an environment as `KEY=value` lines. The secret key stays empty unless `--reveal` asks for it; revealing needs write access to the bucket and is recorded in the [audit log](audit-log.md):

```sh
loco resource outputs uploads --env staging
loco resource outputs uploads --env staging --reveal > .env
```

## Rotate keys

```sh
loco resource rotate-keys uploads --env production
```

Rotating makes a new pair of keys for the bucket in one environment. The old pair keeps working for 24 hours and then stops; rotating again inside that day stops the old pair at once. Services and jobs that refer to the keys get the new pair on their next deploy, so deploy them within the day.

## Status and logs

`loco resource status uploads` shows, for each environment, whether the bucket is ready, its region, its endpoint and its expiry rules. `loco resource logs uploads` prints the storage server's logs. `scale`, `restart`, `cancel` and the job commands refuse a bucket: Loco runs it and sizes it.

A bucket's usage numbers, its stored size and object count, come from a background scan of the bucket, so they lag behind writes by a few minutes.

## Delete a bucket

Deleting a bucket deletes every object in it, and they cannot be recovered. Removing a bucket from loco.yaml plans a delete, which `loco infra apply` and `loco deploy` carry out only with `--confirm-destructive`. `loco resource destroy uploads` deletes the bucket in every environment after a confirmation that names the data loss.

## Limits

- **One disk, no backups.** A bucket stores its objects on one volume in its region, with no copy elsewhere and no backup. Losing the volume loses the objects. Keep a copy of anything you cannot recreate.
- **The region is fixed.** A bucket stays in the region it was created in. A plan that changes `region` is an error; to move objects, create a bucket under a new name in the new region and copy them.
- **Expiry runs in the background.** Expiry rules delete objects in a periodic background pass, so an expired object can stay readable for a while after its expiry time.
- **The volume size is the installation's.** A new bucket gets the volume size the operator sets with [`LOCO_BUCKET_VOLUME_SIZE`](../reference/api-environment.md#buckets), 10Gi by default, and keeps that size.
