import json
import ssl
import subprocess
import sys
import threading
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from helpers import fake_kubernetes, read_output, render_chart, run_collector
from test_control_plane_logs import control_plane_config

CONTROL_PLANE = {"platformTelemetry": {"enabled": True, "region": "test-region"}}
NODE = "synthetic-node"
# The kubelet authorizes /stats under nodes/stats and every other path under nodes/proxy.
KUBELET_RESOURCES = {"stats": "nodes/stats"}


@contextmanager
def fake_kubelet(directory, pods=()):
    """Serve a node's stats summary, with the pods' stats, and an empty pod list over TLS; yields the paths requested."""
    requested = set()
    summary = {
        "node": {
            "nodeName": NODE,
            "startTime": "2026-01-01T00:00:00Z",
            "cpu": {
                "time": "2026-01-01T00:00:00Z",
                "usageNanoCores": 250000000,
                "usageCoreNanoSeconds": 1000000000,
            },
            "memory": {
                "time": "2026-01-01T00:00:00Z",
                "usageBytes": 1048576,
                "workingSetBytes": 1048576,
            },
        },
        "pods": list(pods),
    }

    class Kubelet(BaseHTTPRequestHandler):
        def do_GET(self):
            path = self.path.split("?")[0]
            requested.add(path)
            body = (
                summary
                if path == "/stats/summary"
                else {"kind": "PodList", "items": []}
            )
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(json.dumps(body).encode())

        def log_message(self, *_):
            pass

    subprocess.run(
        [
            "openssl",
            "req",
            "-x509",
            "-newkey",
            "rsa:2048",
            "-nodes",
            "-days",
            "1",
            "-subj",
            "/CN=kubelet",
            "-keyout",
            str(directory / "kubelet.key"),
            "-out",
            str(directory / "kubelet.crt"),
        ],
        check=True,
    )
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(directory / "kubelet.crt", directory / "kubelet.key")
    server = ThreadingHTTPServer(("0.0.0.0", 0), Kubelet)
    server.socket = context.wrap_socket(server.socket, server_side=True)
    thread = threading.Thread(target=server.serve_forever)
    thread.start()
    try:
        yield server.server_port, requested
    finally:
        server.shutdown()
        server.server_close()
        thread.join()


def granted(rules):
    """The core-group resources a ClusterRole lets its subject get."""
    return {
        resource
        for rule in rules
        if "" in rule.get("apiGroups", []) and "get" in rule.get("verbs", [])
        for resource in rule.get("resources", [])
    }


def test_control_plane_node_collector_reads_only_kubelet_stats_and_may_read_nothing_else(
    tmp_path,
):
    documents = render_chart("loco-control-plane", CONTROL_PLANE)
    node = control_plane_config(documents, "node-collector")
    role = next(
        document
        for document in documents
        if document["kind"] == "ClusterRole"
        and "node-collector" in document["metadata"]["name"]
    )
    receiver = dict(node["receivers"]["kubelet_stats"], collection_interval="1s")
    receiver["k8s_api_config"] = {"auth_type": "kubeConfig"}
    service_account = tmp_path / "serviceaccount"
    service_account.mkdir()
    (service_account / "token").write_text("synthetic-token")
    (service_account / "ca.crt").write_bytes(
        (Path(__file__).parent / "fixtures" / "ca.crt").read_bytes()
    )
    host_gateway = (
        ["--add-host", "host.docker.internal:host-gateway"]
        if sys.platform == "linux"
        else []
    )
    nodes = {
        "/api/v1/nodes": [
            {
                "apiVersion": "v1",
                "kind": "Node",
                "metadata": {"name": NODE, "uid": "node-uid", "resourceVersion": "1"},
            }
        ]
    }
    with fake_kubelet(tmp_path) as (port, requested), fake_kubernetes(tmp_path, nodes):
        receiver["endpoint"] = f"https://host.docker.internal:{port}"
        config = {
            "receivers": {"kubelet_stats": receiver},
            "exporters": {
                "file": {"path": "/data/output.json", "flush_interval": "100ms"}
            },
            "service": {
                "pipelines": {
                    "metrics": {"receivers": ["kubelet_stats"], "exporters": ["file"]}
                }
            },
        }
        with run_collector(
            tmp_path,
            config,
            "node-collector-agent",
            *host_gateway,
            "--env",
            f"OTEL_K8S_NODE_NAME={NODE}",
            "--env",
            "KUBECONFIG=/data/kubeconfig",
            "--volume",
            f"{service_account}:/var/run/secrets/kubernetes.io/serviceaccount:ro",
            chart="loco-control-plane",
        ) as collector:
            read_output(
                collector,
                lambda document: [
                    metric["name"]
                    for resource in document.get("resourceMetrics", [])
                    for scope in resource["scopeMetrics"]
                    for metric in scope["metrics"]
                    if metric["name"] == "k8s.node.memory.usage"
                ],
                1,
            )
    needed = {
        KUBELET_RESOURCES.get(path.strip("/").split("/")[0], "nodes/proxy")
        for path in requested
    }
    kubelet = {
        resource for resource in granted(role["rules"]) if resource.startswith("nodes/")
    }
    assert needed == kubelet == {"nodes/stats"}, (sorted(requested), role["rules"])
