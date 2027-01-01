import argparse
import re
import time
from pathlib import Path

from harness import (
    expect_check,
    expect_rpc,
    load_state,
    open_page,
    repo,
    session,
    sql,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Exercise runtime event browsing, filters and subscriptions"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/events-ui"))
args = parser.parse_args()
state = load_state(args, "events-ui", "tests/ui/fixtures/activity-drawer/scenario.json")
workspace = state["workspaces"]["acme/shared"]
resource = state["resources"]["acme/shared/svc-1"]
org = state["orgs"]["acme"]["id"]
environment = sql(
    state,
    f"SELECT id FROM environments WHERE workspace_id='{workspace}' AND slug='production'",
)
base = f"/org/{org}/wks/{workspace}"
sql(
    state,
    f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,subject_type,data,occurred_at)
VALUES ('resource.degraded','{org}','{workspace}','{resource}','{environment}','agent','resource',jsonb_build_object('region','us-ca-1'),NOW()-INTERVAL '1 minute'),
('deployment.ready','{org}','{workspace}','{resource}','{environment}','agent','deployment',jsonb_build_object('region','us-ca-1'),NOW()-INTERVAL '3 minutes');""",
)
# A resource grant can list its events without workspace read access.
reader = state["users"]["reader"]["id"]
sql(
    state,
    f"INSERT INTO user_scopes(user_id,entity_type,entity_id,scope) VALUES('{reader}','resource','{resource}','read') ON CONFLICT DO NOTHING",
)
out = Path(args.out)
with session(out) as browser:
    context, page, errors = open_page(browser, state=state, now=time.time())
    page.goto(state["ui_url"] + base + "/observability?view=events")
    events = page.get_by_role("region", name="Events", exact=True)
    live = page.locator("[data-live-button]")
    expect(live).to_have_attribute("aria-pressed", "true")
    expect(live).to_have_text("Pause")
    # A normal event updates broader counts even while the table shows only errors.
    events.get_by_role("button", name=re.compile(r"^Errors")).click()
    all_events = events.get_by_role("button", name=re.compile(r"^All"))
    expect(all_events).to_contain_text(re.compile(r"\d+"))
    before_count = int(re.search(r"\d+", all_events.inner_text()).group())
    sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,subject_type,subject_id,message,data)
VALUES('resource.recovered','{org}','{workspace}','{resource}','{environment}','api','resource','{resource}','Recovered after reconnect',
jsonb_build_object('region','us-ca-2'));""",
    )
    expect(all_events).to_contain_text(str(before_count + 1), timeout=15000)
    expect(
        events.get_by_role("row", name="Recovered in us-ca-2", exact=True)
    ).to_have_count(0)
    all_events.click()
    expect(
        events.get_by_role("row", name="Recovered in us-ca-2", exact=True)
    ).to_be_visible(timeout=15000)
    # Mount directly on an older page: published history is already viewed, not new.
    sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,message,data,occurred_at)
SELECT 'resource.recovered','{org}','{workspace}','{resource}','{environment}','api','Published history '||n,jsonb_build_object('region','history'),NOW()-INTERVAL '3 minutes'
FROM generate_series(1,30) n;""",
    )
    page.goto(state["ui_url"] + base + "/observability?view=events&live=0")
    events.get_by_role("button", name="Next page", exact=True).click()
    expect(events.get_by_text("Page 2", exact=True)).to_be_visible()
    older_url = page.url.replace("&live=0", "")
    with expect_rpc(
        page,
        "ListEvents",
        lambda body: bool(body.get("followCursor") and body.get("includeTotalCount")),
    ) as unread:
        page.goto(older_url)
    assert unread.value.json().get("totalCount", 0) == 0, unread.value.json()
    expect(
        events.get_by_role("button", name=re.compile(r"^\d+ new events?$"))
    ).to_have_count(0)
    # An event whose transaction timestamp predates mount still counts after publication.
    sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,message,data,occurred_at)
VALUES('resource.recovered','{org}','{workspace}','{resource}','{environment}','api','Late transaction',jsonb_build_object('region','late-commit'),NOW()-INTERVAL '2 minutes');""",
    )
    events.get_by_role("button", name="1 new event", exact=True).click(timeout=15000)
    expect(
        events.get_by_role("row", name="Recovered in late-commit", exact=True)
    ).to_be_visible()
    # Finish the prior case's reads before establishing a new connection baseline.
    live = page.locator("[data-live-button]")
    live.click()
    expect(live).to_have_attribute("aria-pressed", "false")
    page.evaluate(
        "() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))"
    )
    prior_requests = page.requests()
    for request in prior_requests:
        if request.url.endswith("/ListEvents") and request.timing["responseEnd"] < 0:
            response = request.response()
            if response is not None:
                response.finished()
    with expect_rpc(
        page,
        "ListEvents",
        lambda body: body.get("pageSize") == 25 and not body.get("pageToken"),
    ) as resumed_history:
        live.click()
    assert resumed_history.value.request not in prior_requests
    resumed_history.value.finished()
    live.click()
    expect(live).to_have_attribute("aria-pressed", "false")
    sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,message,data)
