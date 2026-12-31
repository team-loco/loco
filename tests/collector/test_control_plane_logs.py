import json
import subprocess
from pathlib import Path

import pytest
from helpers import (
    RELEASE_NAMESPACE,
    chart_values,
    collector_relays,
    post_otlp,
    read_output,
    render_chart,
    run_collector,
)
from test_platform_telemetry import configured, own_metrics, platform_pipeline_config


def yaml_document(text):
    return json.loads(
        subprocess.check_output(["yq", "-o=json", ".", "-"], input=text, text=True)
    )


def control_plane_config(documents, name):
    return yaml_document(
        next(
            document["data"]["relay"]
            for document in documents
            if document["kind"] == "ConfigMap"
            and document["metadata"]["name"] == "loco-control-plane-" + name
        )
    )


def _collectors(documents):
    return {
        document["metadata"]["name"]
        for document in documents
        if document["kind"] in ("DaemonSet", "StatefulSet")
        and document["metadata"]["name"]
        in ("node-collector-agent", "cluster-collector")
    }


def test_control_plane_telemetry_is_on_by_default():
    assert _collectors(render_chart("loco-control-plane", {})) == {
        "node-collector-agent",
        "cluster-collector",
    }
    off = render_chart("loco-control-plane", {"platformTelemetry": {"enabled": False}})
    assert not _collectors(off)


def test_control_plane_log_opt_out_keeps_node_metrics_cluster_state_and_events():
    documents = render_chart(
        "loco-control-plane",
        {
            "platformTelemetry": {
                "enabled": True,
                "region": "test-region",
                "logs": {"enabled": False},
            }
        },
    )
    node = control_plane_config(documents, "node-collector")
    cluster = control_plane_config(documents, "cluster-collector")
    assert set(node["service"]["pipelines"]) == {"metrics", "metrics/self"}
    assert set(node["receivers"]) == {"kubelet_stats", "otlp/self"}
    assert set(cluster["service"]["pipelines"]) == {
        "metrics",
        "logs",
        "traces",
        "metrics/self",
    }
    assert set(cluster["receivers"]) == {
        "k8s_cluster",
        "k8sobjects",
        "otlp",
        "otlp/self",
    }
    assert any(document["kind"] == "DaemonSet" for document in documents)


def test_control_plane_collector_delegation_retains_sdk_exports():
    documents = render_chart(
        "loco-control-plane",
        {
            "platformTelemetry": {"enabled": True, "region": "test-region"},
            "nodeCollector": {"enabled": False},
            "clusterCollector": {"enabled": False},
        },
    )
    assert not any(
        document["kind"] in ("DaemonSet", "StatefulSet")
        and document["metadata"]["name"]
        in ("node-collector-agent", "cluster-collector")
        for document in documents
    )
    api = next(
        document
        for document in documents
        if document["kind"] == "Deployment"
        and document["metadata"]["name"] == "loco-control-plane-api"
    )
    assert any(
        variable["name"] == "OTEL_EXPORTER_OTLP_ENDPOINT"
        for variable in api["spec"]["template"]["spec"]["containers"][0]["env"]
    )
    assert (
        "loco.io/platform-log-owner"
        not in api["spec"]["template"]["metadata"]["labels"]
    )


