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


ACCESS_LOG_PATH = (
    "/top.txt?X-Amz-Algorithm=AWS4-HMAC-SHA256"
    f"&X-Amz-Credential={ACCESS_KEY}%2F20261214%2Flocal-1%2Fs3%2Faws4_request"
    "&X-Amz-Date=20261214T220116Z&X-Amz-Expires=3600&X-Amz-SignedHeaders=host"
    f"&x-id=GetObject&X-Amz-Signature={SIGNATURE}"
)


@pytest.fixture(scope="module")
def bucket_access_log(worker_relays, tmp_path_factory):
    """Send one gateway access log of a presigned GET shaped as Envoy writes it, and return its body and path."""
    _, _, records = SIGNALS["logs"]
    transform = worker_relays["workload-collector"]["processors"][
        "transform/envoy_tenancy"
    ]
    config = {
        "receivers": {"otlp": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}}}},
        "processors": {"transform/envoy_tenancy": transform},
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                "logs": {
                    "receivers": ["otlp"],
                    "processors": ["transform/envoy_tenancy"],
                    "exporters": ["file"],
                }
            }
        },
    }
    record = {
        "authority": "files-85f17216.s3.local-1.e2e.test.local",
        "bytes_received": "0",
        "bytes_sent": "16",
        "duration": "1",
        "method": "GET",
        "path": ACCESS_LOG_PATH,
        "protocol": "HTTP/1.1",
        "request_id": "f3cbbf70-9c18-95ff-ba71-91263a447a9e",
        "response_code": "200",
        "response_duration": "1",
        "response_flags": "-",
        "route_name": "httproute/loco-system/loco-object-store/rule/0/match/0/*_s3_local-1_e2e_test_local",
        "trace_id": "2889a6a4969d24ebc6194963c02aaabd",
        "upstream_host": "10.244.0.26:9000",
    }
    payload = {
        "resourceLogs": [
            {
                "resource": {
                    "attributes": attributes(
                        {GATEWAY_LABEL: "loco", "service.name": "loco-gateway"}
                    )
                },
                "scopeLogs": [
                    {
                        "logRecords": [
                            {
                                "body": {
                                    "stringValue": f"GET {ACCESS_LOG_PATH} 200 1ms"
                                },
                                "attributes": attributes(record),
                            }
                        ]
                    }
                ],
            }
        ]
    }
    with run_collector(
        tmp_path_factory.mktemp("bucket-access-log"), config, "workload-collector"
    ) as collector:
        post_otlp(collector, "logs", payload)
        [(_, log)] = read_output(collector, records, 1)
    return log["body"]["stringValue"], flatten(log["attributes"])["path"]


def test_an_access_log_keeps_no_signed_url_credential(bucket_access_log):
    for text in bucket_access_log:
        assert SIGNATURE not in text and ACCESS_KEY not in text, text
        assert "X-Amz-Signature=REDACTED" in text, text


def test_an_access_log_body_keeps_the_rest_of_its_request_line(bucket_access_log):
    body, _ = bucket_access_log
    assert body.startswith("GET /top.txt?"), body
    assert body.endswith("&x-id=GetObject&X-Amz-Signature=REDACTED 200 1ms"), body
