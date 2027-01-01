import copy
import json
import sys

import pytest
from helpers import fake_kubernetes, read_output, run_collector

POD_LOGS = "/var/log/pods"
TEST_LOGS = "/data/pods"
TIMESTAMP = "2026-10-19T12:00:00.000000000Z"


def file_log_pipeline(relays, enrich=False):
    """The node collector's file-log receiver and processors, reading pod logs from /data/pods.

    Without enrich, the pipeline leaves out pod lookups; with it, they read the API /data/kubeconfig names.
    """
    config = relays["node-collector-agent"]
    receiver = json.loads(
        json.dumps(config["receivers"]["file_log"]).replace(POD_LOGS, TEST_LOGS)
    )
    receiver.pop("storage")
    receiver["start_at"] = "beginning"
    processors = [
        name
        for name in config["service"]["pipelines"]["logs"]["processors"]
        if name != "memory_limiter"
        and (enrich or not name.startswith("k8s_attributes"))
    ]
    settings = {name: copy.deepcopy(config["processors"][name]) for name in processors}
    for name, processor in settings.items():
        if name.startswith("k8s_attributes"):
            processor.update(auth_type="kubeConfig", wait_for_metadata=True)
    return {
        "receivers": {"file_log": receiver},
        "processors": settings,
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                "logs": {
                    "receivers": ["file_log"],
                    "processors": processors,
                    "exporters": ["file"],
                }
            }
        },
    }


def write_pod_log(
    directory,
    namespace,
    lines,
    pod="app",
    container="app",
    uid="00000000-0000-4000-8000-000000000001",
):
    """Write lines to a container log file; a (stream, line) pair sets the line's stream, which is stdout otherwise."""
    path = directory / "pods" / f"{namespace}_{pod}_{uid}" / container / "0.log"
    path.parent.mkdir(parents=True)
    entries = (line if isinstance(line, tuple) else ("stdout", line) for line in lines)
    path.write_text(
        "".join(f"{TIMESTAMP} {stream} F {line}\n" for stream, line in entries)
    )


def collected_records(collector, count):
    return read_output(
        collector,
        lambda document: [
            record
            for resource in document["resourceLogs"]
            for scope in resource["scopeLogs"]
            for record in scope["logRecords"]
        ],
        count,
    )


def body(record):
    return record["body"]["stringValue"]


def stream(record):
    return next(
        attribute["value"]["stringValue"]
        for attribute in record["attributes"]
        if attribute["key"] == "log.iostream"
    )


def test_platform_namespace_logs_stay_on_the_node(
    worker_relays, worker_documents, tmp_path
):
    for namespace in (
        "kube-system",
        "flux-system",
        "cert-manager",
        "loco-system",
        "loco-obs",
        "loco-ws-a",
    ):
        write_pod_log(tmp_path, namespace, [f"from {namespace}"])
    node = next(
        document
        for document in worker_documents
        if document["kind"] == "DaemonSet"
        and document["metadata"]["name"] == "node-collector-agent"
    )
    write_pod_log(
        tmp_path,
        node["metadata"]["namespace"],
        ["from the collector"],
        node["metadata"]["name"] + "-x",
        node["spec"]["template"]["spec"]["containers"][0]["name"],
    )
    config = file_log_pipeline(worker_relays)
    with run_collector(tmp_path, config, "node-collector-agent") as collector:
        assert sorted(map(body, collected_records(collector, 3))) == [
            "from loco-obs",
            "from loco-system",
            "from loco-ws-a",
        ]


GO_PANIC = [
    "panic: runtime error: invalid memory address or nil pointer dereference",
    "[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x8b1c2a]",
    "goroutine 210 [running]:",
    "main.(*checkout).PlaceOrder(0xc0001a2000, {0x130ada0, 0xc000312000})",
    "\t/usr/src/app/main.go:259 +0x2a",
    "panic({0x130ada0?, 0x1f4b3c0?})",
    "\t/usr/local/go/src/runtime/panic.go:859 +0x13a",
    "created by net/http.(*Server).Serve in goroutine 1",
    "\t/usr/local/go/src/net/http/server.go:3285 +0x4b4",
]


