import copy
import json
import subprocess
import sys
import uuid

import pytest
from helpers import (
    chart_values,
    docker,
    fake_kubernetes,
    post_otlp,
    read_output,
    run_collector,
    wait_for,
)
from test_route_tenancy import SIGNALS, attributes

OTLP_ROOTS = {
    "traces": "resourceSpans",
    "logs": "resourceLogs",
    "metrics": "resourceMetrics",
}


@pytest.mark.parametrize("sender_kind", ["dependency", "gateway", "self-named"])
def test_ownership_uses_the_connected_pod_or_gateway_route_namespace(
    worker_relays, tmp_path, sender_kind
):
    """Exercise real pod association and namespace lookup, including an unmatched sender.

    A self-named sender is an app pod that names itself loco-gateway: it gets the mark and loses
    its k8s.* attributes, but its records stay in its own namespace's workspace. Every sender copies
    the gateway's pod labels into its attributes; only metrics from the gateway's own pod are kept.
    """
    gateway = sender_kind == "gateway"
    name = f"loco-namespace-tenancy-{uuid.uuid4().hex}"
    sender = f"{name}-sender"
    namespace = "loco-ws-environment-a"
    namespace_labels = {
        "loco.io/organization-id": "organization-a",
        "loco.io/workspace-id": "workspace-a",
        "loco.io/environment-id": "environment-a",
    }
    curl_image = chart_values("loco-control-plane")["openbao"]["curlImage"]
    docker("network", "create", name)
    try:
        docker(
            "run",
            "--detach",
            "--name",
            sender,
            "--network",
            name,
            "--entrypoint",
            "sh",
            curl_image,
            "-c",
            "sleep 120",
        )
        sender_ip = json.loads(docker("inspect", sender))[0]["NetworkSettings"][
            "Networks"
        ][name]["IPAddress"]
        objects = {
            "/api/v1/pods": [
                {
                    "apiVersion": "v1",
                    "kind": "Pod",
                    "metadata": {
                        "name": "dependency",
                        "namespace": "gateway-system" if gateway else namespace,
                        "labels": (
                            {"gateway.envoyproxy.io/owning-gateway-name": "loco"}
                            if gateway
                            else {}
                        ),
                        "uid": "pod-a",
                        "creationTimestamp": "2026-10-19T12:00:00Z",
                        "resourceVersion": "1",
                    },
                    "spec": {
                        "nodeName": "node-a",
                        "containers": [{"name": "app", "image": "example/app:test"}],
                    },
                    "status": {"podIP": sender_ip},
                }
            ],
            "/api/v1/namespaces": [
                {
                    "apiVersion": "v1",
                    "kind": "Namespace",
                    "metadata": {
                        "name": namespace,
                        "uid": "namespace-a",
                        "labels": namespace_labels,
                        "resourceVersion": "1",
                    },
                }
            ],
        }

        config = copy.deepcopy(worker_relays["workload-collector"])
        for processor, settings in config["processors"].items():
            if processor.startswith("k8s_attributes/"):
                settings.update(auth_type="kubeConfig", wait_for_metadata=True)
        config["receivers"] = {
            "otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}
        }
        config["exporters"] = {
            "file": {"path": "/data/output.json", "flush_interval": "100ms"}
        }
        pipelines = {
            signal: config["service"]["pipelines"][signal] for signal in SIGNALS
        }
        for pipeline in pipelines.values():
            pipeline.update(receivers=["otlp"], exporters=["file"])
        config["service"] = {"pipelines": pipelines}
        config.pop("extensions", None)
        host_gateway = (
            ["--add-host", "host.docker.internal:host-gateway"]
            if sys.platform == "linux"
            else []
        )
        with (
            fake_kubernetes(tmp_path, objects) as watches,
            run_collector(
                tmp_path,
                config,
                "workload-collector",
                "--network",
                name,
                "--memory",
                "512m",
                "--cpus",
                "1",
                *host_gateway,
                "--env",
                "KUBECONFIG=/data/kubeconfig",
            ) as collector,
        ):
            received = {}
            # Metrics go first: the later signals, once written, show that the file holds every kept metric.
            for signal in ("metrics", "traces", "logs"):
                cluster_key, payload, records = SIGNALS[signal]
                resource = {
                    "attributes": attributes(
                        {
                            "service.name": (
                                "dependency"
                                if sender_kind == "dependency"
                                else "loco-gateway"
                            ),
                            "k8s.namespace.name": namespace,
                            "k8s.pod.name": "forged-pod",
                            "loco.organization.id": "forged-org",
                            "loco.workspace.id": "forged-workspace",
                            "loco.resource.id": "forged-resource",
                            "gateway.envoyproxy.io/owning-gateway-name": "loco",
                            "gateway.envoyproxy.io/owning-gateway-namespace": "gateway-system",
                        }
                    )
                }
                record = attributes(
                    {
                        cluster_key: (
                            f"httproute/{namespace}/resource-resource-a-route/rule/0"
                            + ("/match/0/app_example_test" if signal == "logs" else "")
                        )
                    }
                )
                data = payload(resource, record)
                wait_for(
                    collector,
                    lambda signal=signal, data=data: (
                        subprocess.run(
                            [
                                "docker",
                                "exec",
                                "-i",
                                sender,
                                "curl",
                                "--silent",
                                "--show-error",
                                "--fail",
                                "-H",
                                "Content-Type: application/json",
                                "--data-binary",
                                "@-",
                                f"http://{collector.name}:4318/v1/{signal}",
                            ],
                            input=json.dumps(data),
                            text=True,
                            capture_output=True,
                        ).returncode
                        == 0
                    ),
                )
                post_otlp(collector, signal, data)
                kept = 2 if signal != "metrics" else int(gateway)
                if kept == 0:
                    continue
                received[signal] = read_output(
                    collector,
                    lambda document, signal=signal, records=records: (
                        records(document) if OTLP_ROOTS[signal] in document else []
                    ),
                    kept,
                )
            exported = [
                item
                for line in (tmp_path / "output.json").read_text().splitlines()
                for item in SIGNALS["metrics"][2](
                    {"resourceMetrics": [], **json.loads(line)}
                )
            ]
            assert len(exported) == int(gateway), exported
            assert watches["/api/v1/pods"] == 2, dict(watches)
            assert watches["/api/v1/namespaces"] == 2, dict(watches)
        for signal, items in received.items():
            attrs = [
                {
                    a["key"]: a["value"].get("stringValue")
                    for a in resource["attributes"]
                }
                for resource, _ in items
            ]
            assert (
                attrs[0].items()
                >= {
                    "loco.organization.id": "organization-a",
                    "loco.workspace.id": "workspace-a",
                    "loco.environment.id": "environment-a",
                }.items()
            ), (signal, attrs)
            if gateway:
                assert attrs[0]["loco.resource.id"] == "resource-a", signal
                assert attrs[0]["loco.platform.component"] == "loco-gateway", signal
                assert not [key for key in attrs[0] if key.startswith("k8s.")], (
                    signal,
                    attrs,
                )
            elif sender_kind == "self-named":
                assert "loco.resource.id" not in attrs[0], signal
                assert attrs[0]["loco.platform.component"] == "loco-gateway", signal
                assert not [key for key in attrs[0] if key.startswith("k8s.")], (
                    signal,
                    attrs,
                )
            elif signal == "logs":
                assert "loco.resource.id" not in attrs[0], signal
                assert attrs[0]["loco.replica"] == "dependency", attrs
                assert not [key for key in attrs[0] if key.startswith("k8s.")], attrs
            elif signal == "traces":
                assert attrs[0] == {
                    "service.name": "dependency",
                    "loco.organization.id": "organization-a",
                    "loco.workspace.id": "workspace-a",
                    "loco.environment.id": "environment-a",
                    "loco.region": attrs[0]["loco.region"],
                    "loco.replica": "dependency",
                }, attrs
            assert not any(
                key in unmatched
                for unmatched in attrs[1:]
                for key in (
                    "loco.organization.id",
                    "loco.workspace.id",
                    "loco.environment.id",
                    "loco.resource.id",
                    "k8s.namespace.name",
                    "loco.replica",
                )
            ), (signal, attrs)
    finally:
        subprocess.run(
            ["docker", "rm", "--force", sender], check=False, capture_output=True
        )
        subprocess.run(
            ["docker", "network", "rm", name], check=False, capture_output=True
        )
