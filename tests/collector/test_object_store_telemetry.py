import pytest
from helpers import (
    RELEASE_NAMESPACE,
    collector_relays,
    post_otlp,
    read_output,
    render_chart,
    run_collector,
)
from test_route_tenancy import GATEWAY_LABEL, SIGNALS, TIME, attributes, flatten

READ = [
    "rustfs_bucket_usage_usage_bytes",
    "rustfs_bucket_usage_objects_total",
    "rustfs_cluster_health_drives_online_count",
    "rustfs_cluster_health_drives_offline_count",
    "rustfs_cluster_erasure_set_write_health",
    "rustfs_cluster_capacity_free_bytes",
]
UNREAD = [
    "rustfs_cluster_usage_buckets_object_size_distribution",
    "rustfs_scanner_buckets_scanned_total",
    "rustfs_s3_http_requests_total",
    "rustfs_bucket_usage_quota_bytes",
]
USAGE = [name for name in READ if name.startswith("rustfs_bucket_usage_")]


def pool_pod(ordinal):
    name = f"loco-object-store-{ordinal}"
    return {
        "service.name": "loco-object-store",
        "rustfs.node": "10.0.0.7",
        "k8s.pod.name": name,
    }


CONTROLLER = {"service.name": "loco-controller", "k8s.pod.name": "loco-controller-0"}

SIGNATURE = "906e110824e451ceb1e2c0142c254dbe2ae2ba0713cd76ca2c31897799e3229f"
ACCESS_KEY = "appuserkey1"
SIGNED_PATH = (
    "/report.pdf?partNumber=2"
    "&X-Amz-Algorithm=AWS4-HMAC-SHA256"
    f"&X-Amz-Credential={ACCESS_KEY}%2F20261209%2Fus-ca-1%2Fs3%2Faws4_request"
    "&X-Amz-Date=20261209T080046Z&X-Amz-Expires=3600&X-Amz-SignedHeaders=host"
    f"&X-Amz-Signature={SIGNATURE}"
)
BUCKET_HOST = "uploads.s3.local-1.onloco.app"
S3_ADDRESS = "s3.local-1.onloco.app"
POOL_ROUTE = f"httproute/{RELEASE_NAMESPACE}/loco-object-store/rule/0/match/0/*_s3_local-1_onloco_app"
S3_ADDRESS_ROUTE = f"httproute/{RELEASE_NAMESPACE}/loco-object-store/rule/0/match/0/s3_local-1_onloco_app"
FALLBACK_ROUTE = (
    "httproute/loco-worker-fallback/application-fallback/rule/0/match/0/*_onloco_app"
)
APP_ROUTE = (
    "httproute/loco-ws-env-a/resource-r1-route/rule/0/match/0/storefront_onloco_app"
)


def pipeline(signal, processors, names):
    return {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {name: processors[name] for name in names},
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                signal: {
                    "receivers": ["otlp"],
                    "processors": names,
                    "exporters": ["file"],
                }
            }
        },
    }


def resource_metrics(resource, names):
    return {
        "resource": {"attributes": attributes(resource)},
        "scopeMetrics": [
            {
                "metrics": [
                    {
                        "name": name,
                        "gauge": {"dataPoints": [{"asInt": "1", "timeUnixNano": TIME}]},
                    }
                    for name in names
                ]
            }
        ],
    }


@pytest.fixture(scope="module")
def kept_metrics(tmp_path_factory):
    """Send the pool's read and unread metrics and a controller metric through the cluster collector's filter."""
    relays = collector_relays(render_chart("loco-worker", {}))
    processors = relays["cluster-collector"]["processors"]
    config = pipeline("metrics", processors, ["filter/object_store"])
    payload = {
        "resourceMetrics": [
            resource_metrics(pool_pod(0), READ + UNREAD),
            resource_metrics(pool_pod(1), READ + UNREAD),
            resource_metrics(CONTROLLER, UNREAD[:1]),
        ]
    }
    with run_collector(
        tmp_path_factory.mktemp("object-store-metrics"), config, "cluster-collector"
    ) as collector:
        post_otlp(collector, "metrics", payload)
        received = read_output(
            collector,
            lambda document: [
                (
                    flatten(resource["resource"]["attributes"])["k8s.pod.name"],
                    metric["name"],
                )
                for resource in document["resourceMetrics"]
                for scope in resource["scopeMetrics"]
                for metric in scope["metrics"]
            ],
            2 * len(READ) - len(USAGE) + 1,
        )
    kept = {}
    for service, name in received:
        kept.setdefault(service, set()).add(name)
    return kept


def test_the_first_pool_pod_keeps_bucket_usage_and_health(kept_metrics):
    assert kept_metrics["loco-object-store-0"] == set(READ), kept_metrics


def test_other_pool_pods_keep_only_health(kept_metrics):
    assert kept_metrics["loco-object-store-1"] == set(READ) - set(USAGE), kept_metrics


def test_other_platform_metrics_pass_whatever_their_name(kept_metrics):
    assert kept_metrics["loco-controller-0"] == set(UNREAD[:1]), kept_metrics


