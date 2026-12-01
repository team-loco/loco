import argparse
import json
import re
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
from settings_fixture import seed_settings_resource

parser = argparse.ArgumentParser(
    description="Check real resource settings persistence, reload and deletion"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/settings"))
args = parser.parse_args()
state = load_state(
    args, "settings", "tests/ui/fixtures/deployment-history/scenario.json"
)
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)

slug, resource, base = seed_settings_resource(state, "rename")
label = "Renamed Shop"

with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    updates = []

    def record_update(route):
        updates.append(json.loads(route.request.post_data))
        route.continue_()

    context.route("**/loco.resource.v1.ResourceService/UpdateResource", record_update)
    page.goto(base + "?env=production&tab=settings")
    general = page.locator("#set-general")
    name_input = general.get_by_role("textbox", name="Name", exact=True)
    expect(name_input).to_have_value(slug)
    save = page.get_by_role("button", name="Save", exact=True)

    name_input.fill(label)
    with expect_rpc(
        page, "UpdateResource", lambda body: body.get("name") == label
    ) as saved:
        save.click()
    assert saved.value.ok, saved.value.text()
    expect(page.get_by_text(f"Saved {label}", exact=True)).to_be_visible()
    expect(page.get_by_role("heading", level=1)).to_have_text(label)
    assert updates == [{"resourceId": resource, "name": label}], updates
    stored = sql(
        state, f"SELECT slug || '|' || name FROM resources WHERE id='{resource}';"
    )
    assert stored == f"{slug}|{label}", stored
    assert not errors, errors
    context.close()

    # At phone width with larger text, Save is reachable by scrolling and saves the edit.
    context, page, errors = open_page(browser, state=state, narrow=True)
    page.goto(base + "?env=production&tab=settings")
    page.evaluate("document.documentElement.style.fontSize = '24px'")
    name_input = page.locator("#set-general").get_by_role(
        "textbox", name="Name", exact=True
    )
    expect(name_input).to_have_value(label)
    zoomed_label = "Zoomed Shop"
    name_input.fill(zoomed_label)
    save = page.get_by_role("button", name="Save", exact=True)
    expect(save).to_be_enabled()
    save.scroll_into_view_if_needed()
    expect(save).to_be_in_viewport()
    with expect_rpc(
        page,
        "UpdateResource",
        lambda body: (
            body.get("resourceId") == resource and body.get("name") == zoomed_label
        ),
    ) as saved:
        save.click()
    assert saved.value.ok, saved.value.text()
    expect(page.get_by_text(f"Saved {zoomed_label}", exact=True)).to_be_visible()
    expect(page.get_by_role("heading", level=1)).to_have_text(zoomed_label)
    assert not errors, errors
    context.close()
print("PASS: renaming a resource saves only its name and keeps its slug")

_, resource, base = seed_settings_resource(state, "policy")
workspace = state["workspaces"]["acme/shared"]


def stored():
    return sql(
        state,
        "SELECT concat_ws(',', restart_policy, max_restarts, deploy_timeout_seconds) "
        f"FROM resource_environments WHERE resource_id='{resource}' "
        f"AND environment_id=(SELECT id FROM environments WHERE workspace_id='{workspace}' AND slug='production');",
    )


