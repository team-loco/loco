---
title: "Buckets"
---

A bucket is S3-compatible object storage in one region: a place for files, called objects, that services, jobs and any S3 client read and write over HTTPS. Every bucket in a region lives in that region's shared object store, with its own name and its own keys. A bucket has no size limit of its own; its organization's [bucket storage limit](#organization-bucket-storage) caps all of its buckets together.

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

Or create one without a file. The region cannot be changed later; `loco region list` shows the regions:

```sh
loco bucket create uploads --region us-ca-1 --env production
```

`loco bucket create` refuses a name the workspace already uses in any environment. To add a bucket to another environment, declare it in `loco.yaml` and apply the file there; `--confirm-import` lets the file take over a bucket made without one. The bucket gets its own objects and keys in each environment:

```sh
loco infra apply --env staging --confirm-import
```

## Work with objects

`loco bucket` lists, uploads, downloads, links and deletes the objects of a bucket in one environment:

```sh
loco bucket upload uploads cat.png photos/2026/
loco bucket list uploads photos/2026
loco bucket download uploads photos/2026/cat.png
loco bucket link uploads photos/2026/cat.png
loco bucket delete uploads photos/2026/cat.png
```

- `upload` stores one file under its own name, under the object name given after it, or in a folder when that name ends in `/`. It replaces an object with the same name without asking, once the whole file has arrived. An upload that fails, is canceled or whose file changes meanwhile stores nothing. If the answer to its last step is lost, the object may have been stored: the error says so and names the command that lists its folder, where the object's time shows whether it is new. A file can hold up to 5 TiB, and its upload has a day to finish: the store deletes unfinished uploads after that.
- `list` shows the subfolders and objects of one folder, each object with its size and the time it was written. A folder with more than 50 entries comes in groups of 50, each listing its subfolders before its objects. It stops after 100 entries unless `--limit` asks for more.
- `download` saves the object in the current directory under the last part of its name, or at the path given after it. `-` writes it to standard output. The file appears once the whole object has arrived; a download that fails or is canceled leaves no partial file and keeps the file that was there. A file it replaces keeps its permissions, and a symbolic link keeps pointing to the file, which is replaced.
- `link` prints a URL that downloads the object without keys until the time it names. Anyone with the link can use it. `--lifetime` sets [how long it works](#share-an-object).
- `delete` asks first; `--yes` skips the question. A deleted object cannot be recovered.

Listing, downloading and linking need read access to the bucket, and uploading and deleting need write access. Uploads and downloads go straight to and from the region's object store, and the CLI never receives the bucket's keys for them. The dashboard's bucket page browses, links and deletes objects too.

## Connect to a bucket

A bucket provides six outputs. A service or job reads them as `${{ uploads.KEY }}` references in its `env`, and an S3 client connects with them:

| Output | Value |
|---|---|
| `S3_ENDPOINT` | the region's S3 endpoint, such as `https://s3.us-ca-1.apps.example.com`, or `https://s3-us-ca-1.example.com` where the operator chose its hostname |
| `S3_REGION` | the bucket's region, such as `us-ca-1`, which requests are signed for |
| `S3_BUCKET` | the bucket's S3 name: its slug and a random suffix, such as `uploads-3fa1b2c4` |
| `S3_FORCE_PATH_STYLE` | `true` when a client must send the bucket's name in the path instead of the host, else `false` |
| `S3_ACCESS_KEY_ID` | the access key |
| `S3_SECRET_ACCESS_KEY` | the secret key, which reaches the container as a secret and never appears in a plan, a deployment record or `ListResourceOutputs` |

Loco picks the S3 name when it creates the bucket, and the name never changes. Read it from `S3_BUCKET` instead of writing the slug into code.

Give any S3 client `S3_ENDPOINT`, `S3_REGION` and the keys, turn on its path-style setting when `S3_FORCE_PATH_STYLE` is `true`, and name the bucket in each request; every other setting can stay at its default. With boto3:

```python
import os

import boto3

s3 = boto3.client(
    "s3",
    endpoint_url=os.environ["S3_ENDPOINT"],
    region_name=os.environ["S3_REGION"],
    aws_access_key_id=os.environ["S3_ACCESS_KEY_ID"],
    aws_secret_access_key=os.environ["S3_SECRET_ACCESS_KEY"],
)
s3.put_object(Bucket=os.environ["S3_BUCKET"], Key="tmp/report.csv", Body=b"id,total\n")
```

With the AWS CLI:

```sh
AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=... \
  aws s3 ls "s3://$S3_BUCKET/" --endpoint-url "$S3_ENDPOINT" --region "$S3_REGION"
```

With the AWS SDK for JavaScript v3:

```js
import { PutObjectCommand, S3Client } from "@aws-sdk/client-s3";

const s3 = new S3Client({
  endpoint: process.env.S3_ENDPOINT,
  region: process.env.S3_REGION,
  forcePathStyle: process.env.S3_FORCE_PATH_STYLE === "true",
  credentials: {
    accessKeyId: process.env.S3_ACCESS_KEY_ID,
    secretAccessKey: process.env.S3_SECRET_ACCESS_KEY,
  },
});
await s3.send(new PutObjectCommand({ Bucket: process.env.S3_BUCKET, Key: "tmp/report.csv", Body: "id,total\n" }));
```

While `S3_FORCE_PATH_STYLE` is `false`, a bucket answers at two addresses, both over HTTPS only, and a client can use either:

| Addressing | Address |
|---|---|
| Path-style | `https://s3.<region>.<apps domain>/<S3_BUCKET>/<key>`, such as `https://s3.us-ca-1.apps.example.com/uploads-3fa1b2c4/tmp/report.csv` |
| Virtual-hosted | `https://<S3_BUCKET>.s3.<region>.<apps domain>/<key>`, such as `https://uploads-3fa1b2c4.s3.us-ca-1.apps.example.com/tmp/report.csv` |

With `S3_ENDPOINT` set, boto3 and the AWS CLI use path-style addressing by default and the JavaScript SDK virtual-hosted. A presigned URL carries the address its client uses.

`S3_FORCE_PATH_STYLE` is `true` when the operator serves the region's buckets at [one hostname](../reference/installation.md#one-hostname-for-buckets), such as `s3-us-ca-1.example.com`. A bucket then answers only at `https://<hostname>/<S3_BUCKET>/<key>`. SDKs that pick virtual-hosted addressing on their own, such as those for JavaScript, Go and Java, need their path-style setting; boto3 and the AWS CLI need nothing.

Every request needs the keys: a signed S3 request, or a presigned URL made with the keys. There is no public read. The keys reach this one bucket and nothing else: they can list, read, write and delete its objects and read its location, and cannot change its settings or reach another bucket. Listing buckets returns this bucket only.

Print a bucket's outputs in an environment as `KEY=value` lines; read access to the bucket is enough. The secret key stays empty unless `--reveal` asks for it; revealing needs write access to the bucket and is recorded in the [audit log](audit-log.md):

```sh
loco resource outputs uploads --env staging
loco resource outputs uploads --env staging --reveal > .env
```

## Share an object

Open an object in the console, pick how long the link works, such as 1 hour, 1 day or 7 days, and choose **Copy link**. Anyone with the link can read that object without keys or a Loco account until the link expires. Read access to the bucket is enough to make one.

With the CLI, `loco bucket link` prints the link and the time it expires. `--lifetime` takes a duration in hours, minutes or seconds, from 1 minute to 7 days (`168h`):

```sh
loco bucket link uploads photos/2026/cat.png --lifetime 24h
```

Through the API, `GetBucketObjectURL` takes a `lifetime` from 1 minute to 7 days, the longest a signed S3 URL can last, and returns the link with its `expires_at`. Without a `lifetime` the link works for 1 hour, unless the operator sets [`LOCO_BUCKET_LINK_TTL`](../reference/api-environment.md#buckets).

Each link Loco makes is recorded in the [audit log](audit-log.md) as `bucket_object.link_created`: who asked for it, the object's key and when the link expires, never the link itself. **Download** in the console and `loco bucket download` fetch the object through a link, so they are recorded too.

The bucket's current keys sign the link. A link stops before its expiry when:

- **The bucket's keys are rotated.** The link stops with the keys that signed it, 24 hours after [the rotation](#rotate-keys), or at once with `--revoke-old`. This is the way to stop a link early while keeping the object, and it stops every link to the bucket's objects.
- **The object is deleted**, by a person, a client or an expiry rule. A new object under the same key is readable through the link.
- **The bucket is deleted**, with its objects and keys.

## Use a bucket from the browser

A browser lets a web page send requests to a bucket and read the answers only when the bucket names the page's website. These are the bucket's CORS (cross-origin resource sharing) rules. A new bucket has none, so browsers block every website. Add a CORS rule with the website's origin under **Browser access** in the bucket's settings, or in loco.yaml:

```yaml
buckets:
  uploads:
    region: us-ca-1
    cors:
      - origins: [https://app.example.com]
```

An origin is a scheme, a host and an optional port, as the browser's address bar shows them without the path. One `*` can stand for part of the host or for the port, such as `https://*.example.com` or `http://localhost:*`, and an origin of `*` alone allows every website. The other settings of a rule have defaults, which suit uploads and downloads; [loco.yaml](../deployment/loco-yaml.md#buckets) lists them.

A rule gives a page no access of its own: each request still needs the bucket's keys or a signed link, which S3 tools call a presigned URL. Keep the keys on the server, make the link there, and let the page upload to it. With the client from [Connect to a bucket](#connect-to-a-bucket), the server makes an upload link that works for 10 minutes:

```js
import { PutObjectCommand } from "@aws-sdk/client-s3";
import { getSignedUrl } from "@aws-sdk/s3-request-presigner";

const command = new PutObjectCommand({ Bucket: process.env.S3_BUCKET, Key: "photos/cat.jpg" });
const url = await getSignedUrl(s3, command, { expiresIn: 600 });
```

The page sends the file to that link:

```js
const response = await fetch(url, { method: "PUT", body: file });
if (!response.ok) throw new Error(`Upload failed: ${response.status}`);
```

A saved change reaches the bucket within seconds. A browser can keep using the earlier rules until their `maxAgeSeconds` passes, one hour by default.

## Organization bucket storage

Every bucket of an organization, in all its workspaces, environments and regions, counts toward one limit on what they store together: 1 TiB, unless the operator sets [`LOCO_LIMIT_BUCKET_STORAGE_GIB`](../reference/api-environment.md#count-limits) or a system admin overrides it for the organization (`bucket_storage_gib`; see [count limits](access.md#count-limits)). Every 5 minutes the API reads each bucket's latest size from the object store's telemetry and adds up each organization's buckets. Once an organization stores its limit or more, Loco pauses uploads into every one of its buckets: each write, copy and multipart upload fails with HTTP 403 and the S3 error code `AccessDenied`. Reads, lists and deletes keep working. Writes resume within minutes once deletes in any of its buckets, or a higher limit, bring the organization back under.

A paused bucket stays healthy and records no event: the organization crossed its limit, not the bucket. `OrgService.GetOrgLimits` reports `bucket_writes_paused` while the organization is paused, each bucket's page in the dashboard says that uploads are paused and how to resume them, and **Settings > Limits** shows the organization's bucket storage over its limit.

A bucket a cluster serves (one whose placement applied at least once, even if a later change failed) whose size has not reached telemetry in the last 15 minutes, such as one on a cluster whose collector stopped, still lets the others pause the organization, and the organization resumes only once every such bucket's size is known again. After an hour without it, the count takes that bucket's last size from the past day of telemetry instead, and `OrgService.GetOrgLimits` reports `uncounted_buckets` and `uncounted_since` meanwhile. A bucket with no size in that day keeps its organization paused until it reports one. A bucket no cluster serves counts only while it reports a size. When the API cannot read telemetry at all, no bucket's writes change. **Settings > Limits** in the dashboard shows what the organization's buckets store against its limit and how many buckets the latest count missed.

An organization's buckets can keep writing for a while after they cross its limit: up to one 5-minute check, plus the age of the size the check read, plus the time the pause takes to reach each cluster. Each store exports its buckets' sizes every 5 minutes, and a size is as old as the store's last scan, which takes about a minute on a small store and about 10 minutes at 10,000 buckets.

Between two checks, writes run at full speed and nothing counts them against the limit, so a bucket can pass its limit by what it writes in that time. The store also counts a write a minute or more after it lands, and later on a store with many objects.

## Rotate keys

```sh
loco bucket rotate-keys uploads --env production
loco bucket rotate-keys uploads --env production --revoke-old
```

Rotating makes a new pair of keys for the bucket in one environment. The old pair keeps working for 24 hours and then stops. Services and jobs that refer to the keys get the new pair on their next deploy; deploy them within the day. Scaling one, changing a service's regions or changing a job's settings also moves it to the new pair, in the regions that change redeploys. Moving to the new pair needs write access to the bucket, as a deploy does.

For keys that leaked, use `--revoke-old`, or **Revoke the old keys now** in the console's Rotate keys dialog. The current keys and any earlier ones stop working immediately. Services and jobs that use this bucket fail until you redeploy them. [Links to its objects](#share-an-object) stop working with the keys that signed them.

A bucket keeps one replaced pair. While the pair the last rotation replaced still works, a rotation without `--revoke-old` is refused with `FailedPrecondition` and the time that pair stops; the console's dialog requires **Revoke the old keys now**. `ListResourceOutputs` returns that time in `previous_keys_expire_at`. Through the API, `RotateBucketKeys` takes `revoke_previous`.

## Status and logs

`loco resource status uploads` shows, for each environment, whether the bucket is ready, its region, its address, its expiry rules and the origins its CORS rules allow. `loco resource logs uploads` prints the requests the bucket answered. `scale`, `restart`, `cancel` and the job commands refuse a bucket: Loco runs it and has no replicas to act on.

A bucket's usage numbers, its stored size and object count, lag behind writes by up to 5 minutes, the store's export interval, plus one scan of the store.

## Delete a bucket

Deleting a bucket deletes every object in it, and they cannot be recovered. Removing a bucket from loco.yaml plans a delete, which `loco infra apply` and `loco deploy` carry out only with `--confirm-destructive`. `loco resource destroy uploads` deletes the bucket in every environment after a confirmation that names the data loss. Both fail while the variables of another resource refer to the bucket, and name that resource.

## Limits

- **The region is fixed.** A bucket stays in the region it was created in. A plan that changes `region` is an error; to move objects, create a bucket under a new name in the new region and copy them.
- **No backups.** The region's store keeps each object on several disks of that region, with no copy in another region and no backup. Keep a copy of anything you cannot recreate.
- **Expiry runs in the background.** An expired object can stay readable for a while after its expiry time. A rule change that deletes objects sooner needs `--confirm-destructive`, and the plan names the folder and its new age.
- **Suspension stops uploads.** While the organization is [suspended](access.md#suspend-an-organization), its buckets keep their objects and serve reads, lists and deletes, and expiry rules wait.
- **Unfinished uploads are deleted.** A multipart upload that is not completed within 1 day is deleted with its parts. Until then its parts do not count toward the bucket's size.
- **Some keys need path-style addressing.** At the bucket's own address, an object whose key starts with `rustfs/admin`, `minio/admin`, `rustfs/rpc`, `node_service.NodeService`, `rustfs/console`, `profile`, `iceberg/v1` or `_iceberg/v1`, followed by `/` or nothing, cannot be read or written. Neither can objects with the keys `health`, `favicon.ico` or the Apple touch icons. Path-style requests reach all of them.
