from helpers import post_otlp, read_output, run_collector
from test_route_tenancy import GATEWAY_LABEL, SIGNALS, attributes, flatten


def test_gateway_spans_get_url_path_from_http_url(worker_relays, tmp_path):
    _, payload, records = SIGNALS["traces"]
    config = {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {
            "transform/envoy_tenancy": worker_relays["workload-collector"][
                "processors"
            ]["transform/envoy_tenancy"]
        },
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                "traces": {
                    "receivers": ["otlp"],
                    "processors": ["transform/envoy_tenancy"],
                    "exporters": ["file"],
                }
            }
        },
    }
    sent = {
        "gateway": (
            {GATEWAY_LABEL: "loco"},
            {"http.url": "https://app.example.test/cart/42?q=1"},
        ),
        "own path": (
            {GATEWAY_LABEL: "loco"},
            {"http.url": "https://app.example.test/a", "url.path": "/kept"},
        ),
        "app": ({"service.name": "app"}, {"http.url": "https://app.example.test/b"}),
    }
    with run_collector(tmp_path, config, "workload-collector") as collector:
        for name, (resource, record) in sent.items():
            post_otlp(
                collector,
                "traces",
                payload(
                    {"attributes": attributes({**resource, "test.case": name})},
                    attributes(record),
                ),
            )
        received = read_output(collector, records, len(sent))
    paths = {
        flatten(resource["attributes"])["test.case"]: flatten(span["attributes"]).get(
            "url.path"
        )
        for resource, span in received
    }
    assert paths == {"gateway": "/cart/42", "own path": "/kept", "app": None}
