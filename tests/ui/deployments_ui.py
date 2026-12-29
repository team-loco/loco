import argparse
import re
import uuid
from pathlib import Path

from harness import (
    call,
    evidence,
    load_state,
    open_page,
    repo,
    session,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check stored deployment history and server-computed dashboard allocation"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/deployments"))
args = parser.parse_args()
state = load_state(
    args, "deployments_ui", "tests/ui/fixtures/activity-drawer/scenario.json"
)
org = state["orgs"]["acme"]["id"]
workspace = state["workspaces"]["acme/shared"]
base = f"{state['ui_url']}/org/{org}/wks/{workspace}"
call(
    state,
    "loco.environment.v1.EnvironmentService/CreateEnvironment",
    {"workspaceId": workspace, "name": "Staging", "slug": "staging"},
)
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    page.goto(f"{base}?env=production")
    allocated = page.get_by_role("group", name=re.compile(r"^Allocated: "))
    expect(allocated).to_contain_text("GiB memory")
    allocated.focus()
    allocated.evaluate(
        "node => Promise.allSettled(node.getAnimations({subtree: true}).map(animation => animation.finished))"
    )
    more = allocated.get_by_role("link", name=re.compile(r"^3 more"))
    expect(more).to_be_visible()
    expect(more).to_have_attribute("href", re.compile(r"/resources\?env=production$"))
    more.click()
    expect(page).to_have_url(re.compile(r"/resources\?env=production$"))
    page.go_back()
    expect(allocated).to_contain_text("GiB memory")
    # Full history uses real ListDeployments responses and synthetic stored deployments.
    hour_id = str(uuid.uuid4())
    failure_id = str(uuid.uuid4())
    oldest_id = str(uuid.uuid4())
    stage_id = str(uuid.uuid4())
    runtime = {
        "observability": {"injectOtel": True, "traceSampling": 100},
        "build": {"type": "image", "image": "example.invalid/history:stable"},
        "regions": {
            "us-ca-1": {
                "cpu": "100m",
                "memory": "128Mi",
                "minReplicas": 1,
                "maxReplicas": 1,
            }
        },
    }
    history_entries = [
        {"id": hour_id, "environment": "production", "age": "1 hour", "spec": runtime},
        {
            "id": failure_id,
            "environment": "production",
            "age": "3 hours",
            "status": "failed",
            "live": False,
            "spec": runtime,
        },
        *[
            {
                "id": oldest_id if index == 25 else str(uuid.uuid4()),
                "environment": "production",
                "age": f"3 days {index} minutes",
                "status": "superseded",
                "live": False,
                "spec": runtime,
            }
            for index in range(26)
        ],
        {
            "id": stage_id,
            "environment": "staging",
            "age": "1 hour",
            "status": "failed",
            "live": False,
            "spec": runtime,
        },
    ]
    history_resource = evidence.seed_resources(
        state,
        [
            {
                "workspace": "acme/shared",
                "name": "hour-old-history",
                "deployments": history_entries,
            }
        ],
    )["acme/shared/hour-old-history"]
    page.goto(base + "?env=production")
    card = page.get_by_role("region", name="Deployments", exact=True)
    expect(card.get_by_role("row").filter(has_text=hour_id[-8:])).to_be_visible()
    card.get_by_role("link", name="View all", exact=True).click()
    expect(page).to_have_url(
        re.compile(r"/activity\?env=production&kinds=deployments$")
    )
    page.goto(base + "/deployments?env=production&deploys=all")
    expect(
        page.get_by_role("heading", name="Deployments", exact=True, level=1)
    ).to_be_visible()
    table = page.get_by_role("table", name="Deployments", exact=True)
    hour = table.get_by_role("row").filter(has_text=hour_id[-8:])
    expect(hour).to_be_visible()
    page.get_by_role("button", name="Next page", exact=True).click()
    oldest = table.get_by_role("row").filter(has_text=oldest_id[-8:])
    expect(oldest).to_be_visible()
    page.get_by_role(
        "group", name="Filter deployments by status", exact=True
    ).get_by_role("button", name="Failed", exact=True).click()
    expect(page.get_by_text("Page 1", exact=True)).to_be_visible()
    expect(table.get_by_role("row").filter(has_text=failure_id[-8:])).to_be_visible()
    expect(table.get_by_role("row").filter(has_text=hour_id[-8:])).to_have_count(0)
    page.goto(base + "/deployments?env=staging&deploys=failed")
    expect(table.get_by_role("row").filter(has_text=stage_id[-8:])).to_be_visible()
    expect(table.get_by_role("row").filter(has_text=failure_id[-8:])).to_have_count(0)
    page.goto(base + "?env=production&deploys=failed")
    card = page.get_by_role("region", name="Deployments", exact=True)
    card.get_by_role("link", name="View all", exact=True).click()
    expect(page).to_have_url(
        re.compile(r"/activity\?env=production&kinds=deployments&tab=failed$")
    )
    page.goto(base + "/deployments?env=production&deploys=failed")
    expect(table.get_by_role("row").filter(has_text=failure_id[-8:])).to_be_visible()
    table.get_by_role("row").filter(has_text=failure_id[-8:]).get_by_role(
        "link", name="hour-old-history", exact=True
    ).click()
    expect(page).to_have_url(
        re.compile(rf"/resource/{history_resource}\?env=production$")
    )
    assert not errors, errors
    context.close()
print("PASS: stored deployment history and dashboard allocation")