def test_multiline_entries_arrive_as_one_record(worker_relays, tmp_path):
    lines = [
        "starting checkout",
        GO_PANIC[0],
        GO_PANIC[1],
        "",
        *GO_PANIC[2:],
        "info: cart.cartstore.ValkeyCartStore[1662118147]",
        "      GetCartAsync called with userId=42",
        "java.lang.IllegalStateException: closed",
        "\tat shop.Ads.serve(Ads.java:12)",
        "Caused by: java.io.IOException: reset",
        "\t... 3 more",
        "GET /health 200",
        "  ",
        "GET /health 200",
        "user.login(alice)",
    ]
    write_pod_log(tmp_path, "loco-ws-a", lines)
    expected = [
        ("starting checkout", ""),
        ("\n".join(GO_PANIC), "FATAL"),
        (
            "info: cart.cartstore.ValkeyCartStore[1662118147]\n      GetCartAsync called with userId=42",
            "INFO",
        ),
        (
            "java.lang.IllegalStateException: closed\n\tat shop.Ads.serve(Ads.java:12)\n"
            "Caused by: java.io.IOException: reset\n\t... 3 more",
            "",
        ),
        ("GET /health 200", ""),
        ("GET /health 200", ""),
        ("user.login(alice)", ""),
    ]
    with run_collector(
        tmp_path, file_log_pipeline(worker_relays), "node-collector-agent"
    ) as collector:
        records = collected_records(collector, len(expected))
    assert [
        (body(record), record.get("severityText", "")) for record in records
    ] == expected


def test_multiline_entries_join_only_lines_of_their_stream(worker_relays, tmp_path):
    lines = [
        ("stderr", GO_PANIC[0]),
        ("stderr", GO_PANIC[1]),
        ("stdout", "GET /health 200"),
        *(("stderr", line) for line in GO_PANIC[2:]),
        ("stdout", "GET /ready 200"),
    ]
    write_pod_log(tmp_path, "loco-ws-a", lines)
    with run_collector(
        tmp_path, file_log_pipeline(worker_relays), "node-collector-agent"
    ) as collector:
        records = collected_records(collector, 3)
    assert sorted(
        (stream(record), body(record), record.get("severityText", ""))
        for record in records
    ) == [
        ("stderr", "\n".join(GO_PANIC), "FATAL"),
        ("stdout", "GET /health 200", ""),
        ("stdout", "GET /ready 200", ""),
    ]


TRACE_ID = "0af7651916cd43dd8448eb211c80319c"
SPAN_ID = "b7ad6b7169203331"
LINKED = json.dumps({"level": "info", "trace_id": TRACE_ID, "span_id": SPAN_ID})
# Each app line, with the trace and span ID its record gets.
TRACE_LINES = {
    LINKED: (TRACE_ID, SPAN_ID),
    json.dumps({"trace_id": TRACE_ID}): (TRACE_ID, ""),
    json.dumps({"trace_id": TRACE_ID.upper(), "span_id": SPAN_ID.upper()}): (
        TRACE_ID,
        SPAN_ID,
    ),
    json.dumps({"trace_id": "0" * 32, "span_id": "0" * 16}): ("", ""),
    json.dumps({"trace_id": "not-hex", "span_id": SPAN_ID}): ("", SPAN_ID),
    json.dumps({"trace_id": 7, "span_id": None}): ("", ""),
    json.dumps({"context": {"trace_id": TRACE_ID}}): ("", ""),
    f"level=info trace_id={TRACE_ID} span_id={SPAN_ID}": ("", ""),
}
RUNTIME_LINES = {
    "containerd": lambda line: f"{TIMESTAMP} stdout F {line}\n",
    "containerd-split": lambda line: (
        f"{TIMESTAMP} stdout P {line[:20]}\n{TIMESTAMP} stdout F {line[20:]}\n"
    ),
    "cri-o": lambda line: f"2026-10-19T12:00:00.000000000+00:00 stdout F {line}\n",
    "docker": lambda line: (
        json.dumps({"log": line + "\n", "stream": "stdout", "time": TIMESTAMP}) + "\n"
    ),
}


@pytest.mark.parametrize("runtime", list(RUNTIME_LINES))
def test_json_lines_carry_their_trace_and_span(worker_relays, tmp_path, runtime):
    write_pod_log(tmp_path, "loco-ws-a", [])
    [path] = tmp_path.glob("pods/*/*/0.log")
    path.write_text("".join(map(RUNTIME_LINES[runtime], TRACE_LINES)))
    with run_collector(
        tmp_path, file_log_pipeline(worker_relays), "node-collector-agent"
    ) as collector:
        records = collected_records(collector, len(TRACE_LINES))
    assert {
        body(record).rstrip("\n"): (record.get("traceId", ""), record.get("spanId", ""))
        for record in records
    } == TRACE_LINES


HTTP_ECHO_LINES = [
    ("stderr", "2026/10/19 12:00:00 [INFO] server is listening on :5678"),
    '2026/10/19 12:00:01 web.loco.test 10.244.0.7:51234 "GET / HTTP/1.1" 200 6 "curl/8.5.0" 41.25µs',
    "",
    '2026/10/19 12:00:02 web.loco.test 10.244.0.7:51240 "GET /health HTTP/1.1" 200 6 "kube-probe/1.33" 12.5µs',
    "",
    "",
    '2026/10/19 12:00:03 web.loco.test 10.244.0.7:51252 "GET /ready HTTP/1.1" 200 6 "kube-probe/1.33" 9.75µs',
]