with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    deployments = []

    def create_deployment(route):
        deployments.append(route.request.post_data_json)
        route.abort()

    context.route(
        "**/loco.deployment.v1.DeploymentService/CreateDeployment", create_deployment
    )
    page.goto(base + "?env=production&tab=settings")
    section = page.locator("#set-deployment")
    expect(section).to_be_visible()
    policy = section.get_by_role("group", name="Restart policy")
    limit = section.get_by_label("Restart limit", exact=True)
    timeout = section.get_by_label("Deploy timeout", exact=True)
    expect(
        policy.get_by_role("button", name="On failure", exact=True)
    ).to_have_attribute("aria-pressed", "true")
    expect(limit).to_have_value("2")
    expect(timeout).to_have_value("600")
    expect(section.get_by_role("switch")).to_have_count(0)

    save = page.get_by_role("button", name="Save", exact=True)

    # The API owns the bounds: an out-of-range limit saves and comes back with its message.
    timeout.fill("300")
    limit.fill("6")
    with expect_rpc(
        page, "UpdateResource", lambda body: body.get("resourceId") == resource
    ) as rejected:
        save.click()
    assert rejected.value.status == 400, rejected.value.status
    expect(section.get_by_text("must be between 1 and 5", exact=False)).to_be_visible()
    assert stored() == "", stored()

    limit.fill("3")
    with expect_rpc(
        page, "UpdateResource", lambda body: body.get("resourceId") == resource
    ) as completed:
        save.click()
    assert completed.value.ok, completed.value.text()
    sent = completed.value.request.post_data_json["failurePolicy"]
    assert sent == {
        "restartPolicy": "RESTART_POLICY_ON_FAILURE",
        "maxRestarts": 3,
        "deployTimeoutSeconds": 300,
    }, sent
    expect(page.get_by_text("No redeploy needed.", exact=False)).to_be_visible()
    assert stored() == "on-failure,3,300", stored()

    policy.get_by_role("button", name="Never", exact=True).click()
    expect(limit).to_have_count(0)
    expect(
        section.get_by_text("A replica that exits stops a new version", exact=False)
    ).to_be_visible()
    expect(page.get_by_text("1 unsaved change", exact=True)).to_be_visible()
    with expect_rpc(
        page, "UpdateResource", lambda body: body.get("resourceId") == resource
    ) as completed:
        save.click()
    assert completed.value.ok, completed.value.text()
    assert stored() == "never,300", stored()

    page.reload()
    expect(policy.get_by_role("button", name="Never", exact=True)).to_have_attribute(
        "aria-pressed", "true"
    )
    expect(timeout).to_have_value("300")
    expect(limit).to_have_count(0)
    assert deployments == [], deployments
    assert not errors, errors
    context.close()
print(
    "PASS: the restart policy and deploy timeout save without a redeploy and survive a reload"
)

name, resource, base = seed_settings_resource(state, "unsaved")
display_name = "Unsaved Shop"
sql(state, f"UPDATE resources SET name='{display_name}' WHERE id='{resource}';")

with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    dialogs = []
    page.on("dialog", lambda dialog: (dialogs.append(dialog.type), dialog.accept()))
    page.goto(base + "?env=staging&range=zzz&tab=nope")
    expect(page).to_have_url(re.compile(re.escape(base) + r"\?env=production$"))
    page.goto(base + "?env=production&tab=settings")
    guard = page.get_by_role("alertdialog", name="Discard unsaved changes?")
    page.locator("#set-health").get_by_role("textbox").first.fill("/again")
    expect(page.get_by_text("1 unsaved change", exact=True)).to_be_visible()
    page.reload()
    assert dialogs == ["beforeunload"], dialogs

    page.locator("#set-health").get_by_role("textbox").first.fill("/deleted")
    page.get_by_role("button", name="Delete resource", exact=True).click()
    delete = page.get_by_role("alertdialog", name=f"Delete {display_name}", exact=True)
    delete.get_by_role("textbox").fill(display_name)
    delete.get_by_role("button", name=f"Delete {display_name}", exact=True).click()
    expect(page).to_have_url(
        base.rsplit("/resource/", 1)[0] + "/resources?env=production"
    )
    expect(guard).to_have_count(0)
    assert not errors, errors
    context.close()
print("PASS: unsaved settings ask before navigation and reload")

workspace = state["workspaces"]["acme/shared"]
org = state["orgs"]["acme"]["id"]
defaults = call(state, "loco.config.v1.ConfigService/GetConfig", {})["serviceDefaults"]
regions = ("us-ca-1", "us-va-1")
source_commit = {"sha": "a" * 40, "dirty": True}
clusters = {region: evidence.seed_cluster(state, region) for region in regions}