@pytest.mark.parametrize(
    "name,role,receivers,pipelines",
    [
        (
            "node-collector",
            "nodeCollector",
            {"file_log", "kubelet_stats", "otlp/self"},
            {"logs", "metrics", "metrics/self"},
        ),
        (
            "cluster-collector",
            "clusterCollector",
            {"k8s_cluster", "k8sobjects", "otlp/self"},
            {"logs", "metrics", "metrics/self"},
        ),
    ],
)
@pytest.mark.parametrize("external", [False, True])
def test_control_plane_config_is_valid_and_uses_the_selected_exporter(
    tmp_path, name, role, receivers, pipelines, external
):
    settings = {"enabled": True, "region": "test-region"}
    if external:
        settings["exporter"] = {
            "endpoint": "https://otel.example.com",
            "headers": {"Authorization": "Bearer synthetic"},
        }
    documents = render_chart("loco-control-plane", {"platformTelemetry": settings})
    config = control_plane_config(documents, name)
    if name == "cluster-collector" and not external:
        receivers = receivers | {"otlp"}
        pipelines = pipelines | {"traces"}
    assert set(config["service"]["pipelines"]) == pipelines
    assert set(config["receivers"]) == receivers
    if name == "node-collector":
        assert config["receivers"]["file_log"]["storage"] == "file_storage"
    exporter = config["exporters"]["otlp_http"]
    assert exporter["sending_queue"]["storage"] == "file_storage/exporter"
    if "traces" in pipelines:
        gateway = config["exporters"]["otlp_http/gateway"]
        assert config["service"]["pipelines"]["traces"]["exporters"] == [
            "otlp_http/gateway"
        ]
        assert not gateway["sending_queue"].get("block_on_overflow")
        for key in ("endpoint", "auth"):
            assert gateway[key] == exporter[key]
    storage = config["extensions"]["file_storage/exporter"]
    assert storage["compaction"] == {
        "on_rebound": True,
        "cleanup_on_start": True,
        "directory": storage["directory"],
    }
    assert exporter["retry_on_failure"]["max_elapsed_time"] == "0s"
    if external:
        assert exporter["endpoint"] == settings["exporter"]["endpoint"]
        assert exporter["headers"] == settings["exporter"]["headers"]
        assert "auth" not in exporter
    else:
        assert (
            exporter["endpoint"]
            == "http://loco-control-plane-system-ingest.platform-test.svc"
        )
        assert exporter["auth"] == {"authenticator": "bearertokenauth/exporter"}
        workload = next(
            document
            for document in documents
            if document["kind"] in ("DaemonSet", "StatefulSet")
            and document["metadata"]["name"]
            == name + ("-agent" if name == "node-collector" else "")
        )
        token_volume = next(
            volume
            for volume in workload["spec"]["template"]["spec"]["volumes"]
            if volume["name"] == "exporter-token"
        )
        assert (
            token_volume["secret"]["secretName"]
            == "loco-control-plane-system-ingest-token"
        )
        labels = workload["spec"]["template"]["metadata"]["labels"]
        policy = next(
            document
            for document in documents
            if document["kind"] == "NetworkPolicy"
            and document["metadata"]["name"].endswith("-obs-proxy-ingest")
        )
        assert any(
            peer.get("namespaceSelector", {})
            .get("matchLabels", {})
            .get("kubernetes.io/metadata.name")
            == workload["metadata"]["namespace"]
            and peer["podSelector"]["matchLabels"].items() <= labels.items()
            for rule in policy["spec"]["ingress"]
            for peer in rule.get("from", [])
        )
    path = tmp_path / "collector.yaml"
    path.write_text(json.dumps(config))
    # Synthetic credentials let validate construct clients; installed tests prove authorization.
    service_account = tmp_path / "serviceaccount"
    service_account.mkdir()
    (service_account / "token").write_text("synthetic-token")
    (service_account / "namespace").write_text("synthetic-namespace")
    (service_account / "ca.crt").write_bytes(
        (Path(__file__).parent / "fixtures" / "ca.crt").read_bytes()
    )
    image = chart_values("loco-control-plane")[role]["image"]
    subprocess.run(
        [
            "docker",
            "run",
            "--rm",
            "--env",
            "OTEL_K8S_NODE_NAME=synthetic-node",
            "--env",
            "OTEL_K8S_NODE_IP=127.0.0.1",
            "--env",
            "MY_POD_IP=127.0.0.1",
            "--env",
            "KUBERNETES_SERVICE_HOST=127.0.0.1",
            "--env",
            "KUBERNETES_SERVICE_PORT=443",
            "--volume",
            f"{service_account}:/var/run/secrets/kubernetes.io/serviceaccount:ro",
            "--tmpfs",
            "/var/lib/otelcol",
            "--tmpfs",
            "/var/lib/otelcol-exporter",
            "--volume",
            f"{path}:/conf/collector.yaml:ro",
            f"{image['repository']}:{image['tag']}",
            "validate",
            "--config=/conf/collector.yaml",
        ],
        check=True,
    )


