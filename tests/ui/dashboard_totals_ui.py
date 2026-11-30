import argparse
import re
from datetime import UTC, datetime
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
    held_metrics = []
    hold_metrics = False
    fail_comparison = False
    current_cutoff = datetime.now(UTC).timestamp() - 86_400

    def populated_metrics(route):
        if hold_metrics:
            held_metrics.append(route)
            return
        body = route.request.post_data_json
        end = datetime.fromisoformat(body["endTime"].replace("Z", "+00:00")).timestamp()
        if fail_comparison and end < current_cutoff:
            route.fulfill(
                status=500,
                json={"code": "internal", "message": "comparison unavailable"},
            )
            return
        start = datetime.fromisoformat(
            body["startTime"].replace("Z", "+00:00")
        ).timestamp()
        days = round((end - start) / 86_400)
        step = body["intervalSeconds"]
        points = [
            {
                "timestamp": datetime.fromtimestamp(
                    (int(end // step) - offset) * step, UTC
                ).isoformat(),
                "value": offset + (days if offset == 2 else 0),
            }
            for offset in (3, 2, 1)
        ]
        route.fulfill(
            json={
                "series": [
                    {
                        "resourceId": state["resources"]["acme/shared/svc-1"],
                        "points": points,
                    }
                ]
            }
        )

    page.route(METRICS, populated_metrics)
    page.goto(f"{base}?env=production")
    totals = page.get_by_role("region", name="Totals", exact=True)
    cards = [
        page.get_by_role("group", name=re.compile(f"^{label}: "))
        for label in ("Requests", "Errors", "Bandwidth out")
    ]
    expect(totals).to_contain_text("vs prior 24h")
    for next_range in ("7d", "30d"):
        values = [
            card.locator('[data-slot="stat-value"]').inner_text() for card in cards
        ]
        charts = [card.locator("svg").first.inner_html() for card in cards]
        comparison = cards[0].get_attribute("aria-label")
        section_boxes = page.locator("main section").evaluate_all(
            "nodes => nodes.map(node => { const box = node.getBoundingClientRect(); return [box.y, box.height]; })"
        )
        hold_metrics = True
        held_metrics.clear()
        fail_comparison = next_range == "30d"
        with page.expect_request(METRICS):
            page.get_by_role("group", name="Time range", exact=True).get_by_role(
                "button", name=next_range, exact=True
            ).click()
        expect(page).to_have_url(re.compile(f"[?&]range={next_range}"))
        expect(cards[0]).to_have_attribute("aria-label", comparison)
        for index, card in enumerate(cards):
            expect(card.locator('[data-slot="stat-value"]')).to_have_text(values[index])
            assert card.locator("svg").first.inner_html() == charts[index]
        assert (
            page.locator("main section").evaluate_all(
                "nodes => nodes.map(node => { const box = node.getBoundingClientRect(); return [box.y, box.height]; })"
            )
            == section_boxes
        )
        hold_metrics = False
        for route in held_metrics:
            populated_metrics(route)
        if fail_comparison:
            expect(cards[0]).to_have_attribute(
                "aria-label", re.compile("No prior 30d data to compare"), timeout=30_000
            )
            expect(
                page.get_by_role("alert").filter(has_text="Couldn’t load metrics")
            ).to_have_count(0)
        else:
            expect(totals).to_contain_text(f"vs prior {next_range}")
        for index, card in enumerate(cards):
            expect(card.locator('[data-slot="stat-value"]')).not_to_have_text(
                values[index]
            )
            assert card.locator("svg").first.inner_html() != charts[index]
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
