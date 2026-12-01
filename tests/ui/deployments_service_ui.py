import argparse
import json
import re
import uuid
from functools import partial
from pathlib import Path
from urllib.parse import urlparse

from harness import (
    call,
    evidence,
    expect_rpc,
    load_state,
    open_page as new_page,
    repo,
    session,
    sql,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Create and deploy a service from the resources page against an isolated API"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/deployments-service"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
state = load_state(
    args, "deployments-service", "tests/ui/fixtures/deployment-history/scenario.json"
)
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
        ("eu-north-1", "unhealthy"),
    )
}
sql(
    state,
    f"UPDATE cluster_heartbeats SET last_heartbeat=NOW()-INTERVAL '1 day' WHERE cluster_id='{clusters['unhealthy']}';",
)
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
with session(out) as browser:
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