def test_control_plane_logs_preserve_typed_fields_and_drop_export_feedback(tmp_path):
    # The real chart's processors run with synthetic Kubernetes metadata over OTLP.
    documents = render_chart(
        "loco-control-plane",
        {"platformTelemetry": {"enabled": True, "region": "test-region"}},
    )
    rendered = control_plane_config(documents, "node-collector")
    config = platform_pipeline_config(rendered, "logs")
    processors = config["service"]["pipelines"]["logs"]["processors"]
    processors[:] = [
        name
        for name in processors
        if not name.startswith(("memory_limiter", "k8s_attributes"))
    ]
    config["processors"] = {name: config["processors"][name] for name in processors}
    record = {
        "msg": "synthetic request failed",
        "level": "ERROR",
        "request": {"id": "synthetic", "attempt": 2},
        "literal": '{"must":"stay a string"}',
    }
    resource = {
        "attributes": [
            {
                "key": "loco.platform.log.owner",
                "value": {"stringValue": "control-plane"},
            },
            {"key": "k8s.pod.uid", "value": {"stringValue": "synthetic-pod"}},
        ]
    }
    payload = {
        "resourceLogs": [
            {
                "resource": resource,
                "scopeLogs": [
                    {
                        "logRecords": [
                            {"body": {"stringValue": json.dumps(body)}}
                            for body in (
                                record,
                                {
                                    "msg": "export failure",
                                    "loco.telemetry.internal": True,
                                },
                            )
                        ]
                    }
                ],
            }
        ]
    }
    with run_collector(
        tmp_path, config, "node-collector-agent", chart="loco-control-plane"
    ) as collector:
        post_otlp(collector, "logs", payload)
        received = read_output(
            collector,
            lambda document: [
                record
                for resource in document["resourceLogs"]
                for scope in resource["scopeLogs"]
                for record in scope["logRecords"]
            ],
            1,
        )
    assert len(received) == 1
    observed = received[0]
    assert observed["body"] == {"stringValue": record["msg"]}
    assert observed["severityNumber"] == 17
    attributes = {item["key"]: item["value"] for item in observed["attributes"]}
    assert attributes["literal"] == {"stringValue": record["literal"]}
    assert {
        item["key"]: item["value"]
        for item in attributes["request"]["kvlistValue"]["values"]
    } == {"id": {"stringValue": "synthetic"}, "attempt": {"doubleValue": 2}}


@pytest.mark.parametrize("chart", ["loco-control-plane", "loco-worker"])
def test_platform_logs_name_their_replica_by_the_whole_pod_name(chart, tmp_path):
    if chart == "loco-worker":
        relay = collector_relays(render_chart(chart, configured()))[
            "node-collector-agent"
        ]
        pipeline = "logs/platform"
    else:
        documents = render_chart(
            chart, {"platformTelemetry": {"enabled": True, "region": "test-region"}}
        )
        relay = control_plane_config(documents, "node-collector")
        pipeline = "logs"
    config = platform_pipeline_config(relay, pipeline)
    processors = config["service"]["pipelines"]["logs"]["processors"]
    processors[:] = [
        name for name in processors if name.startswith(("transform/", "resource/"))
    ]
    config["processors"] = {name: config["processors"][name] for name in processors}
    resource = {
        "k8s.namespace.name": RELEASE_NAMESPACE,
        "k8s.pod.name": "api-7c9f8d6b5-x2k4q",
        "k8s.pod.uid": "synthetic-pod",
        "k8s.deployment.name": "api",
        "k8s.container.name": "api",
    }
    payload = {
        "resourceLogs": [
            {
                "resource": {
                    "attributes": [
                        {"key": key, "value": {"stringValue": value}}
                        for key, value in resource.items()
                    ]
                },
                "scopeLogs": [{"logRecords": [{"body": {"stringValue": "started"}}]}],
            }
        ]
    }
    with run_collector(
        tmp_path, config, "node-collector-agent", chart=chart
    ) as collector:
        post_otlp(collector, "logs", payload)
        received = read_output(
            collector,
            lambda document: [
                {
                    item["key"]: item["value"]["stringValue"]
                    for item in resource["resource"]["attributes"]
                }
                for resource in document["resourceLogs"]
            ],
            1,
        )
    assert received[0]["loco.replica"] == "api-7c9f8d6b5-x2k4q", received
    assert "k8s.pod.name" not in received[0], received
    # Only the worker's collectors extract workload names, which its platform logs drop.
    if chart == "loco-worker":
        assert "k8s.deployment.name" not in received[0], received


