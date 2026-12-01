import argparse
import re
import time
import uuid
from pathlib import Path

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
    description="Read stored deployment history against an isolated production API and database"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/deployment-history"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)


started = time.monotonic()
state = load_state(
    args, "deployments-history", "tests/ui/fixtures/deployment-history/scenario.json"
)
boot_seconds = time.monotonic() - started
workspace_id = state["workspaces"]["acme/shared"]

BUILD_DIGEST = "sha256:" + "7c41e9b2" * 8
APP_DOMAIN = "apps.e2e.test"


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
    section.get_by_role("button", name="50", exact=True).click()
    expect(section.get_by_text("1–50 of 221", exact=False)).to_be_visible()
    next_button = section.get_by_role("button", name="Next page", exact=True)
    for start, end in ((51, 100), (101, 150), (151, 200), (201, 221)):
        next_button.click()
        expect(
            section.get_by_text(f"{start}–{end} of 221", exact=False)
        ).to_be_visible()
        expect(
            section.get_by_role(
                "button",
                name=f"View spec of {data['releases'][start - 1][-8:]}",
                exact=True,
            )
        ).to_be_visible()
    expect(next_button).to_be_disabled()
    older_requests = [
        request["body"]
        for request in requests
        if request["method"] == "ListDeployments" and request["body"].get("pageToken")
    ]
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
    assert not errors, errors
    context.tracing.stop()
    context.close()
print(
    "PASS: stored history pagination, build associations, cancellation, environment replicas and server grants",
    flush=True,
)
