import argparse
import json
import re
import time
import uuid
from functools import partial
from pathlib import Path
from urllib.parse import urlparse

from harness import (
    call,
    evidence,
    expect_rpc,
    load_state,
    open_page,
    open_page as new_page,
    repo,
    session,
    sql,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Deployment journeys on the resource page: stored history and builds, rollout progress, job and service creation"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/deployments-flows"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
state = load_state(
    args, "deployments-flows", "tests/ui/fixtures/deployment-history/scenario.json"
)


def history(browser):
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
        production = next(
            env["id"] for env in environments if env["slug"] == "production"
        )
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
            for name in (
                "awaiting",
                "running",
                "deployed",
                "failed",
                "canceled",
                "older",
            )
        }

        def runtime(image, regions, replicas=1, build=None):
            return {
                "platform": "linux/amd64",
                "observability": {"injectOtel": True, "traceSampling": 100},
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
                            "cluster": clusters[1]
                            if region == "us-va-1"
                            else clusters[0]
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
                },
            ],
        )
        resource = seeded["acme/shared/history-pilot"]
        rows = [
            f"INSERT INTO user_scopes (user_id,scope,entity_type,entity_id) VALUES ('{state['users']['resource_reader']['id']}','read','resource','{resource}');",
        ]
        owner_id = state["users"]["owner"]["id"]
        build_audit = str(uuid.uuid4())
        rows.append(
            evidence.user_audit_sql(
                build_audit, owner_id, "cli_session", "build.requested"
            )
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
        sql(state, "BEGIN;" + "\n".join(rows) + "COMMIT;")
        evidence.seed_deployments(state, resource, releases)
        data = {
            "resource": resource,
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
    sql(
        state,
        f"UPDATE cluster_heartbeats SET last_heartbeat=NOW() WHERE cluster_id IN (SELECT dp.cluster_id FROM deployment_regions dp JOIN deployments d ON d.id=dp.deployment_id WHERE d.resource_id='{data['resource']}');",
    )
    sql(
        state,
        f"UPDATE builds SET status='awaiting_upload', message='', finished_at=NULL WHERE id='{data['builds']['awaiting']}';",
    )
    context, page, errors = open_page(browser, state=state, reduced_motion="reduce")
    context.set_default_timeout(evidence.STEP_TIMEOUT_MS)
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
    ).to_have_attribute("href", re.compile(f"q=build:{builds['deployed']}"))
    page.keyboard.press("Escape")
    expect(source_link).to_be_focused()
    page.get_by_title("Switch environment", exact=True).click()
    page.get_by_role("menuitem", name="staging", exact=True).click()
    expect(page).to_have_url(re.compile(r"[?&]env=staging"))
    expect(page.get_by_role("menu")).to_have_count(0)
    section.get_by_role("tab", name=re.compile(r"^Builds")).click()
    expect(section.get_by_role("tab", name=re.compile(r"^Builds$"))).to_be_visible()
    section.get_by_role(
        "button", name=f"Show build {builds['deployed'][-8:]}", exact=True
    ).click()
    expect(section.get_by_text("staging", exact=True)).to_be_visible()
    page.goto(
        state["ui_url"]
        + base
        + "/resources?env=staging&cols=env-production,env-staging,reserved-cpu,reserved-memory,replicas"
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


def progress(browser):
    owner = state["users"]["owner"]
    workspace = state["workspaces"]["acme/shared"]

    if "progress" not in state:
        org = state["orgs"]["acme"]["id"]
        production = next(
            env["id"]
            for env in call(
                state,
                "loco.environment.v1.EnvironmentService/ListEnvironments",
                {"workspaceId": workspace},
            )["environments"]
            if env["slug"] == "production"
        )
        previous, current, build = (str(uuid.uuid4()) for _ in range(3))
        old_image = "registry.example.test/progress:v1@sha256:" + "1" * 64
        image = "registry.example.test/progress:v2@sha256:" + "2" * 64
        old_spec = {
            "platform": "linux/amd64",
            "observability": {"injectOtel": True, "traceSampling": 100},
            "build": {"type": "image", "image": old_image},
            "port": 8080,
            "regions": {
                "us-ca-1": {
                    "cpu": "100m",
                    "memory": "128Mi",
                    "minReplicas": 2,
                    "maxReplicas": 2,
                }
            },
        }
        spec = {
            **old_spec,
            "build": {"type": "dockerfile", "image": image, "buildId": build},
        }
        cluster = evidence.seed_cluster(state, "us-ca-1", name="progress-ui")
        target = {
            "environment": "production",
            "placements": {"us-ca-1": {"cluster": cluster}},
        }
        resource = evidence.seed_resources(
            state,
            [
                {
                    "workspace": "acme/shared",
                    "name": "progress-ui",
                    "service": {
                        "routing": {"port": 8080},
                        "regions": {
                            region: {"enabled": True, **sizing}
                            for region, sizing in old_spec["regions"].items()
                        },
                    },
                }
            ],
        )["acme/shared/progress-ui"]
        build_audit = str(uuid.uuid4())
        sql(
            state,
            f"""BEGIN;
        {evidence.user_audit_sql(build_audit, owner["id"], "cli_session", "build.requested")}
        INSERT INTO builds(origin_environment_id,platform, id,resource_id,status,source_type,source_key,source_size,dockerfile_path,image_repository,image_digest,requested_by_audit_id,started_at,finished_at,git_commit,git_branch,git_commit_message)
        VALUES('{production}','linux/amd64', '{build}','{resource}','succeeded','upload','progress-{build}',100,'Dockerfile','registry.example.test/progress','sha256:{"2" * 64}','{build_audit}',NOW()-INTERVAL '2 minutes',NOW()-INTERVAL '52 seconds','{"a" * 40}','main','Show saved cards');
        COMMIT;""",
        )
        evidence.seed_deployments(
            state,
            resource,
            [
                {**target, "id": previous, "spec": old_spec, "age": "10 minutes"},
                {
                    **target,
                    "id": current,
                    "spec": spec,
                    "status": "building",
                    "live": False,
                    "age": "45 seconds",
                },
            ],
        )
        state["progress"] = {
            "org": org,
            "environment": production,
            "resource": resource,
            "cluster": cluster,
            "previous": previous,
            "current": current,
        }
        evidence.write_json(Path(args.state), state)

    p = state["progress"]
    path = f"/org/{p['org']}/wks/{workspace}/resource/{p['resource']}?env=production"

    def phase(
        status,
        problem_reason=None,
        *,
        new_ready=False,
        survivors=True,
        problem_since=None,
    ):
        building = status in ("building", "canceled")
        now = int(time.time())
        replica = {
            "uid": "new-replica",
            "name": "progress-new-1",
            "node": "worker-east-3",
            "placement_revision": 2,
            "deployment_id": p["current"],
            "ready": status == "running" or new_ready,
            "state": "Failing"
            if status == "failed"
            else "Serving"
            if status == "running" or new_ready
            else "Starting",
            "detail": "Process exited with code 1"
            if status == "failed"
            else "Accepting traffic"
            if status == "running" or new_ready
            else "Waiting for readiness",
        }
        if status == "failed":
            replica["last_exit"] = {
                "reason": "Error",
                "exit_code": 1,
                "finished_at": {"seconds": now - 6 * 60 * 60},
            }
        previous = [
            {
                "uid": name,
                "name": name,
                "node": f"worker-east-{index}",
                "placement_revision": 1,
                "deployment_id": p["previous"],
                "ready": building
                or status == "failed"
                and survivors
                or status == "deploying"
                and index == 1,
                "state": "Stopped"
                if status == "running" or status == "failed" and not survivors
                else "Serving"
                if status == "failed" or building
                else "Stopping"
                if index == 2
                else "Serving",
                "detail": "Shutdown complete"
                if status == "running" or status == "failed" and not survivors
                else "Draining requests"
                if index == 2
                else "Serving the previous version",
            }
            for index, name in enumerate(("progress-old-1", "progress-old-2"), 1)
        ]
        previous[1].update(
            state_since={"seconds": now - 10}, state_deadline={"seconds": now + 50}
        )
        replicas = [] if building else [replica, *previous]
        if status == "running":
            replicas.append(
                {
                    **replica,
                    "uid": "new-replica-2",
                    "name": "progress-new-2",
                    "node": "worker-east-4",
                }
            )
        ready_count = 2 if building else sum(row["ready"] for row in replicas)
        snapshot = {
            "placementId": sql(
                state, f"SELECT id FROM placements WHERE resource_id='{p['resource']}';"
            ),
            "replicas": replicas,
        }
        old_snapshot = {"placementId": snapshot["placementId"], "replicas": previous}
        reason = problem_reason or ("restarting" if status == "failed" else None)
        if reason is not None:
            snapshot["problem"] = {
                "reason": reason,
                "detail": "Memory limit exceeded"
                if reason == "out_of_memory"
                else "Process exited with code 1",
                "replica_name": replica["name"],
            }
            if problem_since is not None:
                snapshot["problem"]["since"] = {"seconds": problem_since // 1000}
        last_seq = int(
            sql(
                state,
                f"SELECT COALESCE(MAX(seq),0) FROM deployment_activity WHERE deployment_id='{p['current']}';",
            )
        )
        activity = (
            f"('{p['current']}',{last_seq + 1},2,NOW(),"
            f"{evidence.sql_literal('error' if reason else 'info')},"
            f"{evidence.sql_literal(replica['name'])},"
            f"{evidence.sql_literal(f'Deployment {status}')},'{p['cluster']}','us-ca-1')"
        )
        completed = (
            "NULL" if status in ("building", "deploying", "running") else "NOW()"
        )
        pending = f"'{p['current']}'" if status == "building" else "NULL"
        reported = p["previous"] if building else p["current"]
        observed_snapshot = old_snapshot if building else snapshot
        phase_status = "running" if building else status
        region_started = "NULL"
        if building:
            region_started = "NOW()-INTERVAL '1 hour'"
        elif status == "running":
            region_started = "NOW()"
        region_completed = "NULL" if building else completed
        finished_sql = ""
        if status == "canceled":
            finished_sql = f"INSERT INTO deployment_region_results(deployment_id,cluster_id,region,outcome,completed_at,snapshot) VALUES('{p['current']}','{p['cluster']}','us-ca-1','canceled',NOW(),{evidence.sql_literal(json.dumps(snapshot))}) ON CONFLICT(deployment_id,region) DO UPDATE SET outcome='canceled',snapshot=EXCLUDED.snapshot,completed_at=NOW();"
        sql(
            state,
            f"""BEGIN;
        UPDATE cluster_heartbeats SET last_heartbeat=NOW() WHERE cluster_id='{p["cluster"]}';
        UPDATE deployment_requests SET updated_at=NOW(),completed_at={completed} WHERE id='{p["current"]}';
        UPDATE placements SET deployment_id='{reported}',pending_deployment_id={pending},status='{phase_status}',deployed=false,started_at={region_started},completed_at={region_completed},desired_revision={1 if building else 2},observed_revision={1 if building else 2},ready_replicas={ready_count},status_updated_at=NOW(),reported_deployment_id='{reported}',rollout={evidence.sql_literal(json.dumps(observed_snapshot))} WHERE resource_id='{p["resource"]}';
        INSERT INTO deployment_region_results(deployment_id,cluster_id,region,outcome,deployed,started_at,revision,snapshot)
        VALUES('{p["previous"]}','{p["cluster"]}','us-ca-1','running',true,NOW()-INTERVAL '1 hour',1,{evidence.sql_literal(json.dumps(old_snapshot))})
        ON CONFLICT(deployment_id,region) DO NOTHING;
        {finished_sql}
        INSERT INTO deployment_activity(deployment_id,seq,revision,at,severity,replica_name,message,cluster_id,region) VALUES {activity};
        COMMIT;""",
        )

    sql(state, f"DELETE FROM deployment_activity WHERE deployment_id='{p['current']}';")
    phase("building")
    context, page, errors = open_page(browser, state=state)
    page.goto(state["ui_url"] + path)
    panel = page.get_by_role("region", name="Building", exact=True)
    expect(panel).to_be_visible()
    expect(panel.get_by_role("group", name="Rollout", exact=True)).to_contain_text(
        "Triggered by"
    )
    expect(
        panel.get_by_role("button", name=re.compile(r"^Deploy\s*,"))
    ).to_be_disabled()
    events = panel.get_by_role("region", name="Deployment events", exact=True)
    expect(events.get_by_text("No events yet.", exact=True)).to_be_visible()
    build_id = sql(
        state,
        f"SELECT build_id FROM deployments WHERE id='{p['current']}'",
    )
    # The build keeps the environment it was made in, which is not the deployment's.
    origin = sql(
        state,
        f"SELECT id FROM environments WHERE workspace_id='{workspace}' AND id<>'{p['environment']}' LIMIT 1",
    )
    if origin == "":
        origin = call(
            state,
            "loco.environment.v1.EnvironmentService/CreateEnvironment",
            {"workspaceId": workspace, "name": "staging"},
        )["environmentId"]
    sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,subject_type,subject_id,message,data)
VALUES('build.started','{p["org"]}','{workspace}','{p["resource"]}','{origin}','builder','build','{build_id}','Building the image',
jsonb_build_object('buildId','{build_id}')),
('build.succeeded','{p["org"]}','{workspace}','{p["resource"]}','{p["environment"]}','builder','build','{uuid.uuid4()}','Built another image',
jsonb_build_object('region','us-ca-1'));""",
    )
    item = events.get_by_role("listitem").filter(has_text="Building the image")
    expect(item).to_be_visible(timeout=15000)
    expect(item).to_contain_text("Builder")
    events.get_by_role("link", name="All events", exact=True).click()
    expect(page).to_have_url(re.compile(r"view=events"))
    expect(page.get_by_role("row", name=re.compile(r"Build started"))).to_be_visible()
    expect(page.get_by_role("row", name=re.compile(r"Build succeeded"))).to_have_count(
        0
    )
    phase("deploying", new_ready=True)
    page.goto(state["ui_url"] + path)
    panel = page.get_by_role("region", name="Deploying", exact=True)
    expect(
        panel.get_by_role("button", name=re.compile(r"^Deploy\s*,"))
    ).to_contain_text("1/2 ready")
    replicas = page.get_by_role("region", name="Metrics", exact=True)
    expect(replicas).to_contain_text("1/2 ready")
    panel.get_by_role("button", name=re.compile(r"^Deploy\s*,")).click()
    phase("running")
    # The open watch updates both the replicas and feed without reloading.
    panel = page.get_by_role("region", name="Deployed", exact=True)
    expect(panel).to_be_visible(timeout=25000)
    expect(
        panel.get_by_role("region", name="New version", exact=True).get_by_text(
            "Serving", exact=True
        )
    ).to_have_count(2)
    stopped = panel.get_by_role(
        "region", name="Previous version", exact=True
    ).get_by_role("listitem")
    expect(stopped).to_have_count(2)
    for row in stopped.all():
        expect(row.get_by_text("Stopped", exact=True)).to_be_visible()
    phase("failed")
    page.reload()
    panel = page.get_by_role("region", name="Deploy failed", exact=True)
    incident = page.locator('section[aria-labelledby="incident-title"]')
    expect(panel).to_be_visible()
    expect(incident).to_have_count(0)
    expect(panel.get_by_role("button", name="Compare spec", exact=True)).to_be_visible()
    phase("failed", survivors=False)
    expect(panel.get_by_text("The rollout stopped.", exact=False)).to_be_visible(
        timeout=25000
    )
    expect(panel.get_by_text("is still serving", exact=False)).to_have_count(
        0, timeout=25000
    )
    phase("failed")
    expect(
        panel.get_by_text("A replica keeps restarting. Check its logs.", exact=False)
    ).to_be_visible(timeout=25000)
    expect(
        panel.get_by_text(
            "The rollout stopped. v1 is still serving on 2 replicas.", exact=False
        )
    ).to_be_visible(timeout=25000)
    phase("failed")
    sql(
        state,
        f"UPDATE deployment_requests SET updated_at=NOW()-INTERVAL '10 minutes',completed_at=NOW()-INTERVAL '10 minutes' WHERE id='{p['current']}';",
    )
    incident = page.locator('section[aria-labelledby="incident-title"]')
    # A later cluster outage must not be replaced by this stale deployment problem.
    sql(
        state,
        f"UPDATE cluster_heartbeats SET last_heartbeat=NOW()-INTERVAL '1 day' WHERE cluster_id='{p['cluster']}';",
    )
    page.reload()
    expect(
        incident.get_by_text(
            "the cluster running this region has stopped reporting", exact=True
        )
    ).to_be_visible()
    expect(
        incident.get_by_text("Process exited with code 1", exact=True)
    ).to_have_count(0)
    expect(
        incident.get_by_role("heading", name="Not reporting", exact=True)
    ).to_be_visible()
    expect(incident.get_by_text("Exit code", exact=True)).to_have_count(0)
    sql(
        state,
        f"UPDATE cluster_heartbeats SET last_heartbeat=NOW() WHERE cluster_id='{p['cluster']}';",
    )
    page.reload()
    phase("canceled")
    cancel_audit = str(uuid.uuid4())
    sql(
        state,
        "BEGIN;"
        + evidence.user_audit_sql(
            cancel_audit, owner["id"], action="deployment.cancel_requested"
        )
        + f"UPDATE deployment_requests SET canceled_by_audit_id='{cancel_audit}' WHERE id='{p['current']}';COMMIT;",
    )
    page.goto(state["ui_url"] + path)
    canceled = page.get_by_role("region", name="Deploy canceled", exact=True)
    expect(canceled).to_be_visible()
    expect(canceled.get_by_text("Canceled by Olivia Owner", exact=True)).to_be_visible()
    sql(
        state,
        f"UPDATE deployment_requests SET canceled_by_audit_id=NULL WHERE id='{p['current']}';",
    )
    phase("running")
    page.reload()
    expect(page.get_by_role("heading", name="progress-ui", exact=True)).to_be_visible()
    panel = page.get_by_role("region", name="Deployed", exact=True)
    expect(panel).to_be_visible()
    phase("running", "out_of_memory")
    panel = page.get_by_role("region", name="Deployed, degraded", exact=True)
    expect(panel.get_by_text("Memory limit exceeded", exact=False)).to_be_visible(
        timeout=25000
    )
    expect(
        panel.get_by_text(
            "The deployment stays running. This clears once its replicas stop restarting.",
            exact=False,
        )
    ).to_be_visible()
    expect(panel.get_by_role("link", name="Open in Logs", exact=True)).to_have_count(1)
    assert not errors, errors
    context.close()

    # Canceling a rollout that already finished in one region offers to roll that region back.
    east = evidence.seed_cluster(state, "us-ca-1", name="cancel-east")
    west = evidence.seed_cluster(state, "us-va-1", name="cancel-west")
    sizing = {"cpu": "100m", "memory": "128Mi", "minReplicas": 1, "maxReplicas": 1}
    cancel_old = "registry.example.test/cancel:v1@sha256:" + "3" * 64
    cancel_new = "registry.example.test/cancel:v2@sha256:" + "4" * 64

    def cancel_spec(image):
        return {
            "platform": "linux/amd64",
            "observability": {"injectOtel": True, "traceSampling": 100},
            "build": {"type": "image", "image": image},
            "regions": {"us-ca-1": sizing, "us-va-1": sizing},
        }

    before, rollout = str(uuid.uuid4()), str(uuid.uuid4())
    both = {"us-ca-1": {"cluster": east}, "us-va-1": {"cluster": west}}
    cancel_resource = evidence.seed_resources(
        state,
        [
            {
                "workspace": "acme/shared",
                "name": "cancel-ui",
                "deployments": [
                    {
                        "environment": "production",
                        "placements": both,
                        "id": before,
                        "spec": cancel_spec(cancel_old),
                        "age": "1 hour",
                    },
                    {
                        "environment": "production",
                        "placements": both,
                        "id": rollout,
                        "spec": cancel_spec(cancel_new),
                        "status": "deploying",
                        "live": False,
                        "age": "1 minute",
                    },
                ],
            }
        ],
    )["acme/shared/cancel-ui"]
    sql(
        state,
        f"""BEGIN;
    INSERT INTO deployment_region_results(deployment_id,cluster_id,region,outcome,deployed,started_at,revision,snapshot)
    SELECT deployment_id,cluster_id,region,'running',true,NOW()-INTERVAL '1 hour',desired_revision,rollout FROM placements WHERE resource_id='{cancel_resource}'
    ON CONFLICT(deployment_id,region) DO NOTHING;
    UPDATE placements SET deployment_id='{rollout}',status=CASE WHEN region='us-ca-1' THEN 'running'::placement_status ELSE 'deploying'::placement_status END,
        started_at=CASE WHEN region='us-ca-1' THEN NOW()-INTERVAL '30 seconds' ELSE NULL END,
        desired_revision=2,observed_revision=2 WHERE resource_id='{cancel_resource}';
    COMMIT;""",
    )
    context, page, errors = open_page(browser, state=state)
    page.goto(
        state["ui_url"]
        + f"/org/{p['org']}/wks/{workspace}/resource/{cancel_resource}?env=production"
    )
    page.get_by_role("button", name="Cancel", exact=True).first.click()
    dialog = page.get_by_role("alertdialog")
    finished = dialog.get_by_role(
        "list", name="Regions that already run it", exact=True
    )
    expect(finished.get_by_role("listitem")).to_have_count(1)
    expect(finished).to_contain_text("us-ca-1")
    expect(finished).to_contain_text("previous v1")
    rollback_option = dialog.get_by_role(
        "checkbox", name="Also roll back us-ca-1 to v1", exact=True
    )
    expect(rollback_option).not_to_be_checked()
    rollback_option.click()
    dialog.get_by_role("button", name="Cancel deployment", exact=True).click()
    expect(dialog).to_be_hidden()
    queued = call(
        state,
        "loco.deployment.v1.DeploymentService/ListDeployments",
        {"resourceId": cancel_resource, "environmentId": p["environment"]},
    )["deployments"]
    rollbacks = [d for d in queued if d.get("trigger") == "DEPLOYMENT_TRIGGER_ROLLBACK"]
    assert len(rollbacks) == 1, queued
    assert rollbacks[0]["sourceDeploymentId"] == before, rollbacks
    assert [pl["region"] for pl in rollbacks[0]["placements"]] == ["us-ca-1"], rollbacks
    assert not errors, errors
    context.close()
    print(
        "PASS: real deployment watches, build-event association, cluster outages and cancellation"
    )


def job(browser, manual=False):
    workspace = state["workspaces"]["acme/shared"]
    org = state["orgs"]["acme"]["id"]
    suffix = uuid.uuid4().hex[:6]
    sql(state, "UPDATE clusters SET is_active=false WHERE provider='fixture';")
    for region in ("us-ca-1", "us-va-1"):
        evidence.seed_cluster(
            state,
            region,
            name=f"{region}-{suffix}",
            domains=["apps.e2e.test"],
            default=region == "us-ca-1",
        )
    base = state["ui_url"] + f"/org/{org}/wks/{workspace}"
    name = "manual-backup" if manual else "nightly-backup"

    image = next(
        line.split()[1]
        for line in (repo / "tests/e2e/fixtures/public-image/Dockerfile")
        .read_text()
        .splitlines()
        if line.startswith("FROM ")
    )

    context, page, errors = open_page(browser, "owner", state=state)
    page.goto(base + "/resources?env=production")
    page.get_by_role("button", name="New resource", exact=True).click()
    page.get_by_role("menuitem", name="New job", exact=True).click()
    dialog = page.get_by_role("dialog", name="New job", exact=True)
    dialog.get_by_role("textbox", name="Container image", exact=True).fill(image)
    dialog.get_by_role("textbox", name="Name", exact=True).fill(name)
    schedule = dialog.get_by_role("textbox", name="Schedule (optional)", exact=True)
    expression = "" if manual else "0 3 * * *"
    label = "Manual" if manual else "At 03:00"
    schedule.fill(expression)
    if not manual:
        expect(dialog.get_by_text(label, exact=True)).to_be_visible()

    with (
        expect_rpc(
            page,
            "CreateResource",
            lambda body: (
                body.get("name") == name and body.get("type") == "RESOURCE_TYPE_JOB"
            ),
        ) as created,
        expect_rpc(
            page, "CreateDeployment", lambda body: "job" in body.get("spec", {})
        ) as deployed,
    ):
        dialog.get_by_role("button", name="Create job", exact=True).click()
    job = created.value.request.post_data_json["spec"]["job"]
    assert job.get("schedule", "") == expression, job
    assert list(job["regions"]) == ["us-ca-1"], job

    expect(page).to_have_url(re.compile(r"/resource/[0-9a-f-]+\?env=production$"))
    resource = urlparse(page.url).path.rsplit("/", 1)[-1]
    assert sql(state, f"SELECT type FROM resources WHERE id='{resource}';") == "job"
    expect(page.get_by_role("heading", level=1)).to_have_text(name)
    expect(page.get_by_role("button", name="Run now", exact=True)).to_be_visible()
    expect(page.get_by_text(label, exact=True).first).to_be_visible()
    expect(page.get_by_text("Job", exact=True)).to_be_visible()
    deployment_id = deployed.value.json()["deploymentId"]
    assert (
        sql(
            state,
            f"SELECT resource_id FROM deployments WHERE id='{deployment_id}';",
        )
        == resource
    )
    page.reload()
    expect(page.get_by_role("heading", level=1)).to_have_text(name)
    expect(page.get_by_text(label, exact=True).first).to_be_visible()
    if manual:
        page.get_by_role("button", name="Run now", exact=True).click()
        with expect_rpc(
            page, "TriggerJobRun", lambda body: body.get("resourceId") == resource
        ):
            page.get_by_role("alertdialog").get_by_role(
                "button", name="Run now", exact=True
            ).click()
        assert (
            sql(
                state,
                f"SELECT count(*) FROM job_runs WHERE resource_id='{resource}' AND trigger='manual';",
            )
            == "1"
        )
    # The dashboard lists the job in its Jobs section, and the resources page tags it.
    page.goto(base + "?env=production")
    jobs = page.get_by_role("table", name="Jobs")
    expect(jobs.get_by_role("row").filter(has_text=name)).to_be_visible()
    expect(jobs.get_by_role("row").filter(has_text=label)).to_be_visible()
    page.goto(base + "/resources?env=production&q=" + name)
    expect(
        page.get_by_role("row").filter(has_text=name).get_by_text("Job", exact=True)
    ).to_be_visible()
    assert not errors, errors
    context.close()

    print("PASS: create, deploy and reload a job through the real API")


def service(browser):
    workspace = state["workspaces"]["acme/shared"]
    org = state["orgs"]["acme"]["id"]
    suffix = uuid.uuid4().hex[:6]
    app_domain = "apps.e2e.test"
    sql(state, "UPDATE clusters SET is_active=false WHERE provider='fixture';")
    clusters = {
        health: evidence.seed_cluster(
            state,
            region,
            name=f"{health}-{suffix}",
            domains=[app_domain],
            health=health,
            default=health == "healthy",
        )
        for region, health in (
            ("us-ca-1", "healthy"),
            ("us-va-1", "degraded"),
        )
    }
    base = state["ui_url"] + f"/org/{org}/wks/{workspace}"
    production = sql(
        state,
        f"SELECT id FROM environments WHERE workspace_id='{workspace}' AND slug='production';",
    )
    drafts_key = f"loco:drafts:v1:{org}:{workspace}:{production}"
    DRAFT_URL = re.compile(r"/resources\?env=production&draft=[0-9a-f-]+$")

    open_page = partial(new_page, state=state)

    def open_new_service(page):
        page.get_by_role("button", name="New resource", exact=True).click()
        page.get_by_role("menuitem", name="New service", exact=True).click()

    def stored_drafts(page):
        raw = page.evaluate(f"localStorage.getItem({json.dumps(drafts_key)})")
        return [] if raw is None else [d["name"] for d in json.loads(raw)]

    def draft_row(page, name):
        return (
            page.get_by_role("row")
            .filter(has=page.get_by_role("link", name=name, exact=True))
            .filter(has_text="Not deployed yet")
        )

    def expand(drawer, title):
        """Opens a collapsed drawer section and returns its header button."""
        header = drawer.get_by_role("button", name=re.compile(rf"^{title}\b"))
        if header.get_attribute("aria-expanded") != "true":
            header.click()
        expect(header).to_have_attribute("aria-expanded", "true")
        return header

    def seeded_draft(name, image):
        return {
            "type": "service",
            "id": str(uuid.uuid4()),
            "name": name,
            "slug": name,
            "image": image,
            "createdMs": 0,
            "edits": {},
        }

    image = next(
        line.split()[1]
        for line in (repo / "tests/e2e/fixtures/public-image/Dockerfile")
        .read_text()
        .splitlines()
        if line.startswith("FROM ")
    )
    name = f"shop-{suffix}"
    stored = seeded_draft("shared-draft", image)
    stored["edits"]["vars"] = [
        {"id": "log-level", "key": "LOG_LEVEL", "value": "info"},
        {
            "id": "secret",
            "key": "STRIPE_API_KEY",
            "value": "${{ secrets.STRIPE_API_KEY }}",
        },
    ]
    context, page, errors = open_page(
        browser, "owner", storage={drafts_key: json.dumps([stored])}
    )
    page.goto(base + f"/resources?env=production&draft={stored['id']}")
    drawer = page.get_by_role("dialog", name="shared-draft", exact=True)
    expand(drawer, "Variables")
    variables = drawer.get_by_role("list", name="Variables")
    secret_value = variables.get_by_label("Value of STRIPE_API_KEY", exact=True)
    other = context.new_page()
    other.goto(base + "/resources?env=production")
    # A real same-origin tab write delivers the browser's storage event to the open drawer.
    other.evaluate(
        """key => {
            const drafts = JSON.parse(localStorage.getItem(key));
            const row = drafts[0].edits.vars.find(row => row.key === "LOG_LEVEL");
            row.value = "debug";
            localStorage.setItem(key, JSON.stringify(drafts));
        }""",
        drafts_key,
    )
    expect(variables.get_by_label("Value of LOG_LEVEL", exact=True)).to_have_value(
        "debug"
    )
    expect(secret_value).to_have_value("${{ secrets.STRIPE_API_KEY }}")
    other.close()
    assert not errors, errors
    context.close()

    context, page, errors = open_page(browser, "owner")
    page.goto(base + "/resources?env=production")
    open_new_service(page)
    ask = page.get_by_role("dialog", name="New resource", exact=True)
    ask.get_by_role("textbox", name="Container image", exact=True).fill(image)
    ask.get_by_role("textbox", name="Name", exact=True).fill(name)
    ask.get_by_role("button", name="Continue", exact=True).click()
    drawer = page.get_by_role("dialog", name=name, exact=True)
    expect(page).to_have_url(DRAFT_URL)
    drawer.get_by_role("textbox", name="Port", exact=True).fill("8080")
    drawer.get_by_role("textbox", name="Description", exact=True).fill(
        "Takes checkout payments"
    )

    # The API owns numeric health-check bounds and returns the field error before creating anything.
    health = drawer.get_by_role("switch", name="Health check", exact=True)
    health.click()
    interval = drawer.get_by_role("textbox", name="Interval, sec", exact=True)
    interval.fill("0")
    drawer.get_by_role("button", name=f"Deploy {name}", exact=True).click()
    expect(drawer.get_by_role("alert")).to_have_text(
        "Health check interval: Must be greater than or equal to 1"
    )
    assert sql(state, f"SELECT count(*) FROM resources WHERE slug='{name}';") == "0"
    interval.fill("15")
    drawer.get_by_role("textbox", name="Timeout, sec", exact=True).fill("4")

    # Real image-validation responses keep their structured BadRequest and ErrorInfo details.
    def invalid_image(route):
        route.continue_(
            post_data=json.dumps(
                {**route.request.post_data_json, "image": "UPPER/Case::bad"}
            )
        )

    page.route("**/loco.deployment.v1.DeploymentService/ResolveImage", invalid_image)
    with expect_rpc(
        page, "ResolveImage", lambda body: body.get("workspaceId") == workspace
    ) as resolution:
        drawer.get_by_role("textbox", name="Container image", exact=True).fill(
            "ghcr.io/acme/valid:validation"
        )
    details = resolution.value.json()["details"]
    assert [detail["type"] for detail in details] == [
        "google.rpc.BadRequest",
        "google.rpc.ErrorInfo",
    ], details
    expect(
        drawer.get_by_text(
            "Invalid image reference. Use a repository with a tag or digest.",
            exact=True,
        )
    ).to_be_visible()
    page.unroute("**/loco.deployment.v1.DeploymentService/ResolveImage", invalid_image)
    drawer.get_by_role("textbox", name="Container image", exact=True).fill(image)
    expect(drawer.get_by_text("Checking the image…", exact=True)).to_have_count(0)

    # Failed deployment creation cleans up the resource and permits retry.
    def deployment_error(route):
        return route.fulfill(
            status=503,
            json={
                "code": "unavailable",
                "message": "Deployment creation unavailable",
            },
        )

    page.route(
        "**/loco.deployment.v1.DeploymentService/CreateDeployment",
        deployment_error,
    )
    drawer.get_by_role("button", name=f"Deploy {name}", exact=True).click()
    expect(drawer.get_by_role("alert")).to_have_text(
        f"Couldn't deploy {image}: Deployment creation unavailable."
    )
    expect(
        drawer.get_by_role("button", name=f"Deploy {name}", exact=True)
    ).to_be_enabled()
    expect(drawer.get_by_role("link", name="Open resource", exact=True)).to_have_count(
        0
    )
    assert sql(state, f"SELECT count(*) FROM resources WHERE slug='{name}';") == "0"
    assert stored_drafts(page) == [name], stored_drafts(page)
    page.unroute(
        "**/loco.deployment.v1.DeploymentService/CreateDeployment",
        deployment_error,
    )

    # A retained resource keeps its error and cannot be deployed twice.
    def unavailable(route):
        return route.fulfill(status=503, json={"code": "unavailable"})

    page.route(
        "**/loco.deployment.v1.DeploymentService/CreateDeployment",
        deployment_error,
    )
    page.route("**/loco.resource.v1.ResourceService/DeleteResource", unavailable)
    drawer.get_by_role("button", name=f"Deploy {name}", exact=True).click()
    expect(
        drawer.get_by_text("Deployment creation unavailable.", exact=True)
    ).to_be_visible()
    drawer.get_by_role("textbox", name="Description").fill("Retained resource")
    expect(drawer.get_by_role("alert")).to_have_text("Deployment creation unavailable.")
    expect(
        drawer.get_by_role("button", name=f"Deploy {name}", exact=True)
    ).to_be_disabled()
    retained = drawer.get_by_role("link", name="Open resource", exact=True)
    expect(retained).to_have_attribute(
        "href", re.compile(r"/resource/[0-9a-f-]+\?env=production$")
    )
    expect(page).to_have_url(DRAFT_URL)
    assert stored_drafts(page) == [name], stored_drafts(page)
    page.unroute(
        "**/loco.deployment.v1.DeploymentService/CreateDeployment",
        deployment_error,
    )
    page.unroute("**/loco.resource.v1.ResourceService/DeleteResource")
    # The drawer learns of the retained resource before it is deleted elsewhere.
    taken = f"{name}.{app_domain} is taken"
    expect(drawer.get_by_text(taken, exact=True).first).to_be_visible()
    expect(drawer.get_by_role("alert")).to_have_text("Deployment creation unavailable.")
    orphan = sql(state, f"SELECT id FROM resources WHERE slug='{name}';")
    call(
        state, "loco.resource.v1.ResourceService/DeleteResource", {"resourceId": orphan}
    )
    drawer.get_by_role("button", name="Close", exact=True).click()
    expect(page).to_have_url(re.compile(r"/resources\?env=production$"))
    # The table sees a deletion made elsewhere on its next poll; the reload skips the wait.
    page.reload()
    draft_row(page, name).get_by_role("link", name=name, exact=True).click()
    expect(page).to_have_url(DRAFT_URL)
    expect(
        drawer.get_by_text(f"{name}.{app_domain} is available", exact=True)
    ).to_be_visible()
    expect(drawer.get_by_text(taken, exact=True)).to_have_count(0)
    expect(drawer.get_by_text("already uses this name")).to_have_count(0)
    drawer.get_by_role("button", name="Close", exact=True).click()
    expect(page).to_have_url(re.compile(r"/resources\?env=production$"))
    expect(
        page.get_by_role("row").filter(
            has=page.get_by_role("link", name=name, exact=True)
        )
    ).to_have_count(1)
    draft_row(page, name).get_by_role("link", name=name, exact=True).click()
    expect(page).to_have_url(DRAFT_URL)
    drawer.get_by_role("textbox", name="Description").fill("Takes checkout payments")
    with (
        expect_rpc(page, "CreateDeployment", lambda body: "spec" in body) as deployed,
        expect_rpc(
            page, "ListWorkspaceResources", lambda body: body.get("pageSize") == 200
        ) as refreshed,
    ):
        drawer.get_by_role("button", name=f"Deploy {name}", exact=True).click()
    expect(page).to_have_url(re.compile(r"/resource/[0-9a-f-]+\?env=production$"))
    resource = urlparse(page.url).path.rsplit("/", 1)[-1]
    assert any(row["id"] == resource for row in refreshed.value.json()["resources"])
    assert sql(state, f"SELECT name FROM resources WHERE id='{resource}';") == name
    assert (
        sql(state, f"SELECT description FROM resources WHERE id='{resource}';")
        == "Takes checkout payments"
    )
    deployment = deployed.value.json()["deploymentId"]
    assert (
        sql(state, f"SELECT resource_id FROM deployments WHERE id='{deployment}';")
        == resource
    )
    domain = sql(
        state,
        f"SELECT subdomain_label || '.' || app_domain FROM resource_domains WHERE resource_id='{resource}';",
    )
    assert domain == f"{name}.{app_domain}", domain
    page.reload()
    expect(page.get_by_role("heading", level=1)).to_have_text(name)
    assert not errors, errors
    context.close()

    # A real deployment requires a healthy target in each selected region.
    sql(
        state,
        f"UPDATE cluster_heartbeats SET health_status='healthy',last_heartbeat=NOW() WHERE cluster_id='{clusters['degraded']}';",
    )
    # The server derives a slug from a display name; one deployment targets both selected regions.
    label = f"Shop {suffix} Two"
    derived = f"shop-{suffix}-two"
    draft = seeded_draft(label, image)
    draft["slug"] = derived
    draft["edits"].update(
        {"regions": ["us-ca-1", "us-va-1"], "isPublic": False, "port": "8080"}
    )
    context, page, errors = open_page(
        browser, "owner", storage={drafts_key: json.dumps([draft])}
    )
    page.goto(base + f"/resources?env=production&draft={draft['id']}")
    drawer = page.get_by_role("dialog", name=label, exact=True)
    with (
        expect_rpc(
            page, "CreateResource", lambda body: body.get("name") == label
        ) as created,
        expect_rpc(page, "CreateDeployment", lambda body: "spec" in body) as deployed,
    ):
        drawer.get_by_role("button", name=f"Deploy {label}", exact=True).click()
    assert "slug" not in created.value.request.post_data_json, (
        created.value.request.post_data_json
    )
    expect(page).to_have_url(re.compile(r"/resource/[0-9a-f-]+\?env=production$"))
    resource = urlparse(page.url).path.rsplit("/", 1)[-1]
    stored_name = sql(
        state, f"SELECT name || '|' || slug FROM resources WHERE id='{resource}';"
    )
    assert stored_name == f"{label}|{derived}", stored_name
    expect(page.get_by_role("heading", level=1)).to_have_text(label)
    request = deployed.value.request.post_data_json
    assert sorted(request["regions"]) == ["us-ca-1", "us-va-1"], request
    assert sorted(request["spec"]["service"]["regions"]) == ["us-ca-1", "us-va-1"], (
        request
    )
    assert request["environmentId"] == production, request
    assert (
        sql(state, f"SELECT count(*) FROM deployments WHERE resource_id='{resource}';")
        == "1"
    )
    page.reload()
    expect(page.get_by_role("heading", level=1)).to_have_text(label)
    assert not errors, errors
    context.close()
    print(
        "PASS: cross-tab draft updates, deployment cleanup, external deletion and real service creation/deployment readback"
    )


with session(out) as browser:
    history(browser)
    progress(browser)
    job(browser)
    job(browser, manual=True)
    service(browser)
