import pytest
from helpers import post_otlp, read_output, run_collector
from test_route_tenancy import GATEWAY_LABEL, SIGNALS, attributes, flatten

SIGNATURE = "906e110824e451ceb1e2c0142c254dbe2ae2ba0713cd76ca2c31897799e3229f"
ACCESS_KEY = "appuserkey1"
SIGNED_PATH = (
    "/uploads/report.pdf?partNumber=2"
    "&X-Amz-Algorithm=AWS4-HMAC-SHA256"
    f"&X-Amz-Credential={ACCESS_KEY}%2F20261209%2Fus-east-1%2Fs3%2Faws4_request"
    "&X-Amz-Date=20261209T080046Z&X-Amz-Expires=3600&X-Amz-SignedHeaders=host"
    f"&X-Amz-Signature={SIGNATURE}"
)
# The attribute each gateway signal records the request URL in.
URL_ATTRIBUTE = {
    "logs": ("path", SIGNED_PATH),
    "traces": ("http.url", "https://b.example.test" + SIGNED_PATH),
}


@pytest.fixture(scope="module", params=list(URL_ATTRIBUTE))
def gateway_url(request, worker_relays, tmp_path_factory):
    """Send one gateway record of a signed S3 request and return the URL the collector exported."""
    signal = request.param
    _, payload, records = SIGNALS[signal]
    key, url = URL_ATTRIBUTE[signal]
    transform = worker_relays["workload-collector"]["processors"][
        "transform/envoy_tenancy"
    ]
    config = {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {"transform/envoy_tenancy": transform},
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                signal: {
                    "receivers": ["otlp"],
                    "processors": ["transform/envoy_tenancy"],
                    "exporters": ["file"],
                }
            }
        },
    }
    directory = tmp_path_factory.mktemp(signal)
    with run_collector(directory, config, "workload-collector") as collector:
        resource = {"attributes": attributes({GATEWAY_LABEL: "loco"})}
        post_otlp(collector, signal, payload(resource, attributes({key: url})))
        [(_, record)] = read_output(collector, records, 1)
    return flatten(record["attributes"])[key]


def test_signed_url_credentials_are_redacted(gateway_url):
    assert SIGNATURE not in gateway_url and ACCESS_KEY not in gateway_url, gateway_url
    assert "X-Amz-Signature=REDACTED" in gateway_url, gateway_url


def test_other_query_parameters_stay(gateway_url):
    assert "/uploads/report.pdf?partNumber=2&" in gateway_url, gateway_url
