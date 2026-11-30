import argparse
import re
from datetime import UTC, datetime, timedelta
from pathlib import Path

from harness import expect_rpc, load_state, open_page, repo, session
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Test the dashboard summary cards: time ranges, keyboard focus, the rest of the breakdown and a failed metrics load"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/dashboard-totals"))
args = parser.parse_args()
state = load_state(
    args, "dashboard_totals_ui", "tests/ui/fixtures/activity-drawer/scenario.json"
)
org = state["orgs"]["acme"]["id"]
workspace = state["workspaces"]["acme/shared"]
base = f"{state['ui_url']}/org/{org}/wks/{workspace}"
REQUEST_ID = "00000000-0000-4000-8000-000000000009"
METRICS = "**/loco.observability.v1.ObservabilityService/QueryMetrics"
ALLOCATION = "**/loco.resource.v1.ResourceService/GetEnvironmentAllocation"
CONFIG = "**/loco.config.v1.ConfigService/GetConfig*"
SPEND = "Spend: not available yet"
failing = False


def metrics(route):
    if not failing:
        route.fulfill(json={"series": []})
        return

    route.fulfill(
        status=500,
        headers={
            "x-loco-request-id": REQUEST_ID,
            "access-control-expose-headers": "x-loco-request-id",
        },
        json={"code": "internal", "message": "metrics store down"},
    )


def multi_tenant(route):
    config = route.fetch()
    route.fulfill(
        response=config,
        json={**config.json(), "deploymentMode": "DEPLOYMENT_MODE_MULTI_TENANT"},
    )


def allocation(route):
    if failing:
        route.fulfill(status=500, json={"code": "internal", "message": "boom"})
    else:
        route.fallback()


