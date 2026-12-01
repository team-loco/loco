import argparse
import collections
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

parser = argparse.ArgumentParser(
    description="Check resource journeys through the real API"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/resource"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
state = load_state(
    args, "resource", "tests/ui/fixtures/deployment-history/scenario.json"
)


def check_transport(state, browser):
    workspace = state["workspaces"]["acme/shared"]
    org = state["orgs"]["acme"]["id"]
    name = "load-" + uuid.uuid4().hex[:8]
    resource = evidence.seed_resources(
        state,
        [
            {
                "workspace": "acme/shared",
                "name": name,
                "deployments": [
                    {
                        "environment": "production",
                        "age": "1 hour",
                        "placements": {"us-ca-1": {}},
                        "spec": {
                            "platform": "linux/amd64",
                            "observability": {"injectOtel": True},
                            "build": {
                                "type": "image",
                                "image": "registry.example.com/shop:latest",
                            },
                            "port": 8080,
                            "regions": {
                                "us-ca-1": {
                                    "cpu": "500m",
                                    "memory": "512Mi",
                                    "minReplicas": 1,
                                    "maxReplicas": 1,
                                }
                            },
                        },
                    }
                ],
            }
        ],
    )[f"acme/shared/{name}"]

    RPC = re.compile(r"/loco\.\w+\.v1\.\w+/(\w+)(?:\?|$)")
    ONCE = (
        "GetConfig",
        "GetScopes",
        "ListUserOrgs",
        "ListOrgWorkspaces",
        "ListEnvironments",
        "GetOrg",
        "GetResource",
        "ListWorkspaceResources",
        "GetDeployment",
    )
    url = (
        state["ui_url"]
        + f"/org/{org}/wks/{workspace}/resource/{resource}?env=production"
    )
    context, page, errors = open_page(browser, state=state)
    calls = []
    methods = {}

    def record(request):
        rpc = RPC.search(request.url)
        if rpc:
            calls.append((rpc.group(1), request.post_data or ""))
            methods[rpc.group(1)] = request.method

    page.on("request", record)
    with expect_rpc(page, "GetDeployment", lambda body: True):
        page.goto(url)
    expect(page.get_by_role("region", name="Metrics", exact=True)).to_be_visible()
    page.wait_for_timeout(3000)
    counts = collections.Counter(calls)
    repeated = {call[0]: n for call, n in counts.items() if n > 1}
    assert not repeated, repeated
    assert collections.Counter(c[0] for c in calls)["WatchDeployment"] == 1, calls
    for method in ONCE:
        assert any(c[0] == method for c in calls), (method, calls)
    assert methods["GetConfig"] == "GET", methods
    assert {m for name, m in methods.items() if name != "GetConfig"} == {"POST"}, (
        methods
    )
    assert not errors, errors
    context.close()

    # The workspace URL names its environment while the resource list still loads.
    context, page, _ = open_page(browser, state=state)
    listing = []
    context.route(
        "**/loco.resource.v1.ResourceService/ListWorkspaceResources",
        lambda route: listing.append(route),
    )
    page.goto(state["ui_url"] + f"/org/{org}/wks/{workspace}")
    expect(page).to_have_url(re.compile(r"[?&]env=production(&|$)"))
    assert listing, "the resource list loaded before the check"
    context.close()


def check_details(state, browser):
    workspace = state["workspaces"]["acme/shared"]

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
    name = "details-" + uuid.uuid4().hex[:8]
    resource = evidence.seed_resources(
        state,
        [
            {
                "workspace": "acme/shared",
                "name": name,
                "service": {
                    "routing": {"port": 8080},
                    "regions": {
                        "us-ca-1": {
                            "enabled": True,
                            "cpu": "500m",
                            "memory": "512Mi",
                            "minReplicas": 1,
                            "maxReplicas": 1,
                        }
                    },
                },
            }
        ],
    )[f"acme/shared/{name}"]
    deployment = str(uuid.uuid4())
    image = f"registry.example.com/recommendation-{resource}:{deployment}"
    runtime = {
        "platform": "linux/amd64",
        "observability": {"injectOtel": True},
        "build": {"type": "image", "image": image},
        "port": 8080,
        "env": {"MODE": "production", "API_BASE_URL": "https://api.example.test"},
        "regions": {
            "us-ca-1": {
                "cpu": "500m",
                "memory": "512Mi",
                "minReplicas": 1,
                "maxReplicas": 1,
            }
        },
        "healthCheck": {
            "path": "/health",
            "initialDelaySeconds": 5,
            "intervalSeconds": 10,
            "timeoutSeconds": 2,
            "failureThreshold": 3,
        },
    }
    evidence.seed_deployments(
        state,
        resource,
        [
            {
                "id": deployment,
                "environment": "production",
                "spec": runtime,
                "age": "10 minutes 30 seconds",
                "placements": {"us-ca-1": {"ready_replicas": 0}},
            }
        ],
    )
    sql(
        state,
        f"UPDATE resources SET partial='recommendation', description='Ranks products for each shopper' WHERE id='{resource}';",
    )
    assert (
        call(
            state,
            "loco.resource.v1.ResourceService/GetResourceEnv",
            {"resourceId": resource, "environmentId": production},
        )["env"]["MODE"]
        == "production"
    )
    evidence.seed_domains(
        state,
        resource,
        [{"environment": "production", "domain": "details.apps.example.test"}],
    )
    base = state["ui_url"] + f"/org/{org}/wks/{workspace}/resource/{resource}"

    context, page, errors = open_page(browser, state=state)
    page.goto(base + "?tab=settings")
    general = page.locator("#set-general")
    display = general.get_by_role("textbox", name="Name", exact=True)
    expect(display).to_have_value(name)
    save = page.get_by_role("button", name="Save", exact=True)
    display.fill("   ")
    save.click()
    page.get_by_text("Enter a name", exact=True).wait_for()
    display_name = "QA Echo 🚀"
    display.fill(display_name)
    save.click()
    expect(page.get_by_text(f"Saved {display_name}", exact=True)).to_be_visible()
    expect(page.get_by_role("heading", level=1)).to_have_text(display_name)
    stored = sql(
        state,
        f"SELECT slug || '|' || name FROM resources WHERE id='{resource}';",
    )
    assert stored == f"{name}|{display_name}", stored
    delete = page.get_by_role("button", name="Delete resource", exact=True)
    delete.click()
    dialog = page.get_by_role("alertdialog", name=f"Delete {display_name}", exact=True)
    dialog.get_by_role("textbox").fill(display_name)
    dialog.get_by_role("button", name=f"Delete {display_name}", exact=True).click()
    expect(page).to_have_url(
        state["ui_url"] + f"/org/{org}/wks/{workspace}/resources?env=production"
    )
    remaining = sql(state, f"SELECT COUNT(*) FROM resources WHERE id='{resource}';")
    assert remaining == "0", remaining
    assert not errors, errors
    context.close()


def check_outside_changes(state, browser):
    org = state["orgs"]["acme"]["id"]
    workspace = state["workspaces"]["acme/shared"]
    service = {
        "routing": {"port": 8080},
        "regions": {"us-ca-1": {"enabled": True, "cpu": "100m", "memory": "128Mi"}},
    }
    resources = evidence.seed_resources(
        state,
        [
            {"workspace": "acme/shared", "name": name, "service": service}
            for name in ("outside-focus", "outside-navigate", "own-delete")
        ],
    )

    def delete(name):
        call(
            state,
            "loco.resource.v1.ResourceService/DeleteResource",
            {"resourceId": resources[f"acme/shared/{name}"]},
        )

    context, page, errors = open_page(browser, state=state)
    page.goto(state["ui_url"] + f"/org/{org}/wks/{workspace}/resources?env=production")

    def row(name):
        return page.get_by_role("link", name=name, exact=True)

    expect(row("outside-focus")).to_be_visible()
    expect(row("outside-navigate")).to_be_visible()

    delete("outside-focus")
    page.evaluate(
        "document.dispatchEvent(new Event('visibilitychange', { bubbles: true }))"
    )
    expect(row("outside-focus")).to_have_count(0)

    page.get_by_role("link", name="Dashboard", exact=True).click()
    expect(page.get_by_role("heading", level=1)).to_have_text("Dashboard")
    delete("outside-navigate")
    page.get_by_role("link", name="Resources", exact=True).click()
    expect(page.get_by_role("heading", level=1)).to_have_text("Resources")
    expect(row("outside-navigate")).to_have_count(0)
    row("own-delete").click()
    page.get_by_role("button", name="Resource settings", exact=True).click()
    page.get_by_role("button", name="Delete resource", exact=True).click()
    dialog = page.get_by_role("alertdialog")
    dialog.get_by_role("textbox").fill("own-delete")
    held_lists = []
    list_rpc = "**/loco.resource.v1.ResourceService/ListWorkspaceResources"

    def hold_complete_list(route):
        if route.request.post_data_json.get("pageSize") == 200:
            held_lists.append(route)
        else:
            route.continue_()

    context.route(list_rpc, hold_complete_list)
    confirm = dialog.get_by_role(
        "button", name=re.compile(r"^(Delete own-delete|Deleting…)$")
    )
    with page.expect_request(
        lambda request: (
            request.url.endswith("/ListWorkspaceResources")
            and request.post_data_json.get("pageSize") == 200
        )
    ):
        confirm.click()
    page.evaluate(
        "() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))"
    )
    expect(confirm).to_be_disabled()
    expect(dialog.get_by_role("textbox")).to_be_disabled()
    expect(dialog.get_by_role("button", name="Cancel", exact=True)).to_be_disabled()
    page.keyboard.press("Escape")
    expect(dialog).to_be_visible()
    with expect_rpc(
        page,
        "ListWorkspaceResources",
        lambda body: (
            body.get("workspaceId") == workspace and body.get("pageSize") == 200
        ),
    ) as refreshed_resources:
        held_lists.pop().continue_()
    context.unroute(list_rpc)
    assert refreshed_resources.value.status == 200
    deleted_id = resources["acme/shared/own-delete"]
    assert deleted_id not in {
        item["id"] for item in refreshed_resources.value.json().get("resources", [])
    }
    expect(page.get_by_role("heading", level=1)).to_have_text("Resources")
    expect(row("own-delete")).to_have_count(0)
    assert not errors, errors
    context.close()


with session(out) as browser:
    check_transport(state, browser)
    check_details(state, browser)
    check_outside_changes(state, browser)
print("PASS: resource transport, persistence and outside changes")
