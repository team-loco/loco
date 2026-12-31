import pytest
from helpers import (
    collector_relays,
    post_otlp,
    read_output,
    render_chart,
    run_collector,
)
from test_route_tenancy import SIGNALS, attributes, flatten

MARK = "loco.platform.component"
# Keys resource/strip_tenancy keeps, so only the platform step can drop them.
INTERNAL_RESOURCE = {
    "k8s.node.name": "node-a",
    "k8s.deployment.name": "envoy-eg",
    "telemetry.sdk.language": "cpp",
    "cluster_name": "loco-system/eg",
    "node_name": "envoy-abc",
}
KEPT_RESOURCE = {"loco.region": "region-a"}
INTERNAL_RECORD = {
    "upstream_cluster": "httproute/ns/resource-a-route/rule/0",
    "node_id": "envoy-abc",
    "zone": "",
}
KEPT_RECORD = {"http.method": "GET"}


@pytest.fixture(scope="module", params=list(SIGNALS))
def platform_records(request, worker_relays, tmp_path_factory):
    """Send one record from the gateway's service name and one from an app forging the mark."""
    signal = request.param
    _, payload, records = SIGNALS[signal]
    processors = worker_relays["workload-collector"]["processors"]
    steps = ["resource/strip_tenancy", "transform/platform_services"]
    config = {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {step: processors[step] for step in steps},
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                signal: {
                    "receivers": ["otlp"],
                    "processors": steps,
                    "exporters": ["file"],
                }
            }
        },
    }
    record = attributes({**INTERNAL_RECORD, **KEPT_RECORD})
    directory = tmp_path_factory.mktemp(signal)
    with run_collector(directory, config, "workload-collector") as collector:
        for service in ("loco-gateway", "app"):
            resource = {
                "service.name": service,
                MARK: "loco-gateway",
                **INTERNAL_RESOURCE,
                **KEPT_RESOURCE,
            }
            post_otlp(
                collector, signal, payload({"attributes": attributes(resource)}, record)
            )
        received = read_output(collector, records, 2)
    return signal, {
        flatten(resource["attributes"])["service.name"]: (
            flatten(resource["attributes"]),
            flatten(item["attributes"]),
        )
        for resource, item in received
    }


def test_platform_service_resource_loses_loco_internals_and_gets_the_mark(
    platform_records,
):
    _, received = platform_records
    resource, _ = received["loco-gateway"]
    assert not INTERNAL_RESOURCE.keys() & resource.keys(), resource
    assert resource.items() >= {**KEPT_RESOURCE, MARK: "loco-gateway"}.items(), resource


def test_platform_service_records_lose_loco_internals_except_metric_data_points(
    platform_records,
):
    signal, received = platform_records
    _, record = received["loco-gateway"]
    assert record.items() >= KEPT_RECORD.items(), record
    if signal == "metrics":
        assert record.items() >= INTERNAL_RECORD.items(), record
    else:
        assert not INTERNAL_RECORD.keys() & record.keys(), record


def test_other_services_keep_their_attributes_and_lose_a_mark_they_send(
    platform_records,
):
    _, received = platform_records
    resource, record = received["app"]
    assert MARK not in resource, resource
    assert (
        resource.items()
        >= {"k8s.node.name": "node-a", "cluster_name": "loco-system/eg"}.items()
    ), resource
    assert record.items() >= {**INTERNAL_RECORD, **KEPT_RECORD}.items(), record