@pytest.mark.parametrize("chart", ["loco-control-plane", "loco-worker"])
@pytest.mark.parametrize("custom", [False, True])
def test_platform_log_exclusions_use_storage_identity_and_host_rules(
    tmp_path, chart, custom
):
    from helpers import collector_relays
    from test_platform_telemetry import configured

    settings = {
        "logs": {
            "exclude": [
                'resource.attributes["service.name"] == "clickhouse"',
                'IsMatch(log.body, "^host-private:")',
            ]
        }
    }
    if not custom:
        settings = {}
    if chart == "loco-control-plane":
        documents = render_chart(
            chart,
            {
                "clickhouse": {"enabled": True, "nameOverride": "storage-engine"},
                "platformTelemetry": {
                    "enabled": True,
                    "region": "test-region",
                    **settings,
                },
            },
        )
        rendered = control_plane_config(documents, "node-collector")
        pipeline = "logs"
    else:
        rendered = collector_relays(render_chart(chart, configured(**settings)))[
            "node-collector-agent"
        ]
        pipeline = "logs/platform"
    config = platform_pipeline_config(rendered, pipeline)
    processors = config["service"]["pipelines"]["logs"]["processors"]
    processors[:] = [
        name
        for name in processors
        if not name.startswith(("memory_limiter", "k8s_attributes"))
    ]
    config["processors"] = {name: config["processors"][name] for name in processors}
    payload = {
        "resourceLogs": [
            {
                "resource": {
                    "attributes": [
                        {
                            "key": "k8s.namespace.name",
                            "value": {"stringValue": "platform-test"},
                        },
                        {"key": "service.name", "value": {"stringValue": service}},
                    ]
                },
                "scopeLogs": [{"logRecords": [{"body": {"stringValue": body}}]}],
            }
            for service, body in [
                (
                    "storage-engine" if chart == "loco-control-plane" else "clickhouse",
                    "Code: 241 memory limit exceeded",
                ),
                ("loco-api", "host-private: diagnostic"),
                ("loco-api", "request served"),
            ]
        ]
    }
    with run_collector(
        tmp_path, config, "node-collector-agent", chart=chart
    ) as collector:
        post_otlp(collector, "logs", payload)
        received = read_output(
            collector,
            lambda document: [
                record["body"]
                for resource in document["resourceLogs"]
                for scope in resource["scopeLogs"]
                for record in scope["logRecords"]
            ],
            1 if custom else 2,
        )
    expected = [{"stringValue": "request served"}]
    if not custom:
        expected.insert(0, {"stringValue": "host-private: diagnostic"})
        if chart == "loco-worker":
            expected.insert(0, {"stringValue": "Code: 241 memory limit exceeded"})
    assert received == expected
    rules = "custom host rules" if custom else "shipped defaults"
    print(f"{chart}: {rules}; exported bodies: {received}")


@pytest.mark.parametrize("name", ["node-collector", "cluster-collector"])
def test_control_plane_collectors_own_metrics_arrive_as_control_plane_telemetry(
    tmp_path, name
):
    documents = render_chart(
        "loco-control-plane",
        {"platformTelemetry": {"enabled": True, "region": "test-region"}},
    )
    received = own_metrics(
        control_plane_config(documents, name), tmp_path, chart="loco-control-plane"
    )
    assert "otelcol_process_uptime" in {metric for _, metric in received}
    for attributes, _ in received:
        assert attributes["service.name"] == name
        assert attributes["k8s.cluster.name"] == "control-plane"
        assert attributes["loco.region"] == "test-region"


def test_gateway_spans_keep_the_identity_the_gateway_gives_them(tmp_path):
    documents = render_chart(
        "loco-control-plane",
        {"platformTelemetry": {"enabled": True, "region": "test-region"}},
    )
    config = platform_pipeline_config(
        control_plane_config(documents, "cluster-collector"), "traces"
    )
    proxy = next(document for document in documents if document["kind"] == "EnvoyProxy")
    provider = proxy["spec"]["telemetry"]["tracing"]["provider"]
    identity = {
        "service.name": provider["serviceName"],
        **provider["openTelemetry"]["resourceAttributes"],
    }
    span = {
        "traceId": "0af7651916cd43dd8448eb211c80319c",
        "spanId": "b7ad6b7169203331",
        "name": "ingress",
        "startTimeUnixNano": "1",
        "endTimeUnixNano": "2",
    }
    payload = {
        "resourceSpans": [
            {
                "resource": {
                    "attributes": [
                        {"key": key, "value": {"stringValue": value}}
                        for key, value in identity.items()
                    ]
                },
                "scopeSpans": [{"spans": [span]}],
            }
        ]
    }
    with run_collector(
        tmp_path, config, "cluster-collector", chart="loco-control-plane"
    ) as collector:
        post_otlp(collector, "traces", payload)
        (received,) = read_output(
            collector, lambda document: document["resourceSpans"], 1
        )
    assert {
        item["key"]: item["value"]["stringValue"]
        for item in received["resource"]["attributes"]
    } == {
        "service.name": "loco-gateway",
        "loco.region": "test-region",
        "loco.telemetry.scope": "platform",
    }
    (stored,) = received["scopeSpans"][0]["spans"]
    assert (stored["traceId"], stored["spanId"]) == (span["traceId"], span["spanId"])
