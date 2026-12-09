import argparse
import re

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
    description="Check server table ordering and rejected page recovery"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
args = parser.parse_args()
state = load_state(
    args, "shell-tables", "tests/ui/fixtures/settings-labels/scenario.json"
)
org = state["orgs"]["acme"]["id"]
workspace = state["workspaces"]["acme/shared"]
base = state["ui_url"] + f"/org/{org}/wks/{workspace}"

LONG_NAME = "checkout-payments-reconciliation-worker-eu"
LONG_IMAGE = "registry.example.test/team/checkout-payments:2026.11.19-build-4812"


def runtime(image, regions):
    return {
        "observability": {"injectOtel": True, "traceSampling": 100},
        "build": {"type": "image", "image": image},
        "port": 8080,
        "regions": {
            region: {
                "cpu": "1500m",
                "memory": "3Gi",
                "minReplicas": 2,
                "maxReplicas": 6,
            }
            for region in regions
        },
    }


def seed():
    environments = call(
        state,
        "loco.environment.v1.EnvironmentService/ListEnvironments",
        {"workspaceId": workspace},
    )["environments"]
    if any(env["slug"] == "staging" for env in environments):
        return
    call(
        state,
        "loco.environment.v1.EnvironmentService/CreateEnvironment",
        {"workspaceId": workspace, "name": "Staging EU West", "slug": "staging"},
    )
    service = {
        "routing": {"port": 8080},
        "regions": {
            "us-ca-1": {
                "enabled": True,
                "cpu": "1500m",
                "memory": "3Gi",
                "minReplicas": 2,
                "maxReplicas": 6,
            }
        },
    }
    deployments = [
        {
            "environment": env,
            "status": "running",
            "spec": runtime(LONG_IMAGE, ["us-ca-1", "us-va-1"]),
        }
        for env in ("production", "staging")
    ]
    evidence.seed_resources(
        state,
        [
            {
                "workspace": "acme/shared",
                "name": name,
                "service": service,
                "deployments": deployments,
            }
            for name in (LONG_NAME, "api", "web")
        ],
    )


seed()


def production_id():
    return sql(
        state,
        f"SELECT id FROM environments WHERE workspace_id='{workspace}' AND slug='production';",
    )


def resources_table(page):
    table = page.get_by_role("table", name="Resources")
    expect(table.get_by_role("row").filter(has_text=LONG_NAME)).to_be_visible()
    return table


def ordering(page):
    # The default sort is the first environment's column: its status, read on the server.
    with expect_rpc(
        page,
        "ListWorkspaceResources",
        lambda body: (
            body.get("orderBy") == "RESOURCE_ORDER_STATUS"
            and body.get("sortEnvironmentId") == production_id()
            and "environmentId" not in body
            and body.get("pageSize") == 25
        ),
    ):
        page.goto(base + "/resources?env=production")
    table = resources_table(page)
    staging = table.get_by_role("columnheader", name="Staging EU West", exact=True)
    expect(staging).to_have_count(0)
    table.get_by_role("button", name="Add a column", exact=True).click()
    page.get_by_role("option", name="Staging EU West", exact=True).click()
    page.keyboard.press("Escape")
    expect(staging).to_be_visible()
    expect(table.get_by_role("checkbox")).to_have_count(0)
    expect(
        table.get_by_role("columnheader", name="Production", exact=True)
    ).to_have_attribute("aria-sort", "ascending")


with session(repo / "tests/ui/out/shell-tables") as browser:
    context, page, errors = open_page(browser, state=state)
    ordering(page)
    with expect_rpc(
        page,
        "ListWorkspaceResources",
        lambda body: (
            body.get("orderBy") == "RESOURCE_ORDER_STATUS"
            and body.get("sortEnvironmentId") == production_id()
            and "environmentId" not in body
            and body.get("pageSize") == 25
        ),
    ):
        page.goto(base + "?env=production")
    expect(
        page.get_by_role("table", name="Services").get_by_role(
            "link", name="api", exact=True
        )
    ).to_be_visible()
    assert not errors, errors
    context.close()
    # A link from before the tables paged by token opens the first page; the API's rejection logs a console error.
    context, page, _ = open_page(browser, state=state)
    for path, table in (
        ("/resources?env=production&page=2", "Resources"),
        ("?env=production&page=2", "Services"),
    ):
        page.goto(base + path)
        expect(
            page.get_by_role("table", name=table).get_by_role(
                "link", name="api", exact=True
            )
        ).to_be_visible()
        expect(page).not_to_have_url(re.compile(r"[?&]page="))
    context.close()

print("PASS: server table status ordering and rejected page recovery", flush=True)
