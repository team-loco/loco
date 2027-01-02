---
title: "Volumes"
---

A volume is a disk in one region that one service or job keeps files on. The files outlive deploys, restarts and crashes, so a volume is where a database such as PostgreSQL, Redis or MongoDB stores its data. To share files between services, or to serve them over HTTPS, use a [bucket](buckets.md).

Define a volume on its service in [loco.yaml](../deployment/loco-yaml.md#volumes), and apply the file:

```yaml
services:
  postgres:
    image: postgres:18
    port: 5432
    volume:
      name: pgdata
      size: 10Gi
      path: /var/lib/postgresql
      user: 999
    env:
      POSTGRES_PASSWORD: "${{ secrets.POSTGRES_PASSWORD }}"
    regions:
      us-ca-1: { cpu: 500m, memory: 1Gi, replicas: { min: 1, max: 1 } }
```

```sh
loco infra apply --env production
```

The volume is deleted when the service leaves the file. To keep it then, declare it [under `volumes:`](../deployment/loco-yaml.md#volumes) instead. Without `name`, the volume is called `postgres-volume`, after its service.

`path` is the folder where the container sees the volume's files. `user` is the numeric user and group the container runs as, which also own the files; without it the container runs as the image's user.

Or set up a volume without a file. In the dashboard, open the settings of a service or job, choose **Add volume** under **Volume**, and save: this creates a new volume or attaches a free one. The page of a free volume also has **Attach to a resource**, and the service map takes a volume dragged onto a service. The CLI creates a volume on its own:

```sh
loco volume create pgdata --region us-ca-1 --size 10Gi --env production
```

## Run a database

The API sets up PostgreSQL 18, Redis 8 or MongoDB 8 in one call, `DatabaseService.CreateDatabase`, which takes a name, an environment, a region and a disk size. For the name `orders-db` it creates:

- the service `orders-db`, with one replica and no public address
- the volume `orders-db-volume`
- the [secret](variables.md) `ORDERS_DB_PASSWORD` with a generated password

If one of the three names is taken, or the region has no room, it creates nothing. Services of the same environment in the same region connect with `${{ orders-db.DATABASE_URL }}`, or `REDIS_URL` or `MONGO_URL` for the other two. Deleting the service keeps the volume and the secret, because the files still need that password.

In the dashboard, choose **New resource**, then **New database** or **New cache**, and enter a name. A database starts on PostgreSQL and a cache on Redis. In the draft you can pick another engine, the region and the disk size, then create it. Afterwards, **Connect** on the service's page shows the reference to set as a variable of another service or job.

- **Names.** A database's name can have at most 56 characters, because its volume is called `<name>-volume`. The environments of a workspace share their names. After `orders-db` exists in production, creating `orders-db` in staging is refused, so give the staging database another name or [add the existing one](#environments-and-previews) to staging. An added database starts empty and has the password of the environment it comes from. To give it its own, set the secret, such as `ORDERS_DB_PASSWORD`, in staging before you add it.
- **Updates.** A database keeps the exact image it was created with. To update it, save the image of the same major version, such as `postgres:18`, in the service's settings and deploy the service. Another major version cannot read the files: move the data with a dump.
- **Memory.** Redis refuses writes once its data takes 192 MB of its 256 MiB. When you raise the memory of its service, raise `--maxmemory` in its `args` to about three quarters of the new memory. MongoDB sizes its cache by the memory of its service.
- **Backups.** Loco [backs up](#backups) a database's volume once a day in a region with backup storage. Dump the data yourself in any other region, or when losing up to a day of changes is too much.

Each node pulls these images from Docker Hub, which limits how many images an address may pull. An operator can have the nodes pull through a registry mirror, which is a setting of the cluster's container runtime and not of Loco.

To set a database up yourself, start from its image. Each image keeps its data in its own folder and runs as its own user. These settings work with the official images:

| Image | `path` | `user` | Also set |
|---|---|---|---|
| `postgres:18` and newer | `/var/lib/postgresql` | `999` | |
| `postgres:17` and older | `/var/lib/postgresql/data` | `999` | `PGDATA: /var/lib/postgresql/data/pgdata` in `env` |
| `redis:8` | `/data` | `999` | The `args` below: Redis writes every change to the volume and asks for a password |
| `mongo:8` | `/data/db` | `999` | |

The Alpine variants, such as `postgres:18-alpine`, can use other user numbers. Print the number of an image with `docker run --rm --entrypoint id <image> postgres`, or with `redis` in place of `postgres`.

Redis:

```yaml
services:
  cache:
    image: redis:8
    port: 6379
    args: [redis-server, --appendonly, "yes", --requirepass, $(REDIS_PASSWORD)]
    volume: { size: 1Gi, path: /data, user: 999 }
    env:
      REDIS_PASSWORD: "${{ secrets.REDIS_PASSWORD }}"
    regions:
      us-ca-1: { cpu: 100m, memory: 256Mi, replicas: { min: 1, max: 1 } }
```

MongoDB:

```yaml
services:
  mongo:
    image: mongo:8
    port: 27017
    volume: { size: 10Gi, path: /data/db, user: 999 }
    env:
      MONGO_INITDB_ROOT_USERNAME: root
      MONGO_INITDB_ROOT_PASSWORD: "${{ secrets.MONGO_PASSWORD }}"
    regions:
      us-ca-1: { cpu: 500m, memory: 1Gi, replicas: { min: 1, max: 1 } }
```

Leave out `domains`, so the database gets no public address. A service of the same environment in the same region connects to it by name:

```yaml
    env:
      DATABASE_URL: "postgres://postgres:${{ secrets.POSTGRES_PASSWORD }}@postgres:5432/postgres"
```

The passwords above are [secrets](variables.md); store them with `loco secret set` before the first deploy. PostgreSQL and MongoDB read the password only when they start on an empty volume, so changing the secret later does not change the password inside the database. Redis reads it at every start.

## What a volume changes for its service or job

- **One user.** A volume belongs to one service or job at a time, and a service or job has at most one volume. Attaching needs write access to both.
- **One replica in one region.** A service with a volume runs exactly one replica, without autoscaling, in the volume's region. A plan, deploy or scale that asks for more is refused.
- **A short outage on each deploy.** Loco stops the running version before it starts the new one, because two versions writing the same files would damage them. The service is down in between, and the plan warns about it. `loco deploy` also warns when it only builds new code. If the new version fails to start, the service stays down until a working version is deployed.
- **Time to stop.** The old version gets [120 seconds](applications.md) to write its data out.
- **Rollbacks leave the files alone.** A rollback brings back the image and settings of an earlier version, and the files stay as they are. Loco refuses a rollback to a version that ran without the volume, or with another one.

An image can declare folders with `VOLUME` in its Dockerfile, and each of those gets a disk that is deleted with its replica. Loco refuses a `path` that contains such a folder, because the files in it would be lost, and names the folder to mount instead. Loco accepts a `path` beside or below such a folder. A plan that changes the image or the volume then warns that the files outside the volume are deleted with the replica. For a service or job built from source, the plan goes by the folders of its current build, and gives no such warning before the first one.

To give a volume to another service, detach it first and deploy; the volume is free once the version that used it has stopped. To move it with `loco.yaml`, apply the file without the mount, then apply it with the mount on the other service. When the file replaces the service, renaming it for example, one apply deletes the old service and attaches its volume to the new one. Other environments keep their services and volumes until the file is applied there.

## Make a volume larger

Change `size` in `loco.yaml` and apply the file, or use the CLI or the volume's page in the dashboard:

```sh
loco volume resize pgdata --size 20Gi
```

The service keeps running while the disk grows. A volume cannot get smaller than its disk. A volume grows on the server that holds it. When that server has no room, the volume keeps its size and its files, its page says so, and Loco tries again every minute. To stop that, set the old size again. A volume that no service has used yet has no disk and takes any size.

For a volume that `loco.yaml` manages, change the file too: otherwise the next plan goes back to the size in the file, or is an error when the disk is larger.

The size of every volume of an organization together counts toward its [volume storage limit](access.md#count-limits). A deleted volume counts until its files are gone. The organization also has a limit for the size of one volume. `loco org limits` shows both, as `volume_storage_gib` and `max_volume_size_gib`. `loco infra apply` checks them and changes nothing when the file goes past one; `loco infra plan` does not check them.

## Status and used space

```sh
loco volume list
loco resource status pgdata
```

Both show the volume's state, region, size, used space and the service or job it is attached to. The used space comes from the cluster's measurements while the volume is in use, so it is `unknown` until the first one and keeps its last value while nothing runs with the volume. It reads `unavailable`, with a warning that says why, while Loco cannot read its measurements.

## Delete and restore a volume

```sh
loco volume delete pgdata
loco volume restore pgdata
```

Loco refuses to delete a volume that a service or job uses. It keeps the files of a deleted volume for 48 hours, and restoring the volume brings them back; attach it again to use it. After 48 hours the files are deleted and cannot be recovered. To delete them sooner, run `loco volume delete pgdata --now` on the deleted volume.

Removing a volume from `loco.yaml` plans the same delete, which `loco infra apply` and `loco deploy` carry out only with `--confirm-destructive`. Remove the mount from its service in the same change. A volume that its service defines is deleted with the service or its `volume`. The running version keeps the volume until the version without it starts, and Loco deletes the files only after that, even when it takes longer than 48 hours because a build fails. Declaring the volume again within the 48 hours is an error until you restore it.

An environment, workspace or organization that holds a volume cannot be deleted, and the error names each one. That includes deleted volumes that can still be restored: delete each with `--now` first.

## Backups

In a region whose operator has [set up backup storage](../reference/installation.md#volumes), Loco backs up a volume once a day after it gets its first files, from a service, a job or a restored backup, and keeps one backup for each of the last 7 days. The service keeps running. A backup holds the files as they were at one moment, so a database starts from it the way it starts after a power cut. Up to a day of changes is newer than the last daily backup; use the database's own tools when that is too much to lose. A region without backup storage makes no backups.

Back up a volume yourself before a risky change, such as a database upgrade:

```sh
loco volume backup pgdata --env production
```

The region makes this manual backup as soon as it has room for it; restores and due daily backups go first. While a manual backup waits or is being made, asking again changes nothing. A manual backup that the region cannot start within 24 hours fails, for example while daily backups take all its places, and you can ask again. A request that the region never answers ends after 3 days. Loco keeps the last 7 manual backups of a volume apart from its daily ones, so neither kind pushes the other out. A manual backup that fails is not tried again, and the daily backups go on as before. Loco refuses a manual backup while the region is offline or the volume is being deleted, and for a volume that has no files yet.

A restore never changes the old volume. It makes a new volume with the files of the chosen backup, in the same environment and region and at least as large as the old one. The new volume is ready once every file is there, and a service attached to it starts then. Look at the files, then attach the new volume to your service in place of the old one.

List the backups of a volume, then create the new volume from one of them:

```sh
loco volume backups pgdata --env production
loco volume create pgdata-restored --from-backup pgdata/3f9a1c2b7d40 --env production
```

The new volume needs a name of its own. It has the size of the old one; `--size` makes it larger. `loco resource status pgdata-restored` shows when it is ready. Once it exists, declare it in `loco.yaml` like any other volume. In the dashboard, the volume's page lists the backups, **Back up now** makes a manual one, and **Fork a volume from this backup** creates the new volume. In the API, `TriggerVolumeBackup` makes a manual backup, `ListVolumeBackups` lists the backups, and `CreateResource` takes the chosen one in `restore_from`.

`loco volume backups` shows whether each backup is `daily` or `manual`. It also says when a manual backup waits or a backup is being made, when the region makes no backups, when the last one failed and why, and when the region last reported.

A volume's backups can be restored when its disk or its whole cluster is lost, and while the deleted volume can still be restored. They are deleted together with its files, which Loco keeps until every restore from them has ended.

## Environments and previews

A volume belongs to one environment. Applying the same file to another environment creates a separate, empty volume there, and `environments.<name>.size` gives it another size, or `environments.<name>.volume.size` of the service that defines it. [Adding a service or job](../deployment/environments.md#copy-settings-from-another-environment) to another environment also creates a separate, empty volume there, in the same region and of the same size. If that environment still has the volume from before, the service gets it back with its files. Creating an environment as a copy of another one does this for every service and job that uses a volume, and creates nothing when the volumes do not all fit. Files are never copied.

Each [preview environment](../deployment/previews.md) gets its own empty volume at the declared size. Nothing keeps its files for 48 hours: they are deleted when the preview ends, or when the file no longer declares the volume and no version runs with it.

## Limits

- **The region is fixed.** A volume stays in the region it was created in. `loco region list` shows which regions can hold volumes and which back them up. To move the data, create a volume under a new name in the new region and copy it with the database's own tools, such as `pg_dump` and `pg_restore`.
- **Backups depend on the region.** A region without [backup storage](#backups) makes no backups. Back a database up yourself there, for example with a [job](../deployment/loco-yaml.md#jobs) that runs `pg_dump` and uploads the result to a bucket.
- **The cluster's disk.** The service runs where its volume is. While that cluster takes no deploys, a deploy of the service fails and says so; Loco never starts it in another place with an empty disk.
- **Not every region has volumes.** Creating one in a region whose operator has not [turned volumes on](../reference/installation.md#volumes) is refused.
- **A region can run out of room.** Loco refuses a new or larger volume that the region's disks have no room for, and says how much fits. In a region whose volumes take space only as files are written (OpenEBS LVM 1.8.0 or later with thin volumes), every volume still counts with its full size, and so does one that waits for its first service. A larger size that Loco accepts can still have to wait, when the server that holds the volume has less room than another.
- **Suspension keeps the files.** While the organization is [suspended](access.md#suspend-an-organization), its services stop and its volumes stay.
