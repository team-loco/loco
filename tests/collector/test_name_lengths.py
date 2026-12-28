import pytest
from helpers import post_otlp, read_output, run_collector
from test_route_tenancy import attributes, flatten

LIMIT = 1024
TIME = "1700000000000000000"
# Each signal: the processor, and the OTLP keys of its resources, scopes and records.
SIGNALS = {
    "traces": (
        "transform/workload_spans",
        ("resourceSpans", "scopeSpans", "spans"),
        {
            "traceId": "0123456789abcdef0123456789abcdef",
            "spanId": "0123456789abcdef",
            "startTimeUnixNano": TIME,
            "endTimeUnixNano": TIME,
        },
    ),
    "logs": (
        "transform/workload_logs",
        ("resourceLogs", "scopeLogs", "logRecords"),
        {"body": {"stringValue": "kept"}},
    ),
}
# Each case: a name as sent, and as stored. The limit falls inside a two-byte character of "characters".
NAMES = {
    "ordinary": ("GET /cart/é", "GET /cart/é"),
    "at-limit": ("x" * LIMIT, "x" * LIMIT),
    "large": ("x" * 3_000_000, "x" * LIMIT),
    "characters": ("a" + "é" * 1000, "a" + "é" * 511),
}


@pytest.mark.parametrize("signal", list(SIGNALS))
def test_scope_and_span_names_are_cut_to_1_kib(signal, worker_relays, tmp_path):
    processor, (resources, scopes, records), record = SIGNALS[signal]
    config = {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {
            processor: worker_relays["workload-collector"]["processors"][processor]
        },
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                signal: {
                    "receivers": ["otlp"],
                    "processors": [processor],
                    "exporters": ["file"],
                }
            }
        },
    }
    spans = signal == "traces"

    def items(document):
        return [
            (
                flatten(resource["resource"]["attributes"])["test.case"],
                [scope["scope"]["name"], scope["scope"]["version"]]
                + ([item["name"]] if spans else []),
            )
            for resource in document[resources]
            for scope in resource[scopes]
            for item in scope[records]
        ]

    with run_collector(tmp_path, config, "workload-collector") as collector:
        for case, (sent, _) in NAMES.items():
            post_otlp(
                collector,
                signal,
                {
                    resources: [
                        {
                            "resource": {"attributes": attributes({"test.case": case})},
                            scopes: [
                                {
                                    "scope": {"name": sent, "version": sent},
                                    records: [
                                        record | ({"name": sent} if spans else {})
                                    ],
                                }
                            ],
                        }
                    ]
                },
            )
        received = read_output(collector, items, len(NAMES))
    assert dict(received) == {
        case: [stored] * (3 if spans else 2) for case, (_, stored) in NAMES.items()
    }
