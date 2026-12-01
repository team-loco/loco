import sys

import pytest
from helpers import (
    RELEASE_NAMESPACE,
    collector_relays,
    fake_kubernetes,
    post_otlp,
    read_output,
    render_chart,
    run_collector,
)
from test_control_plane_logs import control_plane_config
from test_platform_telemetry import configured, platform_pipeline_config

CONTROL_PLANE = {"platformTelemetry": {"enabled": True, "region": "test-region"}}
CONTROL_PLANE_COMPONENTS = {"loco-api", "loco-obs-proxy", "loco-ui"}
WORKER_COMPONENTS = {"loco-controller", "loco-build-controller"}
NODE = "node-a"


def component_pods(documents, components):
    """A running pod for each component's Deployment, labelled as its pod template is."""
    return {
        labels["app.kubernetes.io/name"]: {
            "deployment": document["metadata"]["name"],
            "pod": {
                "apiVersion": "v1",
                "kind": "Pod",
                "metadata": {
                    "name": document["metadata"]["name"] + "-7c9f8d6b5-x2k4q",
                    "namespace": document["metadata"]["namespace"],
                    "uid": document["metadata"]["name"] + "-uid",
                    "labels": labels,
                    "resourceVersion": "1",
                },
                "spec": {"nodeName": NODE, "containers": [{"name": "main"}]},
                "status": {"podIP": "10.0.0.1"},
            },
        }
        for document in documents
        if document["kind"] == "Deployment"
        for labels in [document["spec"]["template"]["metadata"]["labels"]]
        if labels.get("app.kubernetes.io/name") in components
    }


def resource(identity, **attributes):
    return {
        "resource": {
            "attributes": [
                {"key": key, "value": {"stringValue": value}}
                for key, value in {
                    "k8s.namespace.name": RELEASE_NAMESPACE,
                    "test.identity": identity,
                    **attributes,
                }.items()
            ]
        },
        "scopeMetrics": [
            {
                "metrics": [
                    {
                        "name": "k8s.state",
                        "gauge": {"dataPoints": [{"timeUnixNano": "1", "asInt": "1"}]},
                    }
                ]
            }
        ],
    }


def received_components(
    tmp_path, relay, pipeline, collector_name, chart, pods, resources
):
    """service.name of each resource the pipeline exports, keyed by its test.identity."""
    config = platform_pipeline_config(relay, pipeline)
    for name, settings in config["processors"].items():
        if name.startswith("k8s_attributes/"):
            settings.update(auth_type="kubeConfig", wait_for_metadata=True)
    host_gateway = (
        ["--add-host", "host.docker.internal:host-gateway"]
        if sys.platform == "linux"
        else []
    )
    items = [entry["pod"] for entry in pods.values()]
    # A namespace-filtered processor lists the release namespace's pods.
    objects = {
        "/api/v1/pods": items,
        f"/api/v1/namespaces/{RELEASE_NAMESPACE}/pods": items,
    }
    with (
        fake_kubernetes(tmp_path, objects),
        run_collector(
            tmp_path,
            config,
            collector_name,
            *host_gateway,
            "--env",
            "KUBECONFIG=/data/kubeconfig",
            "--env",
            f"OTEL_K8S_NODE_NAME={NODE}",
            chart=chart,
        ) as collector,
    ):
        post_otlp(collector, "metrics", {"resourceMetrics": resources})
        received = read_output(
            collector,
            lambda document: [
                {
                    item["key"]: item["value"]["stringValue"]
                    for item in metrics["resource"]["attributes"]
                }
                for metrics in document["resourceMetrics"]
            ],
            len(resources),
        )
    return {attrs["test.identity"]: attrs.get("service.name") for attrs in received}


def pod_state(pods):
    """Kubelet- or cluster-shaped state of each component's pod, and of a pod no component owns."""
    return [
        resource(
            component,
            **{
                "k8s.pod.uid": entry["pod"]["metadata"]["uid"],
                "k8s.pod.name": entry["pod"]["metadata"]["name"],
            },
        )
        for component, entry in pods.items()
    ] + [
        resource("unowned", **{"k8s.pod.uid": "unowned-uid", "k8s.pod.name": "unowned"})
    ]


def deployment_state(pods):
    """Deployment state named after each component's Deployment."""
    return [
        resource(
            f"{component}/deployment", **{"k8s.deployment.name": entry["deployment"]}
        )
        for component, entry in pods.items()
    ]


def autoscalers(documents, pods):
    """The component each rendered HorizontalPodAutoscaler scales, by the autoscaler's name."""
    components = {entry["deployment"]: component for component, entry in pods.items()}
    return {
        document["metadata"]["name"]: components[
            document["spec"]["scaleTargetRef"]["name"]
        ]
        for document in documents
        if document["kind"] == "HorizontalPodAutoscaler"
    }


def test_control_plane_state_names_its_component(tmp_path):
    documents = render_chart("loco-control-plane", CONTROL_PLANE)
    pods = component_pods(documents, CONTROL_PLANE_COMPONENTS)
    assert set(pods) == CONTROL_PLANE_COMPONENTS
    scaled = autoscalers(documents, pods)
    assert set(scaled.values()) == {"loco-obs-proxy"}
    received = received_components(
        tmp_path,
        control_plane_config(documents, "cluster-collector"),
        "metrics",
        "cluster-collector",
        "loco-control-plane",
        pods,
        pod_state(pods)
        + deployment_state(pods)
        + [
            resource(f"{c}/autoscaler", **{"k8s.hpa.name": name})
            for name, c in scaled.items()
        ],
    )
    expected = {component: component for component in pods}
    expected |= {f"{c}/deployment": c for c in pods}
    expected |= {f"{c}/autoscaler": c for c in scaled.values()}
    assert received == expected | {"unowned": None}


def test_control_plane_kubelet_metrics_name_their_component(tmp_path):
    documents = render_chart("loco-control-plane", CONTROL_PLANE)
    pods = component_pods(documents, CONTROL_PLANE_COMPONENTS)
    received = received_components(
        tmp_path,
        control_plane_config(documents, "node-collector"),
        "metrics",
        "node-collector-agent",
        "loco-control-plane",
        pods,
        pod_state(pods),
    )
    assert received == {component: component for component in pods} | {"unowned": None}


@pytest.mark.parametrize(
    "collector_name", ["node-collector-agent", "cluster-collector"]
)
def test_worker_platform_metrics_name_the_controller_component(
    tmp_path, collector_name
):
    documents = render_chart("loco-worker", configured())
    pods = component_pods(documents, WORKER_COMPONENTS)
    assert set(pods) == WORKER_COMPONENTS
    received = received_components(
        tmp_path,
        collector_relays(documents)[collector_name],
        "metrics/platform",
        collector_name,
        "loco-worker",
        pods,
        pod_state(pods) + deployment_state(pods),
    )
    expected = {component: component for component in pods}
    expected |= {f"{c}/deployment": c for c in pods}
    assert received == expected | {"unowned": None}
