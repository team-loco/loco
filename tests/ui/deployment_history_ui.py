import argparse
import json
import re
import time
import uuid
from datetime import UTC, datetime
from pathlib import Path
from urllib.parse import parse_qs, urlparse

from harness import (
    call,
    evidence,
    expect_rpc,
    load_state,
    open_page,
    repo,
    session,
    sql,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Exercise deployment history against an isolated production API and database"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/deployment-history"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)


started = time.monotonic()
state = load_state(
    args, "deployment-history", "tests/ui/fixtures/deployment-history/scenario.json"
)
boot_seconds = time.monotonic() - started
workspace_id = state["workspaces"]["acme/shared"]

BUILD_DIGEST = "sha256:" + "7c41e9b2" * 8
APP_DOMAIN = "apps.e2e.test"
BUILD_LOG = [
    ("LOG_LEVEL_INFO", "#1 [internal] load build definition from Dockerfile"),
    ("LOG_LEVEL_ERROR", "Pilot build step failed"),
]


def fixture():
    existing = state.get("deployment_history")
    if existing is not None:
        return existing
    environments = call(
        state,
        "loco.environment.v1.EnvironmentService/ListEnvironments",
        {"workspaceId": workspace_id},
    )["environments"]
    production = next(env["id"] for env in environments if env["slug"] == "production")
    staging = call(
        state,
        "loco.environment.v1.EnvironmentService/CreateEnvironment",
        {
            "workspaceId": workspace_id,
            "name": "staging",
        },
    )["environmentId"]
    clusters = [
        evidence.seed_cluster(
            state,
            region,
            name="browser-pilot",
            domains=[APP_DOMAIN] if index == 0 else [],
        )
        for index, region in enumerate(("us-ca-1", "us-va-1", "us-ca-1"))
    ]
    release_ids = [str(uuid.uuid7()) for _ in range(221)]
    release_ids[:2] = [
        "019ab668-1111-7000-8000-000011112222",
        "019ab668-1112-7000-8000-000033334444",
    ]
    staging_release = str(uuid.uuid4())
    builds = {
        name: str(uuid.uuid4())
        for name in ("awaiting", "running", "deployed", "failed", "canceled", "older")
    }

    def runtime(image, regions, replicas=1, build=None):
        return {
            "platform": "linux/amd64",
            "observability": {"injectOtel": True},
            "build": build or {"type": "image", "image": image},
            "port": 8080,
            "regions": {
                region: {
                    "cpu": "100m",
                    "memory": "128Mi",
                    "minReplicas": replicas,
                    "maxReplicas": replicas,
                }
                for region in regions
            },
        }

    releases = []
    for index, deployment in enumerate(release_ids, 1):
        region = "us-va-1" if index == len(release_ids) else "us-ca-1"
        active = index in (1, len(release_ids))
        image = f"example.invalid/browser-pilot:release-{index:03}"
        if index in (1, 2):
            image += f"@sha256:{index:02x}" + "a" * 300
        build = None
        if index == 2:
            build = {
                "type": "dockerfile",
                "image": image,
                "buildId": builds["deployed"],
            }
        releases.append(
            {
                "id": deployment,
                "placements": {
                    region: {
                        "cluster": clusters[1] if region == "us-va-1" else clusters[0]
                    }
                },
                "environment": "production",
                "status": "running" if active else "superseded",
                "live": active,
                "method": "cli",
                "age": f"{index} minutes",
                "spec": runtime(image, [region], build=build),
            }
        )
    releases.append(
        {
            "id": staging_release,
            "placements": {"us-ca-1": {"cluster": clusters[2]}},
            "environment": "staging",
            "method": "cli",
            "spec": runtime(
                "example.invalid/browser-pilot:staging-current", ["us-ca-1"], 2
            ),
        }
    )
    service = {
        "routing": {"port": 8080},
        "regions": {
            region: {
                "enabled": True,
                "cpu": "100m",
                "memory": "128Mi",
                "minReplicas": 1,
                "maxReplicas": 1,
            }
            for region in ("us-ca-1", "us-va-1")
        },
    }
    seeded = evidence.seed_resources(
        state,
        [
            {
                "workspace": "acme/shared",
                "name": "history-pilot",
                "service": service,
                "deployments": releases,
            },
            {
                "workspace": "acme/shared",
                "name": "edge-pilot",
                "service": service,
                "deployments": [
                    {
                        "placements": {
                            "us-ca-1": {"cluster": clusters[0]},
                            "us-va-1": {"cluster": clusters[1]},
                        },
                        "environment": "production",
                        "method": "cli",
                        "spec": runtime(
                            "example.invalid/edge-pilot:1.0.0",
                            ("us-ca-1", "us-va-1"),
                        ),
                    }
                ],
            },
        ],
    )
    resource = seeded["acme/shared/history-pilot"]
    edge = seeded["acme/shared/edge-pilot"]
    rows = [
        f"INSERT INTO resource_domains (resource_id,environment_id,domain,domain_source,subdomain_label,app_domain,is_primary) VALUES ('{edge}','{production}','edge.{APP_DOMAIN}','app','edge','{APP_DOMAIN}',true);",
        f"INSERT INTO user_scopes (user_id,scope,entity_type,entity_id) VALUES ('{state['users']['resource_reader']['id']}','read','resource','{resource}');",
    ]
    owner_id = state["users"]["owner"]["id"]
    build_audit = str(uuid.uuid4())
    rows.append(
        evidence.user_audit_sql(build_audit, owner_id, "cli_session", "build.requested")
    )
    build_rows = (
        ("awaiting", "awaiting_upload", ""),
        ("running", "running", ""),
        ("deployed", "succeeded", ""),
        ("failed", "failed", "RUN go build ./cmd/api exited with code 1"),
        ("canceled", "canceled", "canceled"),
        ("older", "succeeded", ""),
    )
    for minutes, (name, status, message) in enumerate(build_rows, 1):
        if minutes >= 4:
            minutes += 2 * 24 * 60
        digest = f"'{BUILD_DIGEST}'" if status == "succeeded" else "NULL"
        started = (
            "NULL"
            if status == "awaiting_upload"
            else f"NOW()-INTERVAL '{minutes} minutes'"
        )
        finished = (
            f"NOW()-INTERVAL '{minutes} minutes'+INTERVAL '108 seconds'"
            if status in ("succeeded", "failed", "canceled")
            else "NULL"
        )
        rows.append(
            f"INSERT INTO builds (origin_environment_id, platform, id,resource_id,status,source_type,source_key,source_size,dockerfile_path,context,image_repository,image_digest,message,requested_by_audit_id,created_at,started_at,finished_at) VALUES ('{production}', 'linux/amd64', '{builds[name]}','{resource}','{status}','upload','pilot/{builds[name]}',1024,'Dockerfile','.','example.invalid/browser-pilot',{digest},'{message}','{build_audit}',NOW()-INTERVAL '{minutes} minutes',{started},{finished});"
        )
    rows.append(f"UPDATE deployments SET started_at=NULL WHERE id='{release_ids[3]}';")
    rows.append(
        f"UPDATE deployments SET commit_sha='{'7c41e9a'.ljust(40, '0')}', commit_dirty=true WHERE id='{release_ids[0]}';"
    )
    rows.append(
        f"UPDATE deployments SET commit_sha='{'b2c3d4e'.ljust(40, '0')}' WHERE id='{release_ids[1]}';"
    )
    rows.append(
        f"UPDATE builds SET git_commit_message='Add the release checklist' WHERE id='{builds['deployed']}';"
    )
    sql(state, "BEGIN;" + "\n".join(rows) + "COMMIT;")
    data = {
        "resource": resource,
        "edge": edge,
        "production": production,
        "staging": staging,
        "releases": release_ids,
        "staging_release": staging_release,
        "builds": builds,
    }
    state["deployment_history"] = data
    evidence.write_json(Path(args.state), state)
    return data


