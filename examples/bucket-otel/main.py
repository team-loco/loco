import logging
import os
import uuid
from typing import Annotated, NoReturn

import boto3
from botocore.config import Config
from botocore.exceptions import ClientError
from fastapi import FastAPI, File, Form, HTTPException, Query, UploadFile
from fastapi.responses import StreamingResponse
from opentelemetry import metrics, trace
from opentelemetry._logs import set_logger_provider
from opentelemetry.exporter.otlp.proto.http.log_exporter import OTLPLogExporter
from opentelemetry.exporter.otlp.proto.http.metric_exporter import OTLPMetricExporter
from opentelemetry.exporter.otlp.proto.http.trace_exporter import OTLPSpanExporter
from opentelemetry.instrumentation.botocore import BotocoreInstrumentor
from opentelemetry.instrumentation.fastapi import FastAPIInstrumentor
from opentelemetry.instrumentation.logging.handler import LoggingHandler
from opentelemetry.sdk.logs import LoggerProvider
from opentelemetry.sdk.logs.export import BatchLogRecordProcessor
from opentelemetry.sdk.metrics import MeterProvider
from opentelemetry.sdk.metrics.export import PeriodicExportingMetricReader
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import BatchSpanProcessor

# Endpoint, protocol, service name, resource attributes and sampler come from
# the OTEL_* variables Loco injects; the SDK and exporters read them.
resource = Resource.create()

tracer_provider = TracerProvider(resource=resource)
tracer_provider.add_span_processor(BatchSpanProcessor(OTLPSpanExporter()))
trace.set_tracer_provider(tracer_provider)

meter_provider = MeterProvider(
    resource=resource,
    metric_readers=[PeriodicExportingMetricReader(OTLPMetricExporter())],
)
metrics.set_meter_provider(meter_provider)

logger_provider = LoggerProvider(resource=resource)
logger_provider.add_log_record_processor(BatchLogRecordProcessor(OTLPLogExporter()))
set_logger_provider(logger_provider)

logging.basicConfig(level=logging.INFO)
logging.getLogger().addHandler(LoggingHandler(logger_provider=logger_provider))
log = logging.getLogger("bucket-otel")

meter = metrics.get_meter("bucket-otel")
uploads = meter.create_counter(
    "bucket_otel.uploads", unit="{upload}", description="Files uploaded"
)
upload_size = meter.create_histogram(
    "bucket_otel.upload.size", unit="By", description="Size of uploaded files"
)

BucketName = os.environ["S3_BUCKET"]
s3 = boto3.client(
    "s3",
    endpoint_url=os.environ["S3_ENDPOINT"],
    region_name=os.environ["S3_REGION"],
    aws_access_key_id=os.environ["S3_ACCESS_KEY_ID"],
    aws_secret_access_key=os.environ["S3_SECRET_ACCESS_KEY"],
    config=Config(signature_version="s3v4", s3={"addressing_style": "path"}),
)
BotocoreInstrumentor().instrument()

app = FastAPI()
FastAPIInstrumentor.instrument_app(app, excluded_urls="healthz")


@app.get("/healthz")
def healthz():
    return {"status": "ok"}


@app.post("/files")
def upload(file: Annotated[UploadFile, File()], tmp: Annotated[bool, Form()] = False):
    """Uploads a file. With tmp=true it lands under tmp/, where the bucket's expiry rule applies."""
    key = ("tmp/" if tmp else "") + (file.filename or uuid.uuid4().hex)
    s3.put_object(Bucket=BucketName, Key=key, Body=file.file)
    size = s3.head_object(Bucket=BucketName, Key=key)["ContentLength"]
    uploads.add(1, {"folder": "tmp" if tmp else "root"})
    upload_size.record(size)
    log.info("uploaded %s (%d bytes)", key, size)
    return {"key": key, "size": size}


@app.get("/files")
def list_files(
    folder: str = Query("", description="Folder prefix such as tmp/"),
    token: str | None = Query(None, description="next_token from the previous page"),
    limit: int = Query(20, ge=1, le=1000),
):
    """Lists one folder, one page at a time."""
    args = {"Bucket": BucketName, "Prefix": folder, "Delimiter": "/", "MaxKeys": limit}
    if token:
        args["ContinuationToken"] = token
    page = s3.list_objects_v2(**args)
    return {
        "folders": [p["Prefix"] for p in page.get("CommonPrefixes", [])],
        "files": [
            {
                "key": o["Key"],
                "size": o["Size"],
                "modified": o["LastModified"].isoformat(),
            }
            for o in page.get("Contents", [])
        ],
        "next_token": page.get("NextContinuationToken"),
    }


def _raise_missing(e: ClientError, key: str) -> NoReturn:
    if e.response["Error"]["Code"] in ("404", "NoSuchKey", "NotFound"):
        raise HTTPException(404, f"{key} not found") from e
    raise e


@app.get("/files/{key:path}")
def download(key: str):
    try:
        obj = s3.get_object(Bucket=BucketName, Key=key)
    except ClientError as e:
        _raise_missing(e, key)
    return StreamingResponse(
        obj["Body"].iter_chunks(1 << 20),
        media_type=obj.get("ContentType", "application/octet-stream"),
        headers={"Content-Length": str(obj["ContentLength"])},
    )


@app.delete("/files/{key:path}")
def delete(key: str):
    s3.delete_object(Bucket=BucketName, Key=key)
    log.info("deleted %s", key)
    return {"deleted": key}


@app.get("/link/{key:path}")
def link(key: str, expires: int = Query(300, ge=1, le=3600)):
    """Presigned download link that works without credentials until it expires."""
    try:
        s3.head_object(Bucket=BucketName, Key=key)
    except ClientError as e:
        _raise_missing(e, key)
    url = s3.generate_presigned_url(
        "get_object", Params={"Bucket": BucketName, "Key": key}, ExpiresIn=expires
    )
    return {"url": url, "expires_in": expires}


@app.post("/load")
def load(
    count: int = Query(50, ge=1, le=500), size: int = Query(4096, ge=1, le=1 << 20)
):
    """Puts, gets and deletes count objects of size bytes under load/."""
    prefix = f"load/{uuid.uuid4().hex}/"
    body = os.urandom(size)
    keys = [f"{prefix}{i}" for i in range(count)]
    for k in keys:
        s3.put_object(Bucket=BucketName, Key=k, Body=body)
        uploads.add(1, {"folder": "load"})
        upload_size.record(size)
    for k in keys:
        s3.get_object(Bucket=BucketName, Key=k)["Body"].read()
    for k in keys:
        s3.delete_object(Bucket=BucketName, Key=k)
    log.info("load finished: %d puts, gets and deletes of %d bytes", count, size)
    return {"puts": count, "gets": count, "deletes": count, "bytes_each": size}
