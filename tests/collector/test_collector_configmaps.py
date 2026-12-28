import pytest
from helpers import collector_relays, render_chart


@pytest.mark.parametrize(
    "name,kind,namespace",
    [
        ("node-collector", "DaemonSet", "loco-obs-node"),
        ("workload-collector", "StatefulSet", "loco-obs"),
        ("cluster-collector", "StatefulSet", "loco-obs"),
    ],
)
def test_collector_config_changes_roll_pods_and_match_mounted_config(
    name, kind, namespace
):
    checksums = []
    for timeout in ("1s", "2s"):
        documents = render_chart(
            "loco-worker",
            {"global": {"exporter": {"queue": {"batch": {"flush_timeout": timeout}}}}},
        )
        workload = next(
            document
            for document in documents
            if document["kind"] == kind
            and document["metadata"]["labels"].get("app.kubernetes.io/name") == name
        )
        pod = workload["spec"]["template"]
        checksums.append(pod["metadata"]["annotations"]["checksum/config"])
        mount = next(
            mount
            for mount in pod["spec"]["containers"][0]["volumeMounts"]
            if mount["mountPath"] == "/conf"
        )
        mounted = next(
            volume["configMap"]["name"]
            for volume in pod["spec"]["volumes"]
            if volume["name"] == mount["name"]
        )
        configmap = next(
            document
            for document in documents
            if document["kind"] == "ConfigMap"
            and document["metadata"]["name"] == mounted
        )
        assert configmap["metadata"]["namespace"] == namespace
        assert (
            collector_relays(documents)[mounted]["exporters"]["otlp_http"][
                "sending_queue"
            ]["batch"]["flush_timeout"]
            == timeout
        )
    assert checksums[0] != checksums[1]


COLLECTORS = {
    "loco-worker": {"node-collector-agent", "workload-collector", "cluster-collector"},
    "loco-control-plane": {"node-collector-agent", "cluster-collector"},
}


def configs_and_pods(chart, overrides):
    documents = render_chart(chart, overrides)
    relays = {
        document["metadata"]["name"]: document["data"]["relay"]
        for document in documents
        if document["kind"] == "ConfigMap" and "relay" in document["data"]
    }
    collectors = {}
    for document in documents:
        name = document["metadata"]["name"]
        if document["kind"] not in ("DaemonSet", "StatefulSet"):
            continue
        if name not in COLLECTORS[chart]:
            continue
        pod = document["spec"]["template"]
        mounted = next(
            volume["configMap"]["name"]
            for volume in pod["spec"]["volumes"]
            if volume.get("configMap", {}).get("name") in relays
        )
        collectors[name] = (relays[mounted], pod)
    assert set(collectors) == COLLECTORS[chart]
    return collectors


@pytest.mark.parametrize(
    "chart,overrides,changed",
    [
        ("loco-worker", {"envoyProxy": {"metrics": ["other"]}}, {"workload-collector"}),
        (
            "loco-worker",
            {"agent": {"capacityMetricsPort": 9199}},
            {"cluster-collector"},
        ),
        (
            "loco-worker",
            {"controller": {"name": "other"}},
            {"node-collector-agent", "cluster-collector"},
        ),
        ("loco-worker", {"envoyProxy": {"statsFlushInterval": "11s"}}, set()),
        (
            "loco-control-plane",
            {"platformTelemetry": {"collectionInterval": "47s"}},
            {"node-collector-agent", "cluster-collector"},
        ),
        (
            "loco-control-plane",
            {"platformTelemetry": {"logs": {"enabled": False}}},
            {"node-collector-agent"},
        ),
        ("loco-control-plane", {"ui": {"replicaCount": 5}}, set()),
    ],
)
def test_only_a_changed_config_changes_the_pods(chart, overrides, changed):
    before = configs_and_pods(chart, {})
    after = configs_and_pods(chart, overrides)
    for index in (0, 1):
        assert {
            name for name in before if before[name][index] != after[name][index]
        } == changed