out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    page.route(METRICS, metrics)
    page.route(ALLOCATION, allocation)
    served = []

    def config(route):
        route.fulfill(response=route.fetch())
        served.append(route)

    page.route(CONFIG, config)
    listed = []
    page.on(
        "request",
        lambda request: (
            listed.append(request.post_data_json or {})
            if request.url.endswith("/ListDeployments")
            else None
        ),
    )
    with (
        expect_rpc(page, "GetEnvironmentAllocation", lambda body: True),
        expect_rpc(
            page,
            "QueryDeploymentBuckets",
            lambda body: (
                body.get("bucketCount") == 12 and body.get("maxResourceNames") == 3
            ),
        ),
    ):
        page.goto(f"{base}?env=production")
    expect(page.get_by_role("heading", name="Overview", exact=True)).to_be_visible()
    for label in ("Requests", "Errors", "Bandwidth out"):
        card = page.get_by_role("group", name=re.compile(rf"^{label}: "))
        info = card.get_by_role("button", name=f"About {label}", exact=True)
        info.click()
        expect(
            page.get_by_role("dialog", name=f"About {label}", exact=True)
        ).to_be_visible()
        info.press("Escape")
    ranges = page.get_by_role("group", name="Time range", exact=True)
    expect(ranges.get_by_role("button")).to_have_text(["24h", "7d", "30d"])
    with expect_rpc(
        page, "QueryDeploymentBuckets", lambda body: body.get("bucketCount") == 10
    ):
        ranges.get_by_role("button", name="30d", exact=True).click()
    expect(page).to_have_url(re.compile(r"[?&]range=30d"))

    allocated = page.get_by_role("group", name=re.compile(r"^Allocated: "))
    expect(allocated).to_contain_text("GiB memory")
    allocated.focus()
    # The breakdown clips its links until it has opened.
    allocated.evaluate(
        "node => Promise.allSettled(node.getAnimations({subtree: true}).map(animation => animation.finished))"
    )
    more = allocated.get_by_role("link", name=re.compile(r"^3 more"))
    expect(more).to_be_visible()
    expect(more).to_have_attribute("href", re.compile(r"/resources\?.*sort=size\.desc"))
    # The dashboard lists only the deployments card's page of the last day.
    assert listed and all(
        body.get("pageSize") == 10 and "startTime" in body for body in listed
    ), listed
    more.click()
    expect(page).to_have_url(re.compile(r"/resources\?.*sort=size\.desc"))
    # A self-hosted install, the default, has no Spend card.
    assert served
    page.go_back()
    expect(allocated).to_contain_text("GiB memory")
    expect(page.get_by_label(SPEND)).to_have_count(0)

    failing = True
    page.goto(f"{base}?env=production")
    alert = page.get_by_role("alert").filter(has_text="Couldn’t load metrics")
    expect(alert).to_contain_text("Requests, errors and bandwidth are missing")
    expect(alert.get_by_title("Copy request ID", exact=True)).to_have_text(REQUEST_ID)
    unallocated = page.get_by_role("alert").filter(has_text="Couldn’t load allocation")
    expect(unallocated).to_be_visible()
    expect(page.get_by_role("group", name="Allocated: unavailable")).to_be_visible()
    failing = False
    alert.get_by_role("button", name="Retry", exact=True).click()
    expect(alert).to_have_count(0)
    unallocated.get_by_role("button", name="Retry", exact=True).click()
    expect(unallocated).to_have_count(0)
    expect(allocated).to_contain_text("GiB memory")
    assert not errors, errors
    context.close()

    context, page, errors = open_page(browser, state=state)
    page.route(METRICS, metrics)

    def retention(route):
        response = route.fetch()
        body = response.json()
        body["workspace"]["effectiveRetention"]["metricDays"] = 7
        route.fulfill(response=response, json=body)

    page.route("**/loco.workspace.v1.WorkspaceService/GetWorkspace*", retention)
    with expect_rpc(
        page, "QueryMetrics", lambda body: body.get("intervalSeconds") == 1440
    ):
        page.goto(f"{base}?env=production&range=30d")
    ranges = page.get_by_role("group", name="Time range", exact=True)
    expect(ranges.get_by_role("button")).to_have_text(["24h", "7d"])
    expect(page).not_to_have_url(re.compile(r"[?&]range=30d"))
    expect(ranges.get_by_role("button", name="24h", exact=True)).to_have_attribute(
        "aria-pressed", "true"
    )
    with expect_rpc(
        page, "QueryMetrics", lambda body: body.get("intervalSeconds") == 10080
    ):
        ranges.get_by_role("button", name="7d", exact=True).click()
    expect(page).to_have_url(re.compile(r"[?&]range=7d"))
    assert not errors, errors
    context.close()

    context, page, errors = open_page(browser, state=state)

    def one_day(route):
        response = route.fetch()
        body = response.json()
        body["workspace"]["effectiveRetention"]["metricDays"] = 1
        route.fulfill(response=response, json=body)

    page.route("**/loco.workspace.v1.WorkspaceService/GetWorkspace*", one_day)
    page.route(METRICS, metrics)
    metric_requests = []
    page.on(
        "request",
        lambda request: (
            metric_requests.append(request.post_data_json)
            if request.url.endswith("/QueryMetrics")
            else None
        ),
    )
    with expect_rpc(
        page, "QueryMetrics", lambda body: body.get("intervalSeconds") == 1440
    ):
        page.goto(f"{base}?env=production&range=7d")
    ranges = page.get_by_role("group", name="Time range", exact=True)
    expect(ranges.get_by_role("button")).to_have_text(["24h"])
    page.wait_for_load_state("networkidle")
    # The prior day starts before the one-day retention; the dashboard reads only the current day.
    oldest = datetime.now(UTC) - timedelta(days=1, minutes=5)
    assert all(
        datetime.fromisoformat(body["startTime"]) >= oldest for body in metric_requests
    ), metric_requests
    assert not errors, errors
    context.close()

    # The hosted multi-tenant service shows Spend once the config says so.
    context, page, errors = open_page(browser, state=state)
    page.route(METRICS, metrics)
    held = []
    page.route(CONFIG, multi_tenant)
    page.route(CONFIG, lambda route: held.append(route), times=1)
    with page.expect_request(CONFIG):
        page.goto(f"{base}?env=production")
    expect(page.get_by_role("group", name=re.compile(r"^Allocated: "))).to_be_visible()
    expect(page.get_by_label(SPEND)).to_have_count(0)
    multi_tenant(held[0])
    expect(page.get_by_label(SPEND)).to_contain_text("soon")
    assert not errors, errors
    context.close()
print("PASS: dashboard totals")