VALUES('resource.recovered','{org}','{workspace}','{resource}','{environment}','api','Paused update',jsonb_build_object('region','paused-update'));""",
    )
    page.clock.run_for(31_000)
    expect(
        events.get_by_role("row", name="Recovered in paused-update", exact=True)
    ).to_have_count(0)
    with expect_check(
        page, "ListEvents", lambda body: len(body.get("events", [])) == 1
    ):
        live.click()
    expect(
        events.get_by_role("row", name="Recovered in paused-update", exact=True)
    ).to_be_visible(timeout=15000)
    # A historical range constrains both its checks and its unread-count request.
    history_end = int(time.time() * 1000) - 60_000
    page.goto(
        state["ui_url"]
        + base
        + f"/observability?view=events&from={history_end - 600_000}&to={history_end}"
    )
    with expect_rpc(
        page, "ListEvents", lambda body: bool(body.get("pageToken"))
    ) as cached_history:
        events.get_by_role("button", name="Next page", exact=True).click()
    cached_input = cached_history.value.request.post_data_json
    expect(events.get_by_text("Page 2", exact=True)).to_be_visible()
    cached_history_url = page.url
    # Leave through the router so the successfully loaded older page remains cached.
    page.get_by_role("link", name="Logs", exact=True).click()
    expect(page).to_have_url(re.compile(r"view=logs"))
    sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,message,data,occurred_at)
VALUES('resource.recovered','{org}','{workspace}','{resource}','{environment}','api','Published before remount',jsonb_build_object('region','before-remount'),NOW()-INTERVAL '2 minutes');""",
    )
    held_history = []
    bootstrap_requests = []

    def watch_bootstrap(request):
        if not request.url.endswith("/ListEvents"):
            return
        body = request.post_data_json
        if body.get("followCursor") and not body.get("types"):
            bootstrap_requests.append(request.url)

    page.on("request", watch_bootstrap)

    def hold_history(route):
        if route.request.post_data_json.get("pageToken"):
            held_history.append(route)
        else:
            route.continue_()

    history_rpc = "**/loco.event.v1.EventService/ListEvents"
    page.route(history_rpc, hold_history)
    with page.expect_request(
        lambda request: (
            request.url.endswith("/ListEvents")
            and bool(request.post_data_json.get("pageToken"))
        )
    ):
        page.go_back()
    expect(page).to_have_url(cached_history_url)
    # The fresh history response is held: these rows can only come from the cache.
    expect(
        events.get_by_role("row", name="Recovered in history", exact=True).first
    ).to_be_visible()
    assert held_history, "fresh history request was not held"
    assert held_history[0].request.post_data_json == cached_input
    page.evaluate(
        "() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))"
    )
    assert not bootstrap_requests, bootstrap_requests
    with expect_rpc(
        page,
        "ListEvents",
        lambda body: bool(body.get("followCursor") and body.get("includeTotalCount")),
    ) as historical_unread:
        for route in held_history:
            route.continue_()
        page.unroute(history_rpc, hold_history)
    page.remove_listener("request", watch_bootstrap)
    count_input = historical_unread.value.request.post_data_json
    assert "endTime" in count_input, count_input
    assert historical_unread.value.json().get("totalCount", 0) == 0
    sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,message,data)
VALUES('resource.recovered','{org}','{workspace}','{resource}','{environment}','api','Outside historical range',jsonb_build_object('region','outside-range'));""",
    )
    with expect_check(page, "ListEvents") as out_of_range:
        pass
    assert not out_of_range.value.json().get("events"), out_of_range.value.json()
    expect(
        events.get_by_role("button", name=re.compile(r"^\d+ new events?$"))
    ).to_have_count(0)
    assert not errors, errors
    context.close()
    context, page, errors = open_page(browser, user="reader", state=state)
    page.goto(
        state["ui_url"] + base + "/observability?view=events&live=0&q=region:us-ca-1"
    )
    page.get_by_role("region", name="Events", exact=True).get_by_role(
        "row", name="Degraded in us-ca-1", exact=True
    ).first.click()
    drawer = page.get_by_role("dialog", name="Degraded in us-ca-1", exact=True)
    expect(drawer).to_be_visible()
    expect(drawer.get_by_role("link", name="Subscribe", exact=True)).to_have_count(0)
    with expect_check(page, "ListEvents"):
        page.goto(state["ui_url"] + base + "/observability?view=events")
    sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,subject_type,subject_id,message,data)
VALUES('resource.recovered','{org}','{workspace}','{resource}','{environment}','api','resource','{resource}','Recovered for resource reader',
jsonb_build_object('region','us-ca-3'));""",
    )
    expect(
        page.get_by_role("row", name="Recovered in us-ca-3", exact=True)
    ).to_be_visible(timeout=15000)
    expect(page.get_by_text("Live updates disconnected", exact=True)).to_have_count(0)
    assert not errors, errors
    context.close()
print(
    "PASS: ungrouped events, severity, drawer navigation, copying and subscription links",
    flush=True,
)