@pytest.fixture(scope="module")
def gateway_logs(worker_relays, tmp_path_factory):
    """Send the gateway's access logs of a bucket request and an app request through tenancy."""
    _, payload, records = SIGNALS["logs"]
    processors = worker_relays["workload-collector"]["processors"]
    config = pipeline(
        "logs", processors, ["transform/envoy_tenancy", "groupbyattrs/tenancy"]
    )
    resource = {"attributes": attributes({GATEWAY_LABEL: "loco"})}
    with run_collector(
        tmp_path_factory.mktemp("gateway-logs"), config, "workload-collector"
    ) as collector:
        for route, host in [
            (POOL_ROUTE, BUCKET_HOST),
            (APP_ROUTE, "storefront.onloco.app"),
            (APP_ROUTE, "invoices.s3.local-1.onloco.app"),
            (FALLBACK_ROUTE, "receipts.s3.local-1.onloco.app"),
        ]:
            record = attributes(
                {"route_name": route, "authority": host, "path": SIGNED_PATH}
            )
            post_otlp(collector, "logs", payload(resource, record))
        received = read_output(collector, records, 4)
    return {
        flatten(record["attributes"])["authority"]: (
            flatten(resource["attributes"]),
            flatten(record["attributes"]),
        )
        for resource, record in received
    }


def test_bucket_access_logs_carry_their_bucket_and_no_workspace(gateway_logs):
    resource, record = gateway_logs[BUCKET_HOST]
    assert resource.get("loco.resource.id") == "uploads", resource
    assert "loco.workspace.id" not in resource, resource
    assert "loco.telemetry.scope" not in resource, resource
    assert record["authority"] == BUCKET_HOST, record


def test_path_style_access_logs_carry_the_bucket_of_their_path(path_style_buckets):
    assert path_style_buckets == {
        "/uploads" + SIGNED_PATH: "uploads",
        "/uploads?list-type=2": "uploads",
        "/uploads": "uploads",
        "/": None,
        "/?x-id=ListBuckets": None,
    }


@pytest.fixture(scope="module")
def path_style_buckets(worker_relays, tmp_path_factory):
    """Send access logs of requests to the bare S3 address through tenancy; map each path to its bucket."""
    _, payload, records = SIGNALS["logs"]
    processors = worker_relays["workload-collector"]["processors"]
    config = pipeline(
        "logs", processors, ["transform/envoy_tenancy", "groupbyattrs/tenancy"]
    )
    resource = {"attributes": attributes({GATEWAY_LABEL: "loco"})}
    paths = [
        "/uploads" + SIGNED_PATH,
        "/uploads?list-type=2",
        "/uploads",
        "/",
        "/?x-id=ListBuckets",
    ]
    with run_collector(
        tmp_path_factory.mktemp("path-style-logs"), config, "workload-collector"
    ) as collector:
        for index, path in enumerate(paths):
            record = attributes(
                {
                    "route_name": S3_ADDRESS_ROUTE,
                    "authority": S3_ADDRESS,
                    "path": path,
                    "request_id": str(index),
                }
            )
            post_otlp(collector, "logs", payload(resource, record))
        received = read_output(collector, records, len(paths))
    return {
        paths[int(flatten(record["attributes"])["request_id"])]: flatten(
            resource["attributes"]
        ).get("loco.resource.id")
        for resource, record in received
    }


def test_only_the_object_store_route_names_a_bucket(gateway_logs):
    app, _ = gateway_logs["invoices.s3.local-1.onloco.app"]
    assert app.get("loco.resource.id") == "r1", app
    fallback, _ = gateway_logs["receipts.s3.local-1.onloco.app"]
    assert "loco.resource.id" not in fallback, fallback


def test_app_access_logs_stay_with_their_route(gateway_logs):
    resource, _ = gateway_logs["storefront.onloco.app"]
    assert resource.get("loco.resource.id") == "r1", resource


@pytest.mark.parametrize(
    ("method", "path"), [("GET", SIGNED_PATH), ("PUT", "/health/live")]
)
def test_object_store_traces_keep_timing_without_object_or_tenant_data(
    tmp_path, method, path
):
    relay = collector_relays(
        render_chart(
            "loco-worker",
            {
                "objectStore": {"enabled": True, "traceSamplingPercent": 1},
                "workloadCollector": {"enabled": False},
                "global": {
                    "platformTelemetry": {
                        "enabled": True,
                        "platformOnly": True,
                        "exporter": {"endpoint": "https://platform.invalid"},
                    }
                },
            },
        )
    )["cluster-collector"]
    traces = relay["service"]["pipelines"]["traces/object_store"]
    assert traces["exporters"] == ["otlp_http/platform"]
    assert traces["receivers"] == ["otlp/object_store"]
    config = pipeline("traces", relay["processors"], traces["processors"])
    _, build, extract = SIGNALS["traces"]
    resource = {**pool_pod(0), "loco.workspace.id": "private"}
    fields = {"method": method, "status_code": "403 Forbidden"}
    payload = build(
        {"attributes": attributes(resource)},
        attributes({**fields, "uri": path, "user_agent": "private"}),
    )
    spans = payload["resourceSpans"][0]["scopeSpans"][0]["spans"]
    request = spans[0]
    request.update(
        name="http-request",
        traceState="vendor=private",
        status={"message": "private", "code": 2},
        events=[{"name": "denied", "attributes": attributes({"key": "private"})}],
    )
    spans.extend(
        [
            {**request, "name": "process_connection"},
            *(
                {
                    **request,
                    "attributes": attributes({**fields, "method": "GET", "uri": uri}),
                }
                for uri in (
                    "/health/ready",
                    "/health/live",
                    "/minio/health/cluster/read?probe=1",
                )
            ),
        ]
    )
    with run_collector(tmp_path, config, "cluster-collector") as collector:
        post_otlp(collector, "traces", payload)
        [(resource, span)] = read_output(collector, extract, 1)
    assert flatten(resource["attributes"])["loco.telemetry.scope"] == "platform"
    assert flatten(span["attributes"]) == fields
    assert span["status"]["code"] == 2
    assert not span.get("events")
    assert "private" not in str((resource, span))
