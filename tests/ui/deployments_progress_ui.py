import argparse
import json
import re
import time
import uuid
from datetime import UTC, datetime
from pathlib import Path

from harness import (
    call,
    evidence,
    load_state,
    open_page,
    repo,
    session,
    sql,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check deployment progress, replica watches and recovery"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
args = parser.parse_args()
state = load_state(
    args, "deployment-progress", "tests/ui/fixtures/deployment-history/scenario.json"
)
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
        "observability": {"injectOtel": True},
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
        "healthCheck": {
            "path": "/health",
            "intervalSeconds": 10,
            "timeoutSeconds": 2,
            "failureThreshold": 3,
        },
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
                "deployments": [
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
    UPDATE deployments SET completed_at=NOW()-INTERVAL '9 minutes' WHERE id='{previous}';
    UPDATE deployments SET spec_version=2, commit_sha='{"a" * 40}' WHERE id='{current}';
    COMMIT;""",
    )
    state["progress"] = {
        "org": org,
        "environment": production,
        "resource": resource,
        "cluster": cluster,
        "previous": previous,
        "current": current,
        "old_image": old_image,
    }
    evidence.write_json(Path(args.state), state)

p = state["progress"]
path = f"/org/{p['org']}/wks/{workspace}/resource/{p['resource']}?env=production"


def phase(
    status, problem_reason=None, *, new_ready=False, survivors=True, problem_since=None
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
    entries = [
        ("info", "", "Deployment requested"),
        ("info", "", "Preparing the new version"),
        ("info", replica["name"], "Waiting for a node"),
        ("ok", replica["name"], "Scheduled on worker-east-3"),
        ("info", replica["name"], "Pulling image"),
        ("ok", replica["name"], "Image pulled"),
        ("info", replica["name"], "Starting application"),
        ("warn", previous[1]["name"], "Draining previous replica"),
        ("error" if reason else "info", replica["name"], f"Deployment {status}"),
    ]
    activity = ",".join(
        f"('{p['current']}',{last_seq + index},2,NOW()-INTERVAL '{len(entries) - index} seconds',{evidence.sql_literal(severity)},{evidence.sql_literal(name)},{evidence.sql_literal(message)},"
        + (f"'{p['cluster']}','us-ca-1')" if name else "NULL,'')")
        for index, (severity, name, message) in enumerate(entries, 1)
    )
    completed = "NULL" if status in ("building", "deploying", "running") else "NOW()"
    sql(
        state,
        f"""BEGIN;
    UPDATE cluster_heartbeats SET last_heartbeat=NOW() WHERE cluster_id='{p["cluster"]}';
    UPDATE deployments SET status='{status}',updated_at=NOW(),completed_at={completed} WHERE id='{p["current"]}';
    UPDATE deployment_placements SET status='{"pending" if status == "building" else status}',image={"''" if status == "building" else "spec->'build'->>'image'"},started_at={"NOW()" if status == "running" else "NULL"},completed_at={completed},updated_at=NOW()
    FROM deployments WHERE deployments.id=deployment_placements.deployment_id AND deployment_id='{p["current"]}';
    UPDATE placements SET deployment_id='{p["previous"] if building else p["current"]}',desired_revision={1 if building else 2},observed_revision={1 if building else 2},ready_replicas={ready_count},status_updated_at=NOW() WHERE resource_id='{p["resource"]}';
    INSERT INTO deployment_rollouts(deployment_id,cluster_id,revision,snapshot)
    VALUES('{p["previous"]}','{p["cluster"]}',1,{evidence.sql_literal(json.dumps(old_snapshot))})
    ON CONFLICT(deployment_id,cluster_id,revision) DO NOTHING;
    INSERT INTO deployment_rollouts(deployment_id,cluster_id,revision,snapshot)
    VALUES('{p["current"]}','{p["cluster"]}',2,{evidence.sql_literal(json.dumps(snapshot))})
    ON CONFLICT(deployment_id,cluster_id,revision) DO UPDATE SET snapshot=EXCLUDED.snapshot;
    INSERT INTO deployment_activity(deployment_id,seq,revision,at,severity,replica_name,message,cluster_id,region) VALUES {activity};
    COMMIT;""",
    )


with session(repo / "tests/ui/out/deployment-progress") as browser:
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
        f"SELECT spec->'build'->>'buildId' FROM deployments WHERE id='{p['current']}'",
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
    page.reload()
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
        f"UPDATE deployments SET updated_at=NOW()-INTERVAL '10 minutes',completed_at=NOW()-INTERVAL '10 minutes' WHERE id='{p['current']}';",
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
        + f"UPDATE deployments SET canceled_by_audit_id='{cancel_audit}' WHERE id='{p['current']}';COMMIT;",
    )
    page.goto(state["ui_url"] + path)
    canceled = page.get_by_role("region", name="Deploy canceled", exact=True)
    expect(canceled).to_be_visible()
    expect(canceled.get_by_text("Canceled by Olivia Owner", exact=True)).to_be_visible()
    sql(
        state,
        f"UPDATE deployments SET canceled_by_audit_id=NULL WHERE id='{p['current']}';",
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
            "observability": {"injectOtel": True},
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
    UPDATE deployment_placements SET status='running',started_at=NOW()-INTERVAL '30 seconds' WHERE deployment_id='{rollout}' AND region='us-ca-1';
    UPDATE deployment_placements SET status='deploying',started_at=NULL WHERE deployment_id='{rollout}' AND region='us-va-1';
    UPDATE deployment_placements SET status='superseded',superseded_by='{rollout}',completed_at=NOW() WHERE deployment_id='{before}' AND region='us-ca-1';
    UPDATE placements SET deployment_id='{rollout}',desired_revision=2,observed_revision=2 WHERE resource_id='{cancel_resource}';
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
    # A mounted failure preview must follow a newer problem from the deployment watch.
    first_failure = int(time.time() * 1000)
    phase("deploying", "restarting", problem_since=first_failure)
    context, page, errors = open_page(browser, state=state)
    page.clock.install()
    latest_failure = first_failure
    preview_requests = []

    def evolving_problem_logs(route):
        request = route.request.post_data_json
        preview_requests.append(request)
        end = (
            datetime.fromisoformat(
                request["endTime"].replace("Z", "+00:00")
            ).timestamp()
            * 1000
        )
        updated = latest_failure > first_failure and end >= latest_failure
        route.fulfill(
            json={
                "entries": [
                    {
                        "timestamp": datetime.fromtimestamp(
                            latest_failure / 1000, UTC
                        ).isoformat(),
                        "level": "LOG_LEVEL_ERROR",
                        "body": "Updated failure log"
                        if updated
                        else "Initial failure log",
                    }
                ]
            }
        )

    context.route(
        "**/loco.observability.v1.ObservabilityService/QueryLogs", evolving_problem_logs
    )
    page.goto(state["ui_url"] + path)
    expect(page.get_by_text("Initial failure log", exact=True)).to_be_visible()
    page.clock.fast_forward(6 * 60_000)
    latest_failure = int(page.evaluate("Date.now()") // 1000) * 1000
    phase("deploying", "restarting", problem_since=latest_failure)
    expect(page.get_by_text("Updated failure log", exact=True)).to_be_visible(
        timeout=25000
    )
    assert any(
        abs(
            datetime.fromisoformat(r["startTime"].replace("Z", "+00:00")).timestamp()
            * 1000
            - (latest_failure - 5 * 60_000)
        )
        < 1
        for r in preview_requests
    ), preview_requests
    assert not errors, errors
    context.close()
    browser.close()
print(
    "PASS: real deployment watches, build-event association, cluster outages, cancellation and failure-window refresh"
)