def resource_fixture():
    name = "scaling-" + uuid.uuid4().hex[:8]
    runtime = {
        "platform": "linux/amd64",
        "build": {"type": "image", "image": "registry.example.com/app:1"},
        "port": 8080,
        "observability": defaults["observability"],
        "regions": {
            region: {
                "cpu": "100m",
                "memory": "128Mi",
                "minReplicas": 1,
                "maxReplicas": 1,
            }
            for region in regions
        },
    }
    resource = evidence.seed_resources(
        state,
        [
            {
                "workspace": "acme/shared",
                "name": name,
                "deployments": [
                    {
                        "environment": "production",
                        "spec": runtime,
                        "placements": {
                            region: {"cluster": cluster}
                            for region, cluster in clusters.items()
                        },
                    }
                ],
            }
        ],
    )[f"acme/shared/{name}"]
    sql(
        state,
        f"UPDATE deployments SET commit_sha='{source_commit['sha']}', commit_dirty=true WHERE resource_id='{resource}';",
    )
    return resource


with session(out) as browser:
    resource = resource_fixture()
    live = f"SELECT deployment_id FROM live_deployment_placements WHERE resource_id='{resource}'"
    context, page, errors = open_page(browser, state=state)
    page.goto(
        state["ui_url"]
        + f"/org/{org}/wks/{workspace}/resource/{resource}?env=production&tab=settings"
    )
    section = page.locator("#set-scaling")
    autoscaling = section.get_by_role("switch", name="Autoscaling", exact=True)
    cpu_target = section.get_by_role("slider", name="CPU target (%)", exact=True)
    autoscaling.click()
    section.get_by_role("button", name="Increase maximum replicas", exact=True).click()
    cpu_target.focus()
    page.keyboard.press("ArrowLeft")
    target = defaults["cpuTarget"] - 5
    save = page.get_by_role("button", name="Save & redeploy", exact=True)

    def stored_regions():
        return json.loads(
            sql(
                state,
                f"SELECT spec FROM resource_environments WHERE resource_id='{resource}' AND environment_id=(SELECT id FROM environments WHERE workspace_id='{workspace}' AND slug='production');",
            )
        )["regions"]

    def save_and_settle():
        with expect_rpc(
            page, "UpdateResource", lambda body: body.get("resourceId") == resource
        ) as completed:
            save.click()
        assert completed.value.ok, completed.value.text()
        completed.value.finished()
        expect(page.get_by_role("button", name="Discard", exact=True)).to_have_count(0)
        expect(page.get_by_text("Saved scaling-", exact=False)).to_be_visible()

    save_and_settle()
    page.reload()
    expect(
        section.get_by_role("group", name="Maximum replicas", exact=True)
    ).to_contain_text("3")
    expect(cpu_target).to_have_value(str(target))
    for region in regions:
        assert stored_regions()[region]["scalers"] == {
            "enabled": True,
            "cpuTarget": target,
        }
    commits = sql(
        state,
        f"SELECT DISTINCT commit_sha || ':' || commit_dirty FROM deployments WHERE id IN ({live});",
    )
    assert commits == f"{source_commit['sha']}:true", commits

    cpu_target.focus()
    page.keyboard.press("ArrowLeft")
    save_and_settle()
    for region in regions:
        assert stored_regions()[region]["scalers"]["cpuTarget"] == target - 5

    section.get_by_role("button", name="Decrease maximum replicas", exact=True).click()
    autoscaling.click()
    save_and_settle()
    for region in regions:
        fixed = stored_regions()[region]
        assert fixed["minReplicas"] == fixed["maxReplicas"] == 1, fixed
        assert not fixed.get("scalers", {}).get("enabled", False), fixed
    assert not errors, errors
    context.close()
print("PASS: scaling persists across regions and preserves source commits")
