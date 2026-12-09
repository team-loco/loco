import pytest
from helpers import post_otlp, read_output, run_collector
from test_route_tenancy import TIME, attributes, flatten

READ = [
    "rustfs_s3_http_requests_total",
    "rustfs_bucket_usage_objects_total",
    "rustfs_bucket_usage_usage_bytes",
]
UNREAD = "rustfs_cluster_drive_free_bytes"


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
def exported(worker_relays, tmp_path_factory):
    """Send RustFS's read and unread metrics and an app's, and return the names kept per service."""
    processors = worker_relays["workload-collector"]["processors"]
    config = {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {"filter/bucket_metrics": processors["filter/bucket_metrics"]},
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                "metrics": {
                    "receivers": ["otlp"],
                    "processors": ["filter/bucket_metrics"],
                    "exporters": ["file"],
                }
            }
        },
    }
    payload = {
        "resourceMetrics": [
            resource_metrics(
                {"service.name": "uploads", "rustfs.node": "10.0.0.7"}, [*READ, UNREAD]
            ),
            resource_metrics({"service.name": "storefront"}, [UNREAD, "http_requests"]),
        ]
    }
    with run_collector(
        tmp_path_factory.mktemp("bucket-metrics"), config, "workload-collector"
    ) as collector:
        post_otlp(collector, "metrics", payload)
        received = read_output(
            collector,
            lambda document: [
                (
                    flatten(resource["resource"]["attributes"])["service.name"],
                    metric["name"],
                )
                for resource in document["resourceMetrics"]
                for scope in resource["scopeMetrics"]
                for metric in scope["metrics"]
            ],
            len(READ) + 2,
        )
    kept = {}
    for service, name in received:
        kept.setdefault(service, set()).add(name)
    return kept


def test_bucket_servers_keep_only_the_metrics_loco_reads(exported):
    assert exported["uploads"] == set(READ), exported


def test_app_metrics_pass_whatever_their_name(exported):
    assert exported["storefront"] == {UNREAD, "http_requests"}, exported
