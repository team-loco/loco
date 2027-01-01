import json
import sys
from pathlib import Path

import pytest
from helpers import (
    RELEASE_NAMESPACE,
    collector_relays,
    fake_kubernetes,
    read_output,
    render_chart,
    run_collector,
)
from test_kubelet_access import NODE, fake_kubelet

TIME = "2026-01-01T00:00:00Z"
CAPACITY, AVAILABLE = 1000, 600
ENVIRONMENT = "loco-env-test"
TENANT = {
    "loco.organization.id": "organization",
    "loco.workspace.id": "workspace",
    "loco.environment.id": "environment",
}


def pod(name, namespace, labels):
    return {
        "apiVersion": "v1",
        "kind": "Pod",
        "metadata": {
            "name": name,
            "namespace": namespace,
            "uid": f"{name}-uid",
            "labels": labels,
            "resourceVersion": "1",
        },
        "spec": {"nodeName": NODE, "containers": [{"name": "app"}]},
    }


def stats(name, namespace, volumes):
    """A pod in the kubelet's stats summary: its memory and its volumes' disks."""
    return {
        "podRef": {"name": name, "namespace": namespace, "uid": f"{name}-uid"},
        "startTime": TIME,
        "memory": {"time": TIME, "usageBytes": 4096, "workingSetBytes": 4096},
        "volume": [
            {
                "name": volume,
                "time": TIME,
                "capacityBytes": CAPACITY,
                "availableBytes": AVAILABLE,
                "usedBytes": CAPACITY - AVAILABLE,
                "inodes": 10,
                "inodesFree": 5,
                "inodesUsed": 5,
            }
            for volume in volumes
        ],
    }


@pytest.fixture(scope="module", params=[True, False], ids=["platform", "no-platform"])
def received(request, tmp_path_factory):
    """(attributes, metric) of everything the node collector exports for one scrape of a node."""
    directory = tmp_path_factory.mktemp("volumes")
    enabled = {"global": {"platformTelemetry": {"enabled": request.param}}}
    relay = collector_relays(render_chart("loco-worker", enabled))[
        "node-collector-agent"
    ]
    owner = {
        "loco.io/organization-id": "organization",
        "loco.io/workspace-id": "workspace",
        "loco.io/environment-id": "environment",
        "loco.io/resource-id": "service",
        "loco.io/build-id": "build",
    }
    pods = [
        pod("database", ENVIRONMENT, owner | {"loco.io/volume-id": "disk"}),
        pod("web", ENVIRONMENT, owner),
        pod("clickhouse", RELEASE_NAMESPACE, {}),
    ]
    summary = [
        stats("database", ENVIRONMENT, ["volume", "env-secret", "scratch"]),
        stats("web", ENVIRONMENT, ["volume", "env-secret"]),
        stats("clickhouse", RELEASE_NAMESPACE, ["volume", "data"]),
    ]
    service_account = directory / "serviceaccount"
    service_account.mkdir()
    (service_account / "token").write_text("synthetic-token")
    (service_account / "ca.crt").write_bytes(
        (Path(__file__).parent / "fixtures" / "ca.crt").read_bytes()
    )
    processors = relay["processors"]
    for name, settings in processors.items():
        if name.startswith("k8s_attributes/"):
            settings.update(auth_type="kubeConfig", wait_for_metadata=True)
    pipelines = {
        name: pipeline | {"exporters": ["file"]}
        for name, pipeline in relay["service"]["pipelines"].items()
        if pipeline["receivers"] == ["kubelet_stats"]
    }
    used = {name for pipeline in pipelines.values() for name in pipeline["processors"]}
    host_gateway = (
        ["--add-host", "host.docker.internal:host-gateway"]
        if sys.platform == "linux"
        else []
    )
    with (
        fake_kubelet(directory, summary) as (port, requested),
        fake_kubernetes(directory, {"/api/v1/pods": pods}),
    ):
        receiver = relay["receivers"]["kubelet_stats"] | {
            "collection_interval": "1s",
            "endpoint": f"https://host.docker.internal:{port}",
            "k8s_api_config": {"auth_type": "kubeConfig"},
        }
        config = {
            "receivers": {"kubelet_stats": receiver},
            "processors": {name: processors[name] for name in used},
            "exporters": {
                "file": {"path": "/data/output.json", "flush_interval": "100ms"}
            },
            "service": {"pipelines": pipelines},
        }
        with run_collector(
            directory,
            config,
            "node-collector-agent",
            *host_gateway,
            "--env",
            f"OTEL_K8S_NODE_NAME={NODE}",
            "--env",
            "KUBECONFIG=/data/kubeconfig",
            "--volume",
            f"{service_account}:/var/run/secrets/kubernetes.io/serviceaccount:ro",
        ) as collector:

            def exported(document):
                return [
                    (
                        {
                            item["key"]: item["value"].get("stringValue")
                            for item in resource["resource"]["attributes"]
                        },
                        metric,
                    )
                    for resource in document["resourceMetrics"]
                    for scope in resource["scopeMetrics"]
                    for metric in scope["metrics"]
                ]

            # Two scrapes of the three pods' memory, so the first has passed every pipeline.
            read_output(
                collector,
                lambda document: [
                    metric
                    for _, metric in exported(document)
                    if metric["name"] == "k8s.pod.memory.usage"
                ],
                6,
            )
            lines = (directory / "output.json").read_bytes().split(b"\n")[:-1]
    assert requested == {"/stats/summary"}, "the collector may read only nodes/stats"
    return [item for line in lines for item in exported(json.loads(line))]


def test_a_volumes_size_and_free_space_are_stored_under_the_volume(received):
    volumes = {
        (metric["name"], tuple(sorted(attributes.items()))): metric["gauge"][
            "dataPoints"
        ][0]["asInt"]
        for attributes, metric in received
        if metric["name"].startswith("k8s.volume.")
    }
    owner = TENANT | {"loco.resource.id": "disk", "loco.region": "local-1"}
    key = tuple(sorted(owner.items()))
    assert volumes == {
        ("k8s.volume.capacity", key): str(CAPACITY),
        ("k8s.volume.available", key): str(AVAILABLE),
    }


def test_a_replicas_own_metrics_stay_under_its_service(received):
    owners = {
        attributes["loco.replica"]: attributes
        for attributes, metric in received
        if metric["name"] == "k8s.pod.memory.usage"
    }
    assert owners["database"]["loco.resource.id"] == "service"
    assert not [
        metric["name"]
        for attributes, metric in received
        if "k8s.pod.volume.id" in attributes
    ], "the replica's volume label adds an attribute to other metrics"
