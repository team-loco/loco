import pytest
from helpers import post_otlp, read_output, run_collector
from test_route_tenancy import SIGNALS, attributes, flatten
from test_sdk_resource import otlp_pipeline

LIMIT = 1024
SCOPES = {
    "traces": ("resourceSpans", "scopeSpans", "spans"),
    "logs": ("resourceLogs", "scopeLogs", "logRecords"),
    "metrics": ("resourceMetrics", "scopeMetrics", "metrics"),
}
RECORD_NAMES = {
    "traces": ["name"],
    "logs": [],
    "metrics": ["name", "description", "unit"],
}
# Each case: a name as sent, and as stored. The limit falls inside a two-byte character of "characters".
NAMES = {
    "ordinary": ("GET /cart/é", "GET /cart/é"),
    "at-limit": ("x" * LIMIT, "x" * LIMIT),
    "large": ("x" * 3_000_000, "x" * LIMIT),
    "characters": ("a" + "é" * 1000, "a" + "é" * 511),
}


@pytest.mark.parametrize("collector", ["workload-collector", "node-collector-agent"])
@pytest.mark.parametrize("signal", list(SIGNALS))
def test_otlp_entry_points_cut_names_to_1_kib(
    worker_relays, tmp_path, collector, signal
):
    relay = worker_relays[collector]
    pipeline = relay["service"]["pipelines"][
        "logs/otlp"
        if collector == "node-collector-agent" and signal == "logs"
        else signal
    ]
    if "otlp" not in pipeline["receivers"]:
        pytest.skip(f"{collector} {signal} has no OTLP receiver")
    resources, scopes, records = SCOPES[signal]
    fields = [("scope", "name"), ("scope", "version")] + [
        ("record", field) for field in RECORD_NAMES[signal]
    ]

    def parts(document):
        for resource in document[resources]:
            for scope in resource[scopes]:
                for record in scope[records]:
                    yield (
                        resource,
                        {"scope": scope.setdefault("scope", {}), "record": record},
                    )

    def items(document):
        return [
            (
                flatten(resource["resource"]["attributes"])["test.case"],
                field,
                part[field[0]][field[1]],
            )
            for resource, part in parts(document)
            for field in fields
        ]

    with run_collector(
        tmp_path, otlp_pipeline(relay, pipeline, signal), collector
    ) as running:
        for case, (sent, _) in NAMES.items():
            # One field at a time, within the receiver's request limit.
            for part, field in fields:
                payload = SIGNALS[signal][1](
                    {"attributes": attributes({"test.case": case})}, []
                )
                for _, found in parts(payload):
                    for other_part, other in fields:
                        found[other_part][other] = "short"
                    found[part][field] = sent
                post_otlp(running, signal, payload)
        received = read_output(running, items, len(NAMES) * len(fields) ** 2)
    stored = {
        (case, field, value) for case, field, value in received if value != "short"
    }
    assert stored == {
        (case, field, value) for case, (_, value) in NAMES.items() for field in fields
    }
