import json
import os
import select
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from collections import Counter
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import NamedTuple

ROOT = Path(__file__).resolve().parents[2]
RELEASE_NAMESPACE = "platform-test"
COLLECTOR_CONFIGMAPS = {
    "node-collector-agent": "nodeCollector",
    "workload-collector": "workloadCollector",
    "cluster-collector": "clusterCollector",
}
CI_VALUES = "ci/default-values.yaml"
QUANTITY_SUFFIXES = {"m": 0.001, "Mi": 2**20, "Gi": 2**30}
OTLP_HTTP_PORT = "4318"
TIMEOUT_SECONDS = 30
POLL_SECONDS = 0.1


def chart_values(chart, values="values.yaml"):
    return json.loads(
        subprocess.check_output(
            ["yq", "-o=json", ".", str(ROOT / "charts" / chart / values)],
            text=True,
        )
    )


def parse_documents(rendered):
    documents = subprocess.check_output(
        ["yq", "-o=json", "-I=0", ".", "-"], input=rendered, text=True
    )
    return [
        json.loads(line)
        for line in documents.splitlines()
        if line.strip() not in ("", "null")
    ]


def render_chart(chart, overrides):
    with tempfile.TemporaryDirectory() as directory:
        values = Path(directory) / "overrides.json"
        values.write_text(json.dumps(overrides))
        command = [
            "helm",
            "template",
            chart,
            str(ROOT / "charts" / chart),
            "-n",
            RELEASE_NAMESPACE,
            "-f",
            str(ROOT / "charts" / chart / CI_VALUES),
            "-f",
            str(values),
        ]
        result = subprocess.run(command, capture_output=True, text=True)
    if result.returncode != 0:
        # pytest reports stderr when a test fails.
        sys.stderr.write(result.stderr)
        raise subprocess.CalledProcessError(
            result.returncode, command, result.stdout, result.stderr
        )
    return parse_documents(result.stdout)


def quantity(value):
    for suffix, scale in QUANTITY_SUFFIXES.items():
        if value.endswith(suffix):
            return float(value.removesuffix(suffix)) * scale
    return float(value)


def collector_relays(documents):
    configs = {}
    for document in documents:
        if (
            document["kind"] == "ConfigMap"
            and document["metadata"]["name"] in COLLECTOR_CONFIGMAPS
        ):
            relay = subprocess.check_output(
                ["yq", "-o=json", "-I=0", ".", "-"],
                input=document["data"]["relay"],
                text=True,
            )
            configs[document["metadata"]["name"]] = json.loads(relay)
    return configs


class Collector(NamedTuple):
    name: str
    port: str
    directory: Path


def docker(*args, **options):
    # stderr passes through: pytest reports it when a test fails.
    return subprocess.check_output(["docker", *args], text=True, **options).strip()


@contextmanager
def run_collector(directory, config, collector, *options, chart="loco-worker"):
    """Run the chart's image and arguments for collector on config, mounting directory at /data."""
    values = chart_values(chart)[COLLECTOR_CONFIGMAPS[collector]]
    image = values["image"]
    (directory / "config.json").write_text(json.dumps(config))
    name = f"loco-{collector}-{uuid.uuid4().hex}"
    docker(
        "run",
        "--detach",
        "--name",
        name,
        "--user",
        str(os.getuid()),
        "--publish",
        f"127.0.0.1::{OTLP_HTTP_PORT}",
        "--volume",
        f"{directory}:/data",
        *options,
        f"{image['repository']}:{image['tag']}",
        "--config=/data/config.json",
        *values.get("command", {}).get("extraArgs", []),
    )
    try:
        port = docker("port", name, f"{OTLP_HTTP_PORT}/tcp").rsplit(":", 1)[1]
        yield Collector(name, port, directory)
    finally:
        subprocess.run(["docker", "rm", "--force", name], capture_output=True)


def wait_for(collector, check):
    """Return check()'s first truthy result, failing with the collector's logs at the deadline."""
    deadline = time.monotonic() + TIMEOUT_SECONDS
    while not (result := check()):
        # A collector logs to stderr, so its logs need both streams.
        assert time.monotonic() < deadline, docker(
            "logs", collector.name, stderr=subprocess.STDOUT
        )
        time.sleep(POLL_SECONDS)
    return result