data = fixture()
first_page = call(
    state,
    "loco.deployment.v1.DeploymentService/ListDeployments",
    {
        "resourceId": data["resource"],
        "environmentId": data["production"],
        "pageSize": 200,
    },
)
assert len(first_page["deployments"]) == 200 and first_page["nextPageToken"]
assert data["releases"][-1] not in [row["id"] for row in first_page["deployments"]]
older = call(
    state,
    "loco.deployment.v1.DeploymentService/ListDeployments",
    {
        "resourceId": data["resource"],
        "environmentId": data["production"],
        "pageSize": 200,
        "pageToken": first_page["nextPageToken"],
    },
)
assert len(older["deployments"]) == 21 and not older.get("nextPageToken")
assert call(
    state,
    "loco.deployment.v1.DeploymentService/GetDeployment",
    {"deploymentId": data["releases"][-1]},
)["deployment"]["spec"]["service"]["build"]["image"].endswith("release-221")
org_id = state["orgs"]["acme"]["id"]
base = f"/org/{org_id}/wks/{workspace_id}"
results = []
with session(out) as browser:
    sql(
        state,
        f"UPDATE cluster_heartbeats SET last_heartbeat=NOW() WHERE cluster_id IN (SELECT dp.cluster_id FROM deployment_placements dp JOIN deployments d ON d.id=dp.deployment_id WHERE d.resource_id='{data['resource']}');",
    )
    sql(
        state,
        f"UPDATE builds SET status='awaiting_upload', message='', finished_at=NULL WHERE id='{data['builds']['awaiting']}';",
    )
    context, page, errors = open_page(browser, state=state)
    context.set_default_timeout(evidence.STEP_TIMEOUT_MS)
    requests = []

    def record_deployment_request(request):
        method = request.url.rsplit("/", 1)[-1]
        if ".DeploymentService/" in request.url and method in (
            "GetDeployment",
            "ListDeployments",
            "QueryDeploymentBuckets",
        ):
            requests.append({"method": method, "body": request.post_data_json})

    page.on("request", record_deployment_request)
    log_queries = []

    def build_logs(route):
        log_queries.append(route.request.post_data_json)
        entries = [
            {
                "timestamp": f"2026-01-01T00:00:0{index}Z",
                "level": level,
                "body": text,
            }
            for index, (level, text) in enumerate(BUILD_LOG)
        ]
        route.fulfill(json={"entries": entries})

    context.route("**/loco.observability.v1.ObservabilityService/QueryLogs", build_logs)
    failed = []
    holding = []
    held = []
    seen_tokens = set()

    def history(route):
        body = route.request.post_data_json
        token = body.get("pageToken")
        # Only a page not requested before is held, so a poll of a shown page passes.
        if token and holding and token not in seen_tokens:
            seen_tokens.add(token)
            held.append(route)
        elif token and not failed:
            failed.append(body)
            route.fulfill(
                status=503,
                json={"code": "unavailable", "message": "Pilot page failure"},
            )
        else:
            seen_tokens.add(token)
            route.continue_()

    context.route("**/loco.deployment.v1.DeploymentService/ListDeployments", history)
    page.goto(
        state["ui_url"] + base + "/resource/" + data["resource"] + "?env=production"
    )
    section = page.get_by_role("tab", name=re.compile(r"^Deployments")).locator(
        "xpath=ancestor::section[1]"
    )
    expect(section.get_by_text("1–10 of 221", exact=False)).to_be_visible()
    expect(
        section.get_by_role("tab", name=re.compile(r"^Deployments$"))
    ).to_be_visible()
    # Requests with startTime list the chart window's deployments; the rest page the history.
    history_requests = [
        request["body"]
        for request in requests
        if request["method"] == "ListDeployments"
        and request["body"].get("resourceId") == data["resource"]
        and "startTime" not in request["body"]
    ]
    assert history_requests and all(
        body.get("pageSize") in (1, 10) and not body.get("pageToken")
        for body in history_requests
    ), history_requests
    expect(
        section.get_by_role(
            "button",
            name=f"View spec of {data['releases'][0][-8:]}",
            exact=True,
        )
    ).to_be_visible()
    expect(
        section.get_by_role("columnheader", name="Deployed by", exact=True)
    ).to_be_visible()
    deployments = section.get_by_role("tabpanel", name=re.compile(r"^Deployments"))
    expect(
        deployments.get_by_role("columnheader", name="Started", exact=True)
    ).to_be_visible()
    expect(
        deployments.get_by_role("columnheader", name="Duration", exact=True)
    ).to_be_visible()
    expect(deployments.get_by_role("columnheader", name="Message")).to_have_count(0)
    expect(section.get_by_text("CLI", exact=True).first).to_be_visible()
    # The columns menu adds the columns the table hides until asked.
    section.get_by_role("button", name="Add a column", exact=True).click()
    page.get_by_role("menuitemcheckbox", name="Message", exact=True).click()
    page.keyboard.press("Escape")
    expect(page.get_by_role("menu")).to_have_count(0)
    expect(
        deployments.get_by_role("cell", name="Add the release checklist", exact=True)
    ).to_be_visible()
    expect(section.get_by_role("columnheader", name="Spec", exact=True)).to_be_visible()
    section.get_by_role(
        "button",
        name=f"Actions for {data['releases'][1][-8:]}",
        exact=True,
    ).click()
    expect(page.get_by_role("menu")).to_be_focused()
    expect(page.get_by_role("menuitem", name="View spec", exact=True)).to_have_count(0)
    page.keyboard.press("Escape")
    expect(page.get_by_role("menu")).to_have_count(0)
    section.get_by_role(
        "button",
        name=f"View spec of {data['releases'][1][-8:]}",
        exact=True,
    ).click()
    spec_dialog = page.get_by_role(
        "dialog", name="history-pilot deployment spec", exact=True
    )
    older = data["releases"][1][-8:]
    expect(
        spec_dialog.get_by_role("button", name="Deployment", exact=True)
    ).to_contain_text(older)
    expect(
        spec_dialog.get_by_role("button", name="Download spec", exact=True)
    ).to_have_attribute("title", f"Download deployment-{older}.yaml")
    scroller = spec_dialog.locator('[data-slot="spec-body"]')
    # The dialog scales in; measure once its opening animation has finished.
    spec_dialog.evaluate(
        "node => Promise.allSettled(node.getAnimations({subtree: true}).map(animation => animation.finished))"
    )
    title_bar = spec_dialog.get_by_role("heading").locator("..").bounding_box()
    assert abs(scroller.bounding_box()["y"] - title_bar["y"] - title_bar["height"]) <= 2
    for name in ("Wrap lines", "Copy spec"):
        control = spec_dialog.get_by_role("button", name=name, exact=True)
        expect(control).to_be_visible()
        assert control.inner_text() == ""
        box = control.bounding_box()
        code_box = scroller.bounding_box()
        assert code_box["y"] <= box["y"] < code_box["y"] + code_box["height"]
    wrap = spec_dialog.get_by_role("button", name="Wrap lines", exact=True)
    line = spec_dialog.locator(".sh__line").first
    expect(wrap).to_have_attribute("aria-pressed", "true")
    expect(line).to_have_css("white-space", "pre-wrap")
    sizes = "e => [e.scrollWidth, e.clientWidth]"
    scroll_width, client_width = scroller.evaluate(sizes)
    assert scroll_width == client_width, (scroll_width, client_width)
    wrap.click()
    expect(wrap).to_have_attribute("aria-pressed", "false")
    expect(line).to_have_css("white-space", "pre")
    scroll_width, client_width = scroller.evaluate(sizes)
    assert scroll_width > client_width, (scroll_width, client_width)
    wrap.click()
    expect(line).to_have_css("white-space", "pre-wrap")
    spec_dialog.get_by_role("button", name="Close", exact=True).click()
    expect(spec_dialog).to_have_count(0)
    spec_link = section.get_by_role(
        "button",
        name=f"View spec of {data['releases'][0][-8:]}",
        exact=True,
    )
    desktop = page.viewport_size
    page.set_viewport_size({"width": 390, "height": 844})
    spec_link.scroll_into_view_if_needed()
    expect(spec_link).to_be_visible()
    spec_link.click()
    expect(spec_dialog).to_be_visible()
    page.keyboard.press("Escape")
    expect(spec_dialog).to_have_count(0)
    page.set_viewport_size(desktop)
    spec_link.click()
    for index, deployment_id in enumerate(data["releases"][:2]):
        picker = spec_dialog.get_by_role("button", name="Deployment", exact=True)
        if index:
            picker.click()
            page.get_by_role(
                "menuitemradio", name=re.compile(deployment_id[-8:])
            ).click()
            page.keyboard.press("Escape")
        expect(picker).to_have_text(re.compile(rf"^{deployment_id[-8:]} \([^)]+\)$"))
        with page.expect_download() as download:
            spec_dialog.get_by_role("button", name="Download spec", exact=True).click()
        assert (
            download.value.suggested_filename == f"deployment-{deployment_id[-8:]}.yaml"
        )
    spec_dialog.get_by_role("button", name="Compare with…", exact=True).click()
    expect(
        spec_dialog.get_by_role("button", name="Compare with", exact=True)
    ).to_have_text(re.compile(r"^[a-z0-9]{8} \([^)]+\)$"))
    long_cells = scroller.locator("span", has_text="sha256")
    expect(long_cells).to_have_count(2)
    pane_edges = """(scroller) => {
        const box = scroller.getBoundingClientRect();
        return [...scroller.querySelectorAll("span")]
            .filter((s) => s.textContent.includes("sha256"))
            .map((s) => s.getBoundingClientRect().right - box.right);
    }"""
    scroll_width, client_width = scroller.evaluate(sizes)
    assert scroll_width == client_width, (scroll_width, client_width)
    assert all(edge <= 1 for edge in scroller.evaluate(pane_edges))
    wrap.click()
    scroll_width, client_width = scroller.evaluate(sizes)
    assert scroll_width > client_width, (scroll_width, client_width)
    assert all(edge > 1 for edge in scroller.evaluate(pane_edges))
    wrap.click()
    skipped = spec_dialog.locator('[data-slot="skipped-rows"]')
    expect(skipped).to_have_count(0)
    spec_dialog.get_by_role("button", name="Diff only", exact=True).click()
    expect(skipped.first).to_be_visible()
    spec_dialog.get_by_role("button", name="Stop comparing", exact=True).click()
    picker.click()
    expect(
        page.get_by_role("menuitemradio", name=re.compile(data["releases"][3][-8:]))
    ).to_have_text(re.compile(r"^[a-z0-9]{8} \([^)]+\)$"))
    expect(
        page.get_by_role("menuitemradio", name=re.compile(data["releases"][0][-8:]))
    ).to_have_text(re.compile(r"^[a-z0-9]{8} \([^)]+\)running$"))
    page.keyboard.press("Escape")
    page.keyboard.press("Escape")
    expect(
        section.get_by_role("columnheader", name="Deployment ID", exact=True)
    ).to_be_visible()
    page.get_by_role("button", name="More actions", exact=True).click()
    page.get_by_role("menuitem", name="Restart", exact=True).click()
    redeploy_dialog = page.get_by_role("dialog", name="Restart history-pilot")
    expect(
        redeploy_dialog.get_by_text("Picks up changed secrets.", exact=False)
    ).to_be_visible()
    redeploy_dialog.get_by_role("button", name="Cancel", exact=True).click()
    page.get_by_role("button", name="More actions", exact=True).click()
    expect(
        page.get_by_role("menuitem", name="Delete resource", exact=True)
    ).to_be_enabled()
    page.keyboard.press("Escape")
    assert any(
        request["method"] == "QueryDeploymentBuckets"
        and request["body"].get("resourceIds") == [data["resource"]]
        for request in requests
    ), requests
    section.get_by_role("button", name="50", exact=True).click()
    # The pager ignores Next until the 50-row page replaces the 10-row one.
    expect(section.get_by_text("1–50 of 221", exact=False)).to_be_visible()
    next_button = section.get_by_role("button", name="Next page", exact=True)
    next_button.click()
    section.get_by_text("Pilot page failure", exact=False).wait_for()
    assert len(failed) == 1
    section.get_by_role("button", name="Previous page", exact=True).click()
    expect(section.get_by_text("1–50 of 221", exact=False)).to_be_visible()
    next_button.focus()
    page.keyboard.press("Enter")
    expect(section.get_by_text("51–100 of 221", exact=False)).to_be_visible()
    expect(
        section.get_by_role(
            "button",
            name=f"View spec of {data['releases'][50][-8:]}",
            exact=True,
        )
    ).to_be_visible()
    expect(section.get_by_text("Pilot page failure", exact=False)).to_have_count(0)
    # While the next page loads, the previous rows stay and the label keeps naming them.
    holding.append(True)
    next_button.click()
    for _ in range(200):
        if held:
            break
        page.wait_for_timeout(50)
    assert held, "the next page was never requested"
    holding.clear()
    expect(section.get_by_text("51–100 of 221", exact=False)).to_be_visible()
    expect(section.get_by_text("Page 2", exact=True)).to_be_visible()
    expect(
        section.get_by_role(
            "button",
            name=f"View spec of {data['releases'][50][-8:]}",
            exact=True,
        )
    ).to_be_visible()
    held.pop().continue_()
    expect(section.get_by_text("101–150 of 221", exact=False)).to_be_visible()
    expect(section.get_by_text("Page 3", exact=True)).to_be_visible()
    expect(
        section.get_by_role(
            "button",
            name=f"View spec of {data['releases'][100][-8:]}",
            exact=True,
        )
    ).to_be_visible()
    next_button.click()
    expect(section.get_by_text("151–200 of 221", exact=False)).to_be_visible()
    expect(
        section.get_by_role(
            "button",
            name=f"View spec of {data['releases'][150][-8:]}",
            exact=True,
        )
    ).to_be_visible()
    next_button.click()
    expect(section.get_by_text("201–221 of 221", exact=False)).to_be_visible()
    expect(
        section.get_by_role(
            "button",
            name=f"View spec of {data['releases'][220][-8:]}",
            exact=True,
        )
    ).to_be_visible()
    expect(next_button).to_be_disabled()
    older_requests = [
        request["body"]
        for request in requests
        if request["method"] == "ListDeployments" and request["body"].get("pageToken")
    ]
    assert older_requests[:2] == [failed[0], failed[0]], older_requests
    assert all(body["pageSize"] == 50 for body in older_requests), older_requests
    assert len({body["pageToken"] for body in older_requests}) == 4, older_requests
    environment_switcher = page.get_by_title("Switch environment", exact=True)
    environment_switcher.click()
    page.get_by_role("menuitem", name="staging", exact=True).click()
    expect(page).to_have_url(re.compile(r"[?&]env=staging"))
    expect(
        section.get_by_role(
            "button",
            name=f"View spec of {data['staging_release'][-8:]}",
            exact=True,
        )
    ).to_be_visible()
    expect(section.get_by_text("1–1 of 1", exact=False)).to_be_visible()
    expect(section.get_by_text("Page 1", exact=True)).to_be_visible()
    expect(section.get_by_role("button", name="Next page", exact=True)).to_be_disabled()
    assert not section.get_by_role(
        "button",
        name=f"View spec of {data['releases'][220][-8:]}",
        exact=True,
    ).count()
    assert any(
        request["method"] == "ListDeployments"
        and request["body"].get("environmentId") == data["staging"]
        and not request["body"].get("pageToken")
        for request in requests
    )
    expect(next_button).to_be_disabled()
    environment_switcher.click()
    page.get_by_role("menuitem", name="production", exact=True).click()
    expect(
        section.get_by_role(
            "button",
            name=f"View spec of {data['releases'][0][-8:]}",
            exact=True,
        )
    ).to_be_visible()
    expect(
        section.get_by_role(
            "button",
            name=f"View spec of {data['releases'][150][-8:]}",
            exact=True,
        )
    ).to_have_count(0)
    builds = data["builds"]
    section.get_by_role(
        "button", name=f"Build {builds['deployed'][-8:]}", exact=True
    ).click()
    expect(page).to_have_url(re.compile(r"[?&]hist=builds"))
    expect(section.get_by_role("tab", name=re.compile(r"^Builds$"))).to_have_attribute(
        "aria-selected", "true"
    )
    expect(section.get_by_text("1–5 of 6", exact=False)).to_be_visible()
    expect(
        section.get_by_role(
            "button", name=f"Hide build {builds['deployed'][-8:]}", exact=True
        )
    ).to_be_visible()
    expect(section.get_by_text("Olivia Owner", exact=True).first).to_be_visible()
    expect(section.get_by_text(BUILD_DIGEST[:19], exact=True).first).to_be_visible()
    assert any(
        request["method"] == "ListDeployments"
        and request["body"].get("buildId") == builds["deployed"]
        and request["body"].get("pageSize") == 1
        for request in requests
    ), requests
    section.get_by_role("button", name="Deployment release-002", exact=True).click()
    expect(page).not_to_have_url(re.compile(r"[?&]hist=builds"))
    expect(
        section.get_by_role("button", name="Clear build filter", exact=True)
    ).to_be_visible()
    expect(
        section.get_by_role(
            "button",
            name=f"Actions for {data['releases'][1][-8:]}",
            exact=True,
        )
    ).to_be_visible()
    expect(
        section.get_by_role(
            "button",
            name=f"View spec of {data['releases'][0][-8:]}",
            exact=True,
        )
    ).to_have_count(0)
    section.get_by_role("button", name="Clear build filter", exact=True).click()
    section.get_by_role("tab", name=re.compile(r"^Builds")).click()
    expect(page).to_have_url(re.compile(r"[?&]hist=builds"))
    expect(
        section.get_by_role("tabpanel", name=re.compile(r"^Builds")).get_by_role(
            "columnheader", name="Time", exact=True
        )
    ).to_be_visible()
    expect(
        section.get_by_role("tabpanel", name=re.compile(r"^Builds"))
        .get_by_text("CLI", exact=True)
        .first
    ).to_be_visible()
    expect(section.get_by_text(re.compile(r"^\S.*, CLI$")).first).to_be_visible()
    build_actions = section.get_by_role(
        "button", name=f"Actions for build {builds['deployed'][-8:]}", exact=True
    )
    build_actions.evaluate(
        "node => node.scrollIntoView({ block: 'center', behavior: 'instant' })"
    )
    build_actions.click()
    page.get_by_role(
        "menuitem", name="Deployments using this build", exact=True
    ).click()
    expect(
        section.get_by_role("button", name="Clear build filter", exact=True)
    ).to_be_visible()
    section.get_by_role("button", name="Clear build filter", exact=True).click()
    section.get_by_role("tab", name=re.compile(r"^Builds")).click()
    section.get_by_role(
        "button", name=f"Hide build {builds['deployed'][-8:]}", exact=True
    ).click()
    section.get_by_role(
        "button", name=f"Show build {builds['failed'][-8:]}", exact=True
    ).click()
    expect(
        section.get_by_text("RUN go build ./cmd/api exited with code 1", exact=True)
    ).to_be_visible()
    expect(section.get_by_text(BUILD_LOG[1][1], exact=True)).to_be_visible()
    expect(
        section.get_by_role("link", name="Open in Logs", exact=True)
    ).to_have_attribute("href", re.compile(f"q=@build:{builds['failed']}"))
    historical_link = section.get_by_role("link", name="Open in Logs", exact=True)
    bounds = parse_qs(urlparse(historical_link.get_attribute("href")).query)
    assert "range" not in bounds and "from" in bounds and "to" in bounds, bounds
    assert (
        int(bounds["to"][0]) < datetime.now(UTC).timestamp() * 1000 - 24 * 60 * 60_000
    ), bounds
    assert int(bounds["from"][0]) < int(bounds["to"][0]), bounds

    log_requests = [
        body
        for body in log_queries
        if body.get("query") == f"@build:{builds['failed']}"
    ]
    assert (
        log_requests
        and not log_requests[0].get("environmentId")
        and log_requests[0].get("order") == "LOG_ORDER_OLDEST_FIRST"
    ), log_queries
    expect(
        section.get_by_role("button", name="Cancel build", exact=True)
    ).to_have_count(0)
    section.get_by_role(
        "button", name=f"Actions for build {builds['failed'][-8:]}", exact=True
    ).click()
    expect(
        page.get_by_role("menuitem", name="Build logs", exact=True)
    ).to_have_attribute("href", re.compile(f"q=@build:{builds['failed']}"))
    expect(page.get_by_role("menuitem", name="Cancel build", exact=True)).to_have_count(
        0
    )
    page.keyboard.press("Escape")
    section.get_by_role(
        "button", name=f"Actions for build {builds['awaiting'][-8:]}", exact=True
    ).click()
    page.get_by_role("menuitem", name="Cancel build", exact=True).click()
    keep = page.get_by_role("alertdialog", name=re.compile(r"^Cancel build"))
    keep.get_by_role("button", name="Keep building", exact=True).click()
    expect(keep).to_have_count(0)
    section.get_by_role(
        "button", name=f"Show build {builds['awaiting'][-8:]}", exact=True
    ).click()
    expect(
        section.get_by_text("Waiting for the CLI to upload source.", exact=True)
    ).to_be_visible()
    section.get_by_role("button", name="Cancel build", exact=True).click()
    page.get_by_role("alertdialog").get_by_role(
        "button", name="Cancel build", exact=True
    ).click()
    expect(
        page.get_by_text(f"Canceled build {builds['awaiting'][-8:]}", exact=True)
    ).to_be_visible(timeout=evidence.STEP_TIMEOUT_MS)
    expect(
        section.get_by_role("button", name="Cancel build", exact=True)
    ).to_have_count(0)
    expect(section.get_by_text("canceled", exact=True).first).to_be_visible()
    with expect_rpc(
        page, "ListBuilds", lambda body: bool(body.get("pageToken"))
    ) as older:
        section.get_by_role("button", name="Older builds", exact=True).click()
    assert older.value.request.post_data_json["pageSize"] == 5
    expect(section.get_by_text("6–6 of 6", exact=False)).to_be_visible()
    expect(section.get_by_text("Page 2", exact=True)).to_be_visible()
    expect(
        section.get_by_role(
            "button", name=f"Show build {builds['older'][-8:]}", exact=True
        )
    ).to_be_visible()
    expect(page).to_have_url(re.compile(r"[?&]builds="))
    section.get_by_role("button", name="Newer builds", exact=True).click()
    expect(section.get_by_text("1–5 of 6", exact=False)).to_be_visible()
    # Reuse the existing deployment's build from a different initiating environment.
    sql(
        state,
        f"UPDATE builds SET origin_environment_id='{data['staging']}' WHERE id='{builds['deployed']}';"
        f"UPDATE builds SET origin_environment_id=NULL WHERE id='{builds['older']}';",
    )
    page.goto(
        state["ui_url"] + base + "/resource/" + data["resource"] + "?env=production"
    )
    section.get_by_role("tab", name=re.compile(r"^Builds")).click()
    expect(section.get_by_role("tab", name=re.compile(r"^Builds$"))).to_be_visible()
    expect(
        section.get_by_role("button", name=f"Show build {builds['deployed'][-8:]}")
    ).to_have_count(0)
    expect(
        section.get_by_role("button", name=f"Show build {builds['older'][-8:]}")
    ).to_have_count(0)
    section.get_by_role("tab", name=re.compile(r"^Deployments")).click()
    section.get_by_role(
        "button",
        name=f"Actions for {data['releases'][1][-8:]}",
        exact=True,
    ).click()
    expect(
        page.get_by_role("menuitem", name="Roll back to this", exact=True)
    ).to_be_visible()
    page.keyboard.press("Escape")
    source_link = section.get_by_role(
        "button", name=f"Build {builds['deployed'][-8:]}", exact=True
    )
    source_link.click()
    detail = page.get_by_role(
        "dialog", name=f"Build {builds['deployed'][-8:]}", exact=True
    )
    expect(detail.get_by_text("Origin environment", exact=True)).to_be_visible()
    expect(detail.get_by_text("staging", exact=True)).to_be_visible()
    expect(detail.get_by_text(BUILD_LOG[0][1], exact=True)).to_be_visible()
    expect(
        detail.get_by_role("link", name="Open in Logs", exact=True)
    ).to_have_attribute("href", re.compile(f"q=@build:{builds['deployed']}"))
    page.keyboard.press("Escape")
    expect(source_link).to_be_focused()
    page.get_by_title("Switch environment", exact=True).click()
    page.get_by_role("menuitem", name="staging", exact=True).click()
    section.get_by_role("tab", name=re.compile(r"^Builds")).click()
    expect(section.get_by_role("tab", name=re.compile(r"^Builds$"))).to_be_visible()
    section.get_by_role(
        "button", name=f"Show build {builds['deployed'][-8:]}", exact=True
    ).click()
    expect(section.get_by_text("staging", exact=True)).to_be_visible()
    page.goto(
        state["ui_url"]
        + base
        + "/resources?env=staging&cols=env-production,env-staging,size,replicas"
    )
    pilot_row = page.get_by_role("row").filter(
        has=page.get_by_role("link", name="history-pilot", exact=True)
    )
    expect(pilot_row).to_be_visible()
    headers = page.get_by_role("columnheader").all_inner_texts()
    expect(pilot_row.get_by_role("cell").nth(headers.index("Replicas"))).to_have_text(
        "2"
    )
    page.goto(state["ui_url"] + base + "/resources?env=production")
    page.get_by_role("button", name="Region: All regions", exact=True).click()
    region = page.get_by_role("menuitemradio", name=re.compile(r"^us-va-1"))
    region.click()
    expect(region).to_have_attribute("aria-checked", "true")
    expect(region.locator("svg")).to_be_visible()
    page.keyboard.press("Escape")
    page.get_by_role("button", name="Actions for history-pilot", exact=True).click()
    page.get_by_role("menuitem", name="Delete", exact=True).click()
    row_confirm = page.get_by_role("alertdialog", name="Delete history-pilot?")
    expect(
        row_confirm.get_by_text(
            "It is running. Deleting it stops its compute", exact=False
        )
    ).to_be_visible()
    expect(
        row_confirm.get_by_role("button", name="Delete", exact=True)
    ).to_be_disabled()
    row_confirm.get_by_role("textbox").fill("history-pilot")
    expect(row_confirm.get_by_role("button", name="Delete", exact=True)).to_be_enabled()
    row_confirm.get_by_role("button", name="Cancel", exact=True).click()
    page.goto(state["ui_url"] + base + "?env=production")
    expect(page.get_by_role("group", name=re.compile(r"^Allocated: "))).to_be_visible()
    page.get_by_role("button", name="Actions for history-pilot", exact=True).click()
    expect(
        page.get_by_role("menuitem", name=re.compile(r"^Roll back\s*to "))
    ).to_be_enabled()
    expect(
        page.get_by_role("menuitem", name=re.compile(r"^Restart\s*\d+ replicas?$"))
    ).to_be_enabled()
    page.get_by_role("menuitem", name=re.compile(r"^Roll back")).click()
    rollback_dialog = page.get_by_role(
        "dialog", name="Roll back history-pilot", exact=True
    )
    summary = rollback_dialog.get_by_text(
        re.compile(r"^(\d+ changes?, \d+ unchanged|No spec changes, \d+ settings)$")
    )
    expect(summary).to_be_visible()
    rollback_dialog.get_by_role("button", name="Show everything", exact=True).click()
    expect(
        rollback_dialog.get_by_role("rowheader", name="image", exact=True)
    ).to_be_visible()
    expect(
        rollback_dialog.get_by_role("button", name="Only changes", exact=True)
    ).to_be_visible()
    page.keyboard.press("Escape")
    page.goto(
        state["ui_url"]
        + base
        + "/resource/"
        + data["edge"]
        + "?env=production&tab=settings"
    )
    networking = page.get_by_role("region", name="Networking")
    networking.get_by_role("textbox", name="Subdomain", exact=True).fill("edge-v2")
    expect(
        networking.get_by_text(
            "No app domain is served in every region of edge-pilot",
            exact=True,
        )
    ).to_be_visible()
    expect(networking.get_by_role("button", name="Add", exact=True)).to_be_disabled()
    page.goto(state["ui_url"] + base + "/settings?scope=workspace")
    owner_name = page.get_by_placeholder("storefront", exact=True)
    expect(owner_name).to_be_enabled()
    owner_name.fill("shared-edited")
    expect(page.get_by_role("button", name="Save", exact=True)).to_be_visible()
    page.get_by_role("button", name="Discard", exact=True).click()
    member_context, member_page, member_errors = open_page(
        browser, "member", state=state
    )
    member_page.goto(state["ui_url"] + base + "/settings?scope=workspace")
    expect(member_page.get_by_placeholder("storefront", exact=True)).to_be_disabled()
    expect(member_page.get_by_role("button", name="Save", exact=True)).to_have_count(0)
    member_context.tracing.stop()
    member_context.close()
    errors.extend(member_errors)
    reader_context, reader_page, reader_errors = open_page(
        browser, "resource_reader", state=state
    )
    denied = []
    reader_page.on(
        "response",
        lambda response: (
            denied.append(response.url) if response.status == 403 else None
        ),
    )
    reader_page.goto(
        state["ui_url"] + base + "/resource/" + data["resource"] + "?env=production"
    )
    reader_section = reader_page.get_by_role(
        "tab", name=re.compile(r"^Deployments")
    ).locator("xpath=ancestor::section[1]")
    expect(
        reader_section.get_by_role(
            "button",
            name=f"View spec of {data['releases'][0][-8:]}",
            exact=True,
        )
    ).to_be_visible()
    expect(
        reader_section.get_by_role(
            "button",
            name=f"Actions for {data['releases'][0][-8:]}",
            exact=True,
        )
    ).to_have_count(0)
    expect(reader_page.get_by_text("Not deployed yet", exact=True)).to_have_count(0)
    reader_section.get_by_role(
        "button",
        name=f"Actions for {data['releases'][1][-8:]}",
        exact=True,
    ).click()
    expect(
        reader_page.get_by_role(
            "menuitem", name="Compare spec with current", exact=True
        )
    ).to_be_visible()
    expect(
        reader_page.get_by_role("menuitem", name="View spec", exact=True)
    ).to_have_count(0)
    expect(
        reader_page.get_by_role("menuitem", name="Roll back to this", exact=True)
    ).to_have_count(0)
    reader_page.keyboard.press("Escape")
    reader_page.get_by_role("button", name="More actions", exact=True).click()
    restart = reader_page.get_by_role("menuitem", name="Restart", exact=True)
    expect(restart).to_be_disabled()
    expect(restart).to_have_attribute("title", "Needs write access to this resource")
    expect(
        reader_page.get_by_role("menuitem", name=re.compile(r"^Roll back"))
    ).to_be_disabled()
    reader_page.keyboard.press("Escape")
    reader_page.goto(
        state["ui_url"]
        + base
        + "/resource/"
        + data["resource"]
        + "?env=production&tab=settings"
    )
    expect(reader_page.get_by_role("region", name="Variables")).to_be_visible()
    assert not denied, denied
    reader_context.close()
    errors.extend(reader_errors)
    writer_context, writer_page, writer_errors = open_page(
        browser, "writer", state=state
    )
    needs_admin = "Needs admin access to this resource"
    writer_page.goto(state["ui_url"] + base + "/resources?env=production")
    writer_page.get_by_role(
        "button", name="Actions for history-pilot", exact=True
    ).click()
    row_delete = writer_page.get_by_role("menuitem", name="Delete", exact=True)
    expect(row_delete).to_be_disabled()
    writer_page.mouse.move(0, 0)
    expect(row_delete).to_have_attribute("title", needs_admin)
    writer_page.keyboard.press("Escape")
    writer_page.goto(
        state["ui_url"] + base + "/resource/" + data["resource"] + "?env=production"
    )
    writer_page.get_by_role("button", name="More actions", exact=True).click()
    expect(
        writer_page.get_by_role("menuitem", name="Restart", exact=True)
    ).to_be_enabled()
    expect(
        writer_page.get_by_role("menuitem", name="Delete resource", exact=True)
    ).to_be_disabled()
    writer_page.keyboard.press("Escape")
    writer_page.goto(
        state["ui_url"]
        + base
        + "/resource/"
        + data["resource"]
        + "?env=production&tab=settings"
    )
    settings_delete = writer_page.get_by_role(
        "button", name="Delete resource", exact=True
    )
    expect(settings_delete).to_be_disabled()
    writer_context.close()
    errors.extend(writer_errors)
    assert not errors, errors
    results.append(
        {
            "errors": errors,
            "requests": requests,
            "injectedFailures": len(failed),
        }
    )
    context.tracing.stop()
    context.close()
(out / "results.json").write_text(
    json.dumps(
        {
            "bootSeconds": round(boot_seconds, 2),
            "totalSeconds": round(time.monotonic() - started, 2),
            "cases": results,
        },
        indent=2,
    )
)
print(f"PASS: {len(results)} deployment-history cases", flush=True)
