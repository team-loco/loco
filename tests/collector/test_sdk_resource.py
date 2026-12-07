import pytest
from helpers import post_otlp, read_output, run_collector
from test_route_tenancy import SIGNALS, attributes, flatten

# What OpenTelemetry SDK resource detectors and an app set on its resource.
SENT = {
    "service.name": "checkout",
    "service.version": "1.4.2",
    "deployment.environment.name": "production",
    "custom.team": "payments",
    "host.name": "checkout-7d9f",
    "host.id": "host-1",
    "host.arch": "arm64",
    "process.pid": "7",
    "process.parent_pid": "1",
    "process.executable.name": "node",
    "process.executable.path": "/usr/local/bin/node",
    "process.command": "server.js",
    "process.command_line": "node server.js",
    "process.command_args": "node,server.js",
    "process.owner": "app",
    "process.runtime.name": "nodejs",
    "process.runtime.version": "22.1.0",
    "os.type": "linux",
    "os.description": "Debian",
    "telemetry.sdk.name": "opentelemetry",
    "telemetry.sdk.language": "nodejs",
    "telemetry.sdk.version": "1.30.0",
    "telemetry.distro.name": "auto",
    "service.instance.id": "e0e44bc3",
    "container.id": "abc123",
    "k8s.pod.name": "forged-pod",
    "k8s.cluster.name": "app-says",
}


@pytest.mark.parametrize("collector", ["workload-collector", "node-collector-agent"])
@pytest.mark.parametrize("signal", list(SIGNALS))
def test_otlp_entry_points_drop_sdk_detector_attributes(
    worker_relays, tmp_path, collector, signal
):
    """Every OTLP pipeline exports the app's own resource keys and the region, nothing a detector added."""
    relay = worker_relays[collector]
    pipeline = relay["service"]["pipelines"][
        "logs/otlp"
        if collector == "node-collector-agent" and signal == "logs"
        else signal
    ]
    if "otlp" not in pipeline["receivers"]:
        pytest.skip(f"{collector} {signal} has no OTLP receiver")
    config = otlp_pipeline(relay, pipeline, signal)
    _, payload, records = SIGNALS[signal]
    with run_collector(tmp_path, config, collector) as running:
        post_otlp(running, signal, payload({"attributes": attributes(SENT)}, []))
        exported = read_output(running, records, 1)
    kept = {
        "service.name": "checkout",
        "service.version": "1.4.2",
        "deployment.environment.name": "production",
        "custom.team": "payments",
        "loco.region": "local-1",
    }
    if signal == "metrics":
        kept["service.instance.id"] = SENT["service.instance.id"]
    assert flatten(exported[0][0]["attributes"]) == kept


def test_processes_of_one_pod_keep_separate_metric_resources(worker_relays, tmp_path):
    """Two processes of one pod export the same counter; service.instance.id keeps them apart."""
    relay = worker_relays["workload-collector"]
    config = otlp_pipeline(relay, relay["service"]["pipelines"]["metrics"], "metrics")
    _, payload, records = SIGNALS["metrics"]
    resources = [
        payload(
            {"attributes": attributes({**SENT, "service.instance.id": instance})}, []
        )["resourceMetrics"][0]
        for instance in ("worker-1", "worker-2")
    ]
    with run_collector(tmp_path, config, "workload-collector") as running:
        post_otlp(running, "metrics", {"resourceMetrics": resources})
        exported = read_output(running, records, 2)
    assert sorted(
        flatten(resource["attributes"])["service.instance.id"]
        for resource, _ in exported
    ) == ["worker-1", "worker-2"]


def otlp_pipeline(relay, pipeline, signal):
    """The pipeline's processors on an OTLP receiver and a file exporter, without pod lookups,
    which need a Kubernetes API."""
    processors = [
        name
        for name in pipeline["processors"]
        if not name.startswith(("memory_limiter", "k8s_attributes", "groupbyattrs"))
    ]
    return {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {name: relay["processors"][name] for name in processors},
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                signal: {
                    "receivers": ["otlp"],
                    "processors": processors,
                    "exporters": ["file"],
                }
            }
        },
    }
