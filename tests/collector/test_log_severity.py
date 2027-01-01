from helpers import chart_values, read_output, run_collector

# stderr lines without a level are errors; lines that name a level keep it.
STDERR_CASES = [
    ("Traceback (most recent call last):", "ERROR", 17),
    ('{"level":', "ERROR", 17),
    ("INFO listening on :8080", "INFO", 9),
    ('{"level":"warning","message":"low memory"}', "WARN", 13),
    ("level=debug msg=checking", "DEBUG", 5),
    ('{"level":"custom"}', "", 0),
    ("2026/10/19 12:00:00 listening on :8080", "ERROR", 17),
    ("2026/10/19 12:00:00 [notice] 1#1: start worker processes", "INFO", 9),
    ("2026/10/19 12:00:00 [warn] 1#1: conflicting server name", "WARN", 13),
    ("2026/10/19 12:00:00 [error] 7#7: *1 upstream timed out", "ERROR", 17),
    ("2026/10/19 12:00:00 [crit] 7#7: *1 open() failed", "ERROR", 17),
    ("[2026-10-19 12:00:00 +0000] [1] [INFO] Starting gunicorn 23.0.0", "INFO", 9),
    ("2026-10-19 12:00:00,356 INFO [main] [server.py:47] listening", "INFO", 9),
    ("[2026-10-19 12:00:00 +0000] [7] [ERROR] Exception in worker", "ERROR", 17),
    ("Alert: disk full", "ERROR", 17),
]


def test_collected_log_severity(tmp_path):
    transform = chart_values("loco-worker")["nodeCollector"]["config"]["processors"][
        "transform/log_fields"
    ]
    cases = [
        ('{"level":"warning","message":"low memory"}', "WARN", 13),
        ('{"severity":"error","message":"failed"}', "ERROR", 17),
        ('{"severityText":"Debug","message":"checking"}', "DEBUG", 5),
        ("2026-10-19T12:00:00Z WARNING low memory", "WARN", 13),
        ("[ERROR] request failed", "ERROR", 17),
        ("\x1b[33mWARN\x1b[0m low memory", "WARN", 13),
        ("level=warn msg=slow", "WARN", 13),
        ('time=2026-10-19T12:00:00Z level="WARN" msg=slow', "WARN", 13),
        ('  {"level":"warning"}', "WARN", 13),
        ("INFO normal", "INFO", 9),
        ("WARNING", "WARN", 13),
        ('msg="request includes level=error token"', "", 0),
        ("TRACE detail", "TRACE", 1),
        ('{"level":"critical"}', "FATAL", 21),
        ("a message mentioning warning", "", 0),
        ('{"level":', "", 0),
        ('{"level":123}', "", 0),
        ('{"level":"custom"}', "", 0),
        ('{"message":"request includes level=error token"}', "", 0),
        ('{"message":"level=warn unfinished', "", 0),
    ]
    streams = ["stdout"] * len(cases) + ["stderr"] * len(STDERR_CASES)
    cases += STDERR_CASES
    log_path = (
        tmp_path / "pods/default_fixture_00000000-0000-4000-8000-000000000001/app/0.log"
    )
    log_path.parent.mkdir(parents=True)
    log_path.write_text(
        "".join(
            f"2026-10-19T12:00:00.000000000Z {stream} F {body}\n"
            for stream, (body, _, _) in zip(streams, cases, strict=True)
        )
    )
    config = {
        "receivers": {
            "file_log": {
                "include": ["/data/pods/*/*/*.log"],
                "include_file_path": True,
                "start_at": "beginning",
                "operators": [{"id": "container-parser", "type": "container"}],
            }
        },
        "processors": {"transform/log_fields": transform},
        "exporters": {"file": {"path": "/data/output.json", "flush_interval": "100ms"}},
        "service": {
            "pipelines": {
                "logs": {
                    "receivers": ["file_log"],
                    "processors": ["transform/log_fields"],
                    "exporters": ["file"],
                }
            }
        },
    }
    with run_collector(tmp_path, config, "node-collector-agent") as collector:
        received = read_output(
            collector,
            lambda document: [
                record
                for resource in document["resourceLogs"]
                for scope in resource["scopeLogs"]
                for record in scope["logRecords"]
            ],
            len(cases),
        )
    for record, (body, severity, number) in zip(received, cases, strict=True):
        assert record["body"]["stringValue"] == body
        assert record.get("severityText", "") == severity, record
        assert record.get("severityNumber", 0) == number, record