def test_http_echo_access_lines_leave_no_empty_records(worker_relays, tmp_path):
    write_pod_log(tmp_path, "loco-ws-a", HTTP_ECHO_LINES)
    texts = (line[1] if isinstance(line, tuple) else line for line in HTTP_ECHO_LINES)
    expected = sorted(text for text in texts if text)
    with run_collector(
        tmp_path, file_log_pipeline(worker_relays), "node-collector-agent"
    ) as collector:
        records = collected_records(collector, len(expected))
    assert sorted(map(body, records)) == expected


NODE = "node-a"
WORKLOAD_NAMESPACE = "loco-ws-a"
TENANCY = {
    "loco.io/organization-id": "organization-a",
    "loco.io/workspace-id": "workspace-a",
    "loco.io/environment-id": "environment-a",
    "loco.io/resource-id": "resource-a",
    "loco.io/build-id": "build-a",
}


def workload_pod(name, uid, owner, labels=None):
    return {
        "apiVersion": "v1",
        "kind": "Pod",
        "metadata": {
            "name": name,
            "namespace": WORKLOAD_NAMESPACE,
            "uid": uid,
            "labels": TENANCY | (labels or {}),
            "ownerReferences": [owner],
            "resourceVersion": "1",
        },
        "spec": {
            "nodeName": NODE,
            "containers": [{"name": "app", "image": "example/app:test"}],
        },
        "status": {"podIP": "10.0.0.2"},
    }


def resource_attributes(resource):
    return {
        item["key"]: item["value"]["stringValue"]
        for item in resource["resource"]["attributes"]
    }


def test_workload_logs_carry_only_the_attributes_loco_reads(worker_relays, tmp_path):
    deployment_uid = "00000000-0000-4000-8000-000000000002"
    job_uid = "00000000-0000-4000-8000-000000000003"
    replica_set = "resource-a-5c9d7f456b"
    objects = {
        "/api/v1/pods": [
            workload_pod(
                f"{replica_set}-m7bpt",
                deployment_uid,
                {
                    "apiVersion": "apps/v1",
                    "kind": "ReplicaSet",
                    "name": replica_set,
                    "uid": "rs-a",
                },
                {"pod-template-hash": "5c9d7f456b", "loco.io/volume-id": "disk-a"},
            ),
            workload_pod(
                "migrate-a-x7k2p",
                job_uid,
                {
                    "apiVersion": "batch/v1",
                    "kind": "Job",
                    "name": "migrate-a",
                    "uid": "job-a",
                },
                TENANCY | {"loco.io/job-run-id": "run-a"},
            ),
        ],
    }
    write_pod_log(
        tmp_path,
        WORKLOAD_NAMESPACE,
        ["GET / 200"],
        f"{replica_set}-m7bpt",
        uid=deployment_uid,
    )
    write_pod_log(
        tmp_path,
        WORKLOAD_NAMESPACE,
        [("stderr", "migrated")],
        "migrate-a-x7k2p",
        uid=job_uid,
    )
    config = file_log_pipeline(worker_relays, enrich=True)
    host_gateway = (
        ["--add-host", "host.docker.internal:host-gateway"]
        if sys.platform == "linux"
        else []
    )
    with (
        fake_kubernetes(tmp_path, objects),
        run_collector(
            tmp_path,
            config,
            "node-collector-agent",
            *host_gateway,
            "--env",
            "KUBECONFIG=/data/kubeconfig",
            "--env",
            f"OTEL_K8S_NODE_NAME={NODE}",
        ) as collector,
    ):
        resources = read_output(collector, lambda document: document["resourceLogs"], 2)
    tenancy = {
        "loco.organization.id": "organization-a",
        "loco.workspace.id": "workspace-a",
        "loco.environment.id": "environment-a",
        "loco.resource.id": "resource-a",
        "loco.build.id": "build-a",
        "loco.region": "local-1",
    }
    assert sorted(
        (resource_attributes(resource) for resource in resources),
        key=lambda attributes: attributes["loco.replica"],
    ) == [
        {**tenancy, "loco.replica": "5c9d7f456b-m7bpt"},
        {**tenancy, "loco.replica": "x7k2p", "loco.run.id": "run-a"},
    ]
    assert [
        {item["key"] for item in record["attributes"]}
        for resource in resources
        for scope in resource["scopeLogs"]
        for record in scope["logRecords"]
    ] == [{"log.iostream"}, {"log.iostream"}]
