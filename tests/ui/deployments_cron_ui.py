import argparse
import re
import uuid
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
parser.add_argument("--out", default=str(repo / "tests/ui/out/deployments-cron"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
state = load_state(
    args, "deployments-cron", "tests/ui/fixtures/deployment-history/scenario.json"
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

image = next(
    line.split()[1]
    for line in (repo / "tests/e2e/fixtures/public-image/Dockerfile")
    .read_text()
    .splitlines()
    if line.startswith("FROM ")
)

with session(out) as browser:
    context, page, errors = open_page(browser, "owner")
    page.goto(base + "/resources?env=production")
    page.get_by_role("button", name="New resource", exact=True).click()
    page.get_by_role("menuitem", name="New cron job", exact=True).click()
    dialog = page.get_by_role("dialog", name="New cron job", exact=True)
    dialog.get_by_role("textbox", name="Container image", exact=True).fill(image)
    dialog.get_by_role("textbox", name="Name", exact=True).fill(name)
    schedule = dialog.get_by_role("textbox", name="Schedule", exact=True)
    schedule.fill("0 3 * * *")
    expect(dialog.get_by_text("At 03:00", exact=True)).to_be_visible()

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
        ) as deployed,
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
    expect(page.get_by_text("At 03:00", exact=True)).to_be_visible()
    expect(page.get_by_text("Cron", exact=True)).to_be_visible()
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
    expect(page.get_by_text("At 03:00", exact=True)).to_be_visible()
    # The dashboard lists the job in its Crons section, and the resources page tags it.
    page.goto(base + "?env=production")
    crons = page.get_by_role("table", name="Crons")
    expect(crons.get_by_role("row").filter(has_text=name)).to_be_visible()
    expect(crons.get_by_role("row").filter(has_text="At 03:00")).to_be_visible()
    page.goto(base + "/resources?env=production&q=" + name)
    expect(
        page.get_by_role("row").filter(has_text=name).get_by_text("Cron", exact=True)
    ).to_be_visible()
    assert not errors, errors
    context.close()

print("PASS: create, deploy and reload a cron job through the real API")
