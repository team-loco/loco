import argparse
import re
import uuid
from datetime import UTC, datetime
from functools import partial
from pathlib import Path
from urllib.parse import urlparse

import evidence
from harness import (
    expect_rpc,
    load_state,
    open_page as new_page,
    repo,
    session,
    sql,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Create a cron job from the resources page and open its page against an isolated API"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/new-cron"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
state = load_state(
    args, "new-cron", "tests/ui/fixtures/deployment-history/scenario.json"
)
workspace = state["workspaces"]["acme/shared"]
org = state["orgs"]["acme"]["id"]
suffix = uuid.uuid4().hex[:6]
sql(state, "UPDATE clusters SET is_active=false WHERE provider='fixture';")
for region, health in (("us-ca-1", "healthy"), ("us-va-1", "healthy")):
    evidence.seed_cluster(
        state,
        region,
        name=f"{region}-{suffix}",
        domains=["apps.e2e.test"],
        health=health,
        default=region == "us-ca-1",
    )
base = state["ui_url"] + f"/org/{org}/wks/{workspace}"
open_page = partial(new_page, state=state)
name = "nightly-backup"

with session(out) as browser:
    context, page, errors = open_page(browser, "owner")
    page.clock.set_fixed_time(datetime.now(UTC))
    context.route(
        "**/loco.deployment.v1.DeploymentService/ResolveImage",
        lambda route: route.fulfill(
            json={"image": "example.invalid/backup@sha256:" + "a" * 64}
        ),
    )
    context.route(
        "**/loco.deployment.v1.DeploymentService/CreateDeployment",
        lambda route: route.fulfill(json={"deploymentId": str(uuid.uuid4())}),
    )
    context.route(
        "**/loco.resource.v1.ResourceService/TriggerCronRun",
        lambda route: route.fulfill(json={"runs": []}),
    )
    context.route(
        "**/loco.resource.v1.ResourceService/SetCronPaused",
        lambda route: route.fulfill(json={}),
    )
    blocker = str(uuid.uuid4())
    missed_run = {
        "id": str(uuid.uuid4()),
        "region": "us-ca-1",
        "trigger": "CRON_RUN_TRIGGER_SCHEDULE",
        "scheduledAt": datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "outcome": "CRON_RUN_OUTCOME_MISSED",
        "missedReason": "CRON_MISSED_REASON_STILL_RUNNING",
        "blockedByRunId": blocker,
    }
    context.route(
        "**/loco.resource.v1.ResourceService/ListCronRuns*",
        lambda route: route.fulfill(json={"runs": [missed_run]}),
    )
    page.goto(base + "/resources?env=production")
    page.get_by_role("button", name="New resource", exact=True).click()
    page.get_by_role("menuitem", name="New cron job", exact=True).click()
    dialog = page.get_by_role("dialog", name="New cron job", exact=True)
    dialog.get_by_role("textbox", name="Container image", exact=True).fill(
        "example.invalid/backup:1"
    )
    dialog.get_by_role("textbox", name="Name", exact=True).fill(name)
    schedule = dialog.get_by_role("textbox", name="Schedule", exact=True)
    schedule.fill("0 3 * * *")
    expect(dialog.get_by_text("Every day at 03:00", exact=True)).to_be_visible()

    warning = dialog.get_by_text(
        "so it must be safe to run more than once", exact=False
    )
    expect(warning).to_have_count(0)
    dialog.get_by_role("button", name="us-va-1", exact=True).click()
    expect(warning).to_be_visible()
    dialog.get_by_role("button", name="us-va-1", exact=True).click()
    expect(warning).to_have_count(0)

    with (
        expect_rpc(
            page,
            "CreateResource",
            lambda body: (
                body.get("name") == name and body.get("type") == "RESOURCE_TYPE_CRON"
            ),
        ) as created,
        expect_rpc(
            page, "CreateDeployment", lambda body: "cron" in body.get("spec", {})
        ),
    ):
        dialog.get_by_role("button", name="Create cron job", exact=True).click()
    cron = created.value.request.post_data_json["spec"]["cron"]
    assert cron["schedule"] == "0 3 * * *", cron
    assert list(cron["regions"]) == ["us-ca-1"], cron

    expect(page).to_have_url(re.compile(r"/resource/[0-9a-f-]+\?env=production$"))
    resource = urlparse(page.url).path.rsplit("/", 1)[-1]
    assert sql(state, f"SELECT type FROM resources WHERE id='{resource}';") == "cron"
    expect(page.get_by_role("heading", level=1)).to_have_text(name)
    expect(page.get_by_role("button", name="Run now", exact=True)).to_be_visible()
    expect(page.get_by_text("Every day at 03:00", exact=True)).to_be_visible()
    expect(page.get_by_text("Cron", exact=True)).to_be_visible()
    # A missed run shows inline among the runs with the run that was still going.
    missed_row = page.get_by_role("row").filter(has_text="Missed")
    expect(missed_row).to_contain_text(f"Run {blocker[-8:]} was still going")
    # One switch picks the history: Runs, Deployments or Builds.
    history = page.get_by_role("tablist", name="History", exact=True)
    expect(history.get_by_role("tab")).to_have_text(["Runs", "Deployments", "Builds"])
    # The runs table offers more columns than it shows.
    page.get_by_role("button", name="Add a column", exact=True).click()
    expect(
        page.get_by_role("menuitemcheckbox", name="Version", exact=True)
    ).to_be_visible()
    page.keyboard.press("Escape")
    page.get_by_role("button", name="Run now", exact=True).click()
    run_dialog = page.get_by_role("alertdialog")
    expect(run_dialog).to_contain_text(f"Run {name} now?")
    expect(run_dialog).to_contain_text("Runs in us-ca-1")
    with expect_rpc(
        page,
        "TriggerCronRun",
        lambda body: body.get("resourceId") == resource and "region" not in body,
    ):
        run_dialog.get_by_role("button", name="Run now", exact=True).click()
    with expect_rpc(
        page,
        "SetCronPaused",
        lambda body: body.get("resourceId") == resource and body.get("paused") is True,
    ):
        page.get_by_role("button", name="More actions", exact=True).click()
        page.get_by_role("menuitem", name="Pause schedule", exact=True).click()
    # The dashboard lists the job in its Crons section, and the resources page tags it.
    page.goto(base + "?env=production")
    crons = page.get_by_role("table", name="Crons")
    expect(crons.get_by_role("row").filter(has_text=name)).to_be_visible()
    expect(
        crons.get_by_role("row").filter(has_text="Every day at 03:00")
    ).to_be_visible()
    page.goto(base + "/resources?env=production&q=" + name)
    expect(
        page.get_by_role("row").filter(has_text=name).get_by_text("Cron", exact=True)
    ).to_be_visible()
    assert not errors, errors
    context.close()

    # Saving or creating waits for the workspace names, so the duplicate check always runs.
    def hold_names(context):
        held = []
        holding = [True]

        def handle(route):
            if holding[0]:
                held.append(route)
            else:
                route.continue_()

        context.route(
            "**/loco.resource.v1.ResourceService/ListWorkspaceResources", handle
        )

        def release():
            holding[0] = False
            for route in held:
                route.continue_()

        return release

    context, page, errors = open_page(browser, "owner")
    release = hold_names(context)
    page.goto(base + f"/resource/{resource}?env=production&tab=settings")
    expect(
        page.get_by_role("navigation", name="Settings sections", exact=True)
    ).to_be_visible()
    general = page.locator("#set-general")
    general.get_by_role("textbox", name="Name", exact=True).fill("renamed-backup")
    save = page.get_by_role("button", name="Save", exact=True)
    expect(save).to_be_disabled()
    save.locator("xpath=..").hover()
    expect(
        page.get_by_text("Resource names must load before saving.", exact=True)
    ).to_be_visible()
    release()
    expect(save).to_be_enabled()
    assert not errors, errors
    context.close()

    context, page, errors = open_page(browser, "owner")
    release = hold_names(context)
    page.goto(base + "/resources?env=production")
    page.get_by_role("button", name="New resource", exact=True).click()
    page.get_by_role("menuitem", name="New cron job", exact=True).click()
    dialog = page.get_by_role("dialog", name="New cron job", exact=True)
    dialog.get_by_role("textbox", name="Container image", exact=True).fill(
        "example.invalid/other:1"
    )
    create = dialog.get_by_role("button", name="Create cron job", exact=True)
    expect(create).to_be_disabled()
    release()
    expect(create).to_be_enabled()
    assert not errors, errors
    context.close()
