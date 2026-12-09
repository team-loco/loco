import pytest
from helpers import post_otlp, read_output, run_collector
from test_route_tenancy import SIGNALS, attributes, flatten

OLD = {
    "http.method": "GET",
    "http.status_code": "200",
    "http.url": "https://app.example.test/cart/42?q=1",
}
TARGET = {"http.target": "/orders/7?page=2"}
CURRENT = {
    "http.request.method": "POST",
    "http.response.status_code": "201",
    "url.full": "https://app.example.test/a",
    "url.path": "/a",
}
PROCESSORS = {"traces": "transform/workload_spans", "logs": "transform/workload_logs"}


@pytest.mark.parametrize("signal", list(PROCESSORS))
def test_old_http_attribute_names_become_current_ones(signal, worker_relays, tmp_path):
    _, payload, records = SIGNALS[signal]
    processor = PROCESSORS[signal]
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
    sent = {"old": OLD, "target": TARGET, "current": CURRENT}
    with run_collector(tmp_path, config, "workload-collector") as collector:
        for name, record in sent.items():
            post_otlp(
                collector,
                signal,
                payload(
                    {"attributes": attributes({"test.case": name})}, attributes(record)
                ),
            )
        received = read_output(collector, records, len(sent))
    got = {
        flatten(resource["attributes"])["test.case"]: flatten(item["attributes"])
        for resource, item in received
    }
    assert got == {
        "old": {
            "http.request.method": "GET",
            "http.response.status_code": "200",
            "url.full": "https://app.example.test/cart/42?q=1",
            "url.path": "/cart/42",
        },
        "target": {"url.path": "/orders/7"},
        "current": CURRENT,
    }
