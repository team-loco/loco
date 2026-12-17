# bucket-otel

A small FastAPI service that stores files in a Loco bucket and sends traces, metrics and logs to Loco with OpenTelemetry. Use it to check buckets and telemetry end to end.

## What it shows

- A bucket named `files` with a 100Mi size limit (`maxSize`) and one expiry rule: objects under `tmp/` are deleted after 1 day.
- S3 access with `boto3` and virtual-hosted addressing. `S3_ENDPOINT` is the region's S3 address and names no bucket; `boto3` adds the bucket name (`S3_BUCKET`) to the host of each request. The client signs for `S3_REGION` with the keys Loco puts in the service's environment (`S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY`).
- A refused write answers `507` with a message that the bucket is full. A bucket at or over its limit refuses writes with S3's `AccessDenied`; the app reports that for write calls only.
- Traces: every request is a span, and every S3 call is a child span (`S3.PutObject`, `S3.GetObject`, ...).
- Metrics: `bucket_otel.uploads` (counter, by folder), `bucket_otel.upload.size` (histogram, bytes) and the HTTP server metrics of the FastAPI instrumentation.
- Logs: Python `logging` records, exported over OTLP and linked to the active trace. The app's own records go only there, not to stdout, so each appears once in Loco; uvicorn's startup and access lines still go to stdout.
- No endpoint is configured in code. The SDK and exporters read the `OTEL_*` variables Loco injects (see [Runtime environment](../../docs/content/operations/applications.md#runtime-environment)).

## Endpoints

| Request | What it does |
|---|---|
| `POST /files` (multipart `file`, optional `tmp=true`) | Uploads a file. `tmp=true` stores it under `tmp/`. |
| `GET /files?folder=tmp/&limit=20&token=...` | Lists one folder, one page at a time. Pass `next_token` back as `token`. |
| `GET /files/{key}` | Downloads a file. |
| `DELETE /files/{key}` | Deletes a file. |
| `GET /link/{key}?expires=300` | Returns a presigned download link that works without credentials until it expires. |
| `POST /load?count=50&size=4096` | Puts, gets and deletes `count` objects (at most 100), so the bucket's Usage charts have data. |
| `GET /health` | Health check. |

## Deploy

The target region must run buckets. `loco.yaml` names the service `bucket-otel.onloco.app`, under the app domain of Loco's hosted install; on an install with another app domain, such as staging's `staging.onloco.app`, set `domains` to `bucket-otel.<that app domain>` first. From this folder:

```sh
loco deploy
```

Then try it, with `H` set to the domain in `loco.yaml`:

```sh
H=https://bucket-otel.onloco.app
echo hello > hello.txt
curl -F file=@hello.txt $H/files
curl -F file=@hello.txt -F tmp=true $H/files
curl "$H/files"
curl -X POST "$H/load?count=100"
```

Look at the bucket from the CLI:

```sh
loco resource status files          # region, address, max size, expiry
loco resource outputs files         # S3_ENDPOINT, S3_REGION, S3_BUCKET, S3_ACCESS_KEY_ID
loco resource logs files            # the requests the bucket answered
loco resource events files          # resource.degraded and resource.recovered
loco resource logs bucket-otel      # the app's own log lines
```

`loco resource outputs` hides the secret key; `--reveal` prints it and needs write access to the bucket.

## What to look at in the console

- Bucket page, Objects: `hello.txt` in the root and a `tmp/` folder.
- Bucket page, Usage: request counts jump after `/load`. Object count and stored size follow within a few minutes.
- The `bucket-otel` service, Traces: open a `POST /files` trace and see the `S3.PutObject` and `S3.HeadObject` child spans.
- The service's Metrics view shows CPU, memory and request metrics. `bucket_otel.uploads` and `bucket_otel.upload.size` reach Loco's telemetry store with the other metrics but have no chart in the console.
- The `bucket-otel` service, Logs: `uploaded ...` and `load finished ...` lines.

## Check the size limit

The bucket stores at most 100Mi. Loco checks sizes every 5 minutes and then pauses writes on a bucket at or over its limit, so fill it and wait:

```sh
head -c 30000000 /dev/zero > big.bin
for i in 1 2 3 4; do curl -F "file=@big.bin;filename=big$i.bin" -F tmp=true $H/files; done
```

After the next check, `loco resource events files` shows `resource.degraded` ("Writes are paused because the bucket is over its size limit."), the bucket page shows that it is full, and uploads and `/load` answer `507`. Reads, listing and deletes keep working. Delete the files (`for i in 1 2 3 4; do curl -X DELETE $H/files/tmp/big$i.bin; done`) and writes resume at the next check with `resource.recovered`.

## Check signed links and expiry

Signed links:

```sh
URL=$(curl -s $H/link/hello.txt | jq -r .url)
curl "$URL"                      # returns the file with no credentials
curl "${URL%%\?*}"               # the same URL without its signature: 403
SHORT=$(curl -s "$H/link/hello.txt?expires=1" | jq -r .url); sleep 3; curl "$SHORT"   # past its expiry: 403
```

The signature must not appear in the request logs or traces of the bucket.

Expiry: objects under `tmp/` are deleted after 1 day, so list `tmp/` again the next day and the file is gone while `hello.txt` stays. The deletion runs on the storage scanner's cycle, so it can lag the 1-day mark.

## Run locally

```sh
pip install -r requirements.txt
S3_ENDPOINT=... S3_REGION=... S3_BUCKET=... S3_ACCESS_KEY_ID=... S3_SECRET_ACCESS_KEY=... \
OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf \
OTEL_SERVICE_NAME=bucket-otel opentelemetry-instrument uvicorn main:app
```