def test_service_names_are_templates_matched_literally(tmp_path):
    relays = collector_relays(
        render_chart(
            "loco-worker",
            {
                "envoyProxy": {"serviceName": "edge"},
                "platformServices": {
                    "names": ["{{ .Values.envoyProxy.serviceName }}", "a.b"]
                },
            },
        )
    )
    step = "transform/platform_services"
    _, payload, records = SIGNALS["logs"]
    config = {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {step: relays["workload-collector"]["processors"][step]},
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                "logs": {
                    "receivers": ["otlp"],
                    "processors": [step],
                    "exporters": ["file"],
                }
            }
        },
    }
    services = ("edge", "a.b", "axb", "{{ .Values.envoyProxy.serviceName }}")
    with run_collector(tmp_path, config, "workload-collector") as collector:
        for service in services:
            resource = {"attributes": attributes({"service.name": service})}
            post_otlp(collector, "logs", payload(resource, []))
        received = read_output(collector, records, len(services))
    marked = {
        flatten(resource["attributes"])["service.name"]
        for resource, _ in received
        if MARK in flatten(resource["attributes"])
    }
    assert marked == {"edge", "a.b"}, marked


def test_the_workload_collector_keeps_only_the_gateway_metrics_loco_reads(
    worker_relays, tmp_path
):
    step = "filter/gateway"
    config = {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {step: worker_relays["workload-collector"]["processors"][step]},
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                "metrics": {
                    "receivers": ["otlp"],
                    "processors": [step],
                    "exporters": ["file"],
                }
            }
        },
    }
    gateway = "gateway.envoyproxy.io/owning-gateway-name"
    sent = {
        "gateway": [
            "cluster.upstream_rq_completed",
            "cluster.upstream_rq_xx",
            "cluster.upstream_cx_rx_bytes_total",
            "cluster.upstream_rq_time",
            "cluster.upstream_rq_retry",
            "cluster.upstream_rq_xxx",
            "server.memory_allocated",
        ],
        "app": ["checkout.orders", "cluster.upstream_rq_completed"],
        "self-named": ["cluster.upstream_rq_completed"],
    }
    resources = {
        "gateway": {"service.name": "loco-gateway", gateway: "eg"},
        "app": {"service.name": "app"},
        "self-named": {"service.name": "loco-gateway"},
    }
    payload = {
        "resourceMetrics": [
            {
                "resource": {
                    "attributes": attributes({**resources[sender], "sender": sender})
                },
                "scopeMetrics": [
                    {
                        "metrics": [
                            {
                                "name": name,
                                "gauge": {
                                    "dataPoints": [{"timeUnixNano": "1", "asDouble": 1}]
                                },
                            }
                            for name in names
                        ]
                    }
                ],
            }
            for sender, names in sent.items()
        ]
    }
    with run_collector(tmp_path, config, "workload-collector") as collector:
        post_otlp(collector, "metrics", payload)
        received = read_output(
            collector,
            lambda document: [
                (
                    flatten(resource["resource"]["attributes"])["sender"],
                    metric["name"],
                )
                for resource in document["resourceMetrics"]
                for scope in resource["scopeMetrics"]
                for metric in scope["metrics"]
            ],
            4,
        )
    assert sorted(received) == sorted(
        [
            ("gateway", "cluster.upstream_rq_completed"),
            ("gateway", "cluster.upstream_rq_xx"),
            ("gateway", "cluster.upstream_cx_rx_bytes_total"),
            ("gateway", "cluster.upstream_rq_time"),
        ]
    )


def test_the_workload_collector_keeps_only_the_gateway_logs(worker_relays, tmp_path):
    step = "filter/gateway"
    _, payload, records = SIGNALS["logs"]
    config = {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {step: worker_relays["workload-collector"]["processors"][step]},
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                "logs": {
                    "receivers": ["otlp"],
                    "processors": [step],
                    "exporters": ["file"],
                }
            }
        },
    }
    app = {"service.name": "loco-gateway", "sender": "app"}
    gateway = {"gateway.envoyproxy.io/owning-gateway-name": "eg", "sender": "gateway"}
    with run_collector(tmp_path, config, "workload-collector") as collector:
        for resource in (app, gateway):
            post_otlp(
                collector, "logs", payload({"attributes": attributes(resource)}, [])
            )
        received = read_output(collector, records, 1)
    assert [flatten(resource["attributes"])["sender"] for resource, _ in received] == [
        "gateway"
    ]
