import pytest
from helpers import render_chart

COLLECTORS = {
    "loco-worker": {"node-collector-agent", "workload-collector", "cluster-collector"},
    "loco-control-plane": {"node-collector-agent", "cluster-collector"},
}


def configs_and_pods(chart, overrides):
    documents = render_chart(chart, overrides)
    relays = {
        (document["metadata"]["namespace"], document["metadata"]["name"]): document[
            "data"
        ]["relay"]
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
        mount = next(
            mount["name"]
            for mount in pod["spec"]["containers"][0]["volumeMounts"]
            if mount["mountPath"] == "/conf"
        )
        mounted = next(
            volume["configMap"]["name"]
            for volume in pod["spec"]["volumes"]
            if volume["name"] == mount
        )
        relay = relays[document["metadata"]["namespace"], mounted]
        collectors[name] = (relay, pod)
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
        (
            "loco-worker",
            {"global": {"exporter": {"queue": {"batch": {"flush_timeout": "2s"}}}}},
            COLLECTORS["loco-worker"],
        ),
        (
            "loco-worker",
            {"global": {"platformTelemetry": {"collectionInterval": "47s"}}},
            COLLECTORS["loco-worker"],
        ),
        ("loco-worker", {"envoyProxy": {"statsFlushInterval": "11s"}}, set()),
        (
            "loco-control-plane",
            {"platformTelemetry": {"collectionInterval": "47s"}},
            COLLECTORS["loco-control-plane"],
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