def read_output(collector, items, count):
    """Wait until the file exporter's /data/output.json holds count items."""
    output = collector.directory / "output.json"

    def received():
        if not output.exists():
            return None
        found = [
            item
            for line in output.read_bytes().split(b"\n")[:-1]
            for item in items(json.loads(line))
        ]
        return found if len(found) >= count else None

    return wait_for(collector, received)


def post_otlp(collector, signal, payload):
    """POST an OTLP/JSON export of signal to the collector until it accepts it."""
    request = urllib.request.Request(
        f"http://127.0.0.1:{collector.port}/v1/{signal}",
        json.dumps(payload).encode(),
        {"Content-Type": "application/json"},
    )

    def accepted():
        try:
            with urllib.request.urlopen(request, timeout=1) as response:
                return response.status == 200
        except urllib.error.URLError, ConnectionError:
            return False

    wait_for(collector, accepted)


@contextmanager
def fake_kubernetes(directory, objects):
    """Serve objects, keyed by list path, as a Kubernetes API that directory/kubeconfig points at.

    Yields the number of watches opened on each path.
    """
    watches = Counter()
    watch_lock = threading.Lock()
    stop_watches = threading.Event()

    class API(BaseHTTPRequestHandler):
        def do_GET(self):
            request = urllib.parse.urlparse(self.path)
            items = objects.get(request.path, [])
            metadata_only = "as=PartialObjectMetadata" in self.headers.get("Accept", "")
            if metadata_only:
                items = [
                    {
                        "apiVersion": "meta.k8s.io/v1",
                        "kind": "PartialObjectMetadata",
                        "metadata": item["metadata"],
                    }
                    for item in items
                ]
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            if urllib.parse.parse_qs(request.query).get("watch") == ["true"]:
                with watch_lock:
                    watches[request.path] += 1
                for item in items:
                    self.wfile.write(
                        json.dumps({"type": "ADDED", "object": item}).encode() + b"\n"
                    )
                self.wfile.write(
                    json.dumps(
                        {
                            "type": "BOOKMARK",
                            "object": {
                                "apiVersion": "meta.k8s.io/v1"
                                if metadata_only
                                else "v1",
                                "kind": "PartialObjectMetadata"
                                if metadata_only
                                else "Pod",
                                "metadata": {
                                    "resourceVersion": "1",
                                    "annotations": {
                                        "k8s.io/initial-events-end": "true"
                                    },
                                },
                            },
                        }
                    ).encode()
                    + b"\n"
                )
                self.wfile.flush()
                try:
                    while not stop_watches.wait(0.1):
                        readable, _, _ = select.select([self.connection], [], [], 0)
                        if readable and not self.connection.recv(1, socket.MSG_PEEK):
                            break
                finally:
                    with watch_lock:
                        watches[request.path] -= 1
            else:
                kind = {
                    "/api/v1/pods": "PodList",
                    "/api/v1/namespaces": "NamespaceList",
                }.get(request.path, "ReplicaSetList")
                if metadata_only:
                    kind = "PartialObjectMetadataList"
                self.wfile.write(
                    json.dumps(
                        {
                            "apiVersion": "meta.k8s.io/v1" if metadata_only else "v1",
                            "kind": kind,
                            "metadata": {"resourceVersion": "1"},
                            "items": items,
                        }
                    ).encode()
                )

        def log_message(self, *_):
            pass

    server = ThreadingHTTPServer(("0.0.0.0", 0), API)
    api_thread = threading.Thread(target=server.serve_forever)
    api_thread.start()
    kubeconfig = {
        "apiVersion": "v1",
        "kind": "Config",
        "clusters": [
            {
                "name": "test",
                "cluster": {
                    "server": f"http://host.docker.internal:{server.server_port}"
                },
            }
        ],
        "contexts": [{"name": "test", "context": {"cluster": "test"}}],
        "current-context": "test",
    }
    (directory / "kubeconfig").write_text(json.dumps(kubeconfig))
    try:
        yield watches
    finally:
        stop_watches.set()
        server.shutdown()
        server.server_close()
        api_thread.join()
