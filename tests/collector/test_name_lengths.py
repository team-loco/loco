import pytest
from helpers import post_otlp, read_output, run_collector
from test_route_tenancy import SIGNALS, attributes, flatten
from test_sdk_resource import trace_pipeline

LIMIT = 1024
FIELDS = [("scope", "name"), ("scope", "version"), ("span", "name")]
# Each case: a name as sent, and as stored. The limit falls inside a two-byte character of "characters".
NAMES = {
    "ordinary": ("GET /cart/é", "GET /cart/é"),
    "at-limit": ("x" * LIMIT, "x" * LIMIT),
    "large": ("x" * 3_000_000, "x" * LIMIT),
    "characters": ("a" + "é" * 1000, "a" + "é" * 511),
}


@pytest.mark.parametrize("collector", ["workload-collector", "node-collector-agent"])
def test_trace_entry_points_cut_names_to_1_kib(worker_relays, tmp_path, collector):
    def parts(document):
        for resource in document["resourceSpans"]:
            for scope in resource["scopeSpans"]:
                for span in scope["spans"]:
                    yield (
                        resource,
                        {"scope": scope.setdefault("scope", {}), "span": span},
                    )

    def items(document):
        return [
            (
                flatten(resource["resource"]["attributes"])["test.case"],
                field,
                part[field[0]][field[1]],
            )
            for resource, part in parts(document)
            for field in FIELDS
        ]

    with run_collector(
        tmp_path, trace_pipeline(worker_relays[collector]), collector
    ) as running:
        for case, (sent, _) in NAMES.items():
            # One field at a time, within the receiver's request limit.
            for part, field in FIELDS:
                payload = SIGNALS["traces"][1](
                    {"attributes": attributes({"test.case": case})}, []
                )
                for _, found in parts(payload):
                    for other_part, other in FIELDS:
                        found[other_part][other] = "short"
                    found[part][field] = sent
                post_otlp(running, "traces", payload)
        received = read_output(running, items, len(NAMES) * len(FIELDS) ** 2)
    stored = {
        (case, field, value) for case, field, value in received if value != "short"
    }
    assert stored == {
        (case, field, value) for case, (_, value) in NAMES.items() for field in FIELDS
    }
