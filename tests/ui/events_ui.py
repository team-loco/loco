import argparse
import re
import time
from pathlib import Path

from harness import (
    event_stream_input,
    expect_rpc,
    load_state,
    observe_event_batches,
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
state = load_state(args, "events-ui", "tests/ui/fixtures/events/scenario.json")
workspace = state["workspaces"]["acme/shared"]
resource = state["resources"]["acme/shared/web"]
owner = state["users"]["owner"]["id"]
org = state["orgs"]["acme"]["id"]
environment = sql(
    state,
    f"SELECT id FROM environments WHERE workspace_id='{workspace}' AND slug='production'",
)
base = f"/org/{org}/wks/{workspace}"
sql(
    state,
    f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,deployment_id,producer_type,subject_type,request_id,reason,message,data,occurred_at)
SELECT kind,'{org}','{workspace}','{resource}',CASE WHEN kind='resource.degraded' OR kind LIKE 'deployment.%' THEN '{environment}'::uuid ELSE NULL END,CASE WHEN kind='deployment.ready' OR (kind='resource.degraded' AND n=1) THEN '7c41e90a-31d2-4c8e-b5f6-0a9e8d7c6b5a'::uuid END,'agent',split_part(kind,'.',1),'req-events-ui',
CASE WHEN kind='resource.degraded' THEN CASE WHEN n=1 THEN 'restarting' ELSE 'out_of_memory' END ELSE '' END,
CASE WHEN kind='resource.degraded' THEN CASE WHEN n=1 THEN 'Back-off restarting app ' || repeat('layer-', 40) || repeat('0123456789abcdef', 12) ELSE 'The service ran out of memory. Increase its memory limit or reduce memory usage.' END WHEN kind='build.failed' THEN 'Build failed: package installation exited with code 1.' ELSE '' END,
jsonb_build_object('region','us-ca-1','environmentId','{environment}') || CASE
WHEN kind LIKE 'deployment.%' THEN jsonb_build_object('deploymentId','7c41e90a-31d2-4c8e-b5f6-0a9e8d7c6b5a')
WHEN kind='build.failed' THEN jsonb_build_object('buildId','32c7419e-0000-4000-8000-000000000001')
ELSE '{{}}'::jsonb END,NOW()-n*INTERVAL '1 minute'
FROM (VALUES(1,'resource.degraded'),(2,'resource.degraded'),(3,'deployment.ready'),(4,'deployment.failed'),(5,'build.failed')) AS records(n,kind)
ORDER BY n DESC;""",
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
    observe_event_batches(page)
    page.goto(state["ui_url"] + base + "/observability?view=events")
    events = page.get_by_role("region", name="Events", exact=True)
    live = page.locator("[data-live-button]")
    expect(live).to_have_attribute("aria-pressed", "true")
    expect(live).to_have_text("Pause")
    stream_url = "**/loco.event.v1.EventService/StreamEvents"
    page.route(
        stream_url,
        lambda route: route.fulfill(
            status=403,
            json={"code": "permission_denied", "message": "Event stream refused"},
        ),
    )
    page.reload()
    notice = page.get_by_role("status").filter(has_text="Live updates disconnected")
    expect(notice).to_contain_text("HTTP 403")
    expect(
        events.get_by_role("row", name="Deploy ready in us-ca-1", exact=True)
    ).to_be_visible()
    page.unroute(stream_url)
    with page.expect_request(lambda request: request.url.endswith("/StreamEvents")):
        notice.get_by_role("button", name="Reconnect", exact=True).click()
    expect(notice).to_have_count(0)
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
    deadline = time.monotonic() + 10
    while int(sql(state, "SELECT count(*) FROM events WHERE stream_position IS NULL")):
        assert time.monotonic() < deadline, "fixture events were not published"
        time.sleep(0.1)
    page.goto(state["ui_url"] + base + "/observability?view=events&live=0")
    events.get_by_role("button", name="Next page", exact=True).click()
    expect(events.get_by_text("Page 2", exact=True)).to_be_visible()
    older_url = page.url.replace("&live=0", "")
    with expect_rpc(
        page, "ListEvents", lambda body: bool(body.get("afterCursor"))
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
    page_change_id = sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,message,data)
VALUES('resource.recovered','{org}','{workspace}','{resource}','{environment}','api','Delivered before paging',jsonb_build_object('region','page-change')) RETURNING id;""",
    ).strip()
    page.wait_for_function(
        "id => Object.hasOwn(window.__eventStreamCursorById, id)", arg=page_change_id
    )
    page.evaluate(
        "() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))"
    )
    events.get_by_role("button", name="Next page", exact=True).click()
    events.get_by_role("button", name="1 new event", exact=True).click(timeout=15000)
    expect(
        events.get_by_role("row", name="Recovered in page-change", exact=True)
    ).to_be_visible(timeout=15000)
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
    paused_id = sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,message,data)
VALUES('resource.recovered','{org}','{workspace}','{resource}','{environment}','api','Paused update',jsonb_build_object('region','paused-update')) RETURNING id;""",
    ).strip()
    page.wait_for_function(
        "id => Object.hasOwn(window.__eventStreamCursorById, id)", arg=paused_id
    )
    page.evaluate(
        "() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))"
    )
    paused_cursor = page.evaluate("id => window.__eventStreamCursorById[id]", paused_id)
    paused_row = events.get_by_role(
        "row", name="Recovered in paused-update", exact=True
    )
    expect(paused_row).to_have_count(0)
    live.click()
    expect(live).to_have_attribute("aria-pressed", "false")
    page.evaluate(
        "() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))"
    )
    page.clock.run_for(31_000)
    expect(
        events.get_by_role("row", name="Recovered in paused-update", exact=True)
    ).to_have_count(0)
    with page.expect_request(
        lambda request: request.url.endswith("/StreamEvents")
    ) as resumed:
        live.click()
    assert event_stream_input(resumed.value).get("cursor") == paused_cursor
    expect(
        events.get_by_role("row", name="Recovered in paused-update", exact=True)
    ).to_be_visible(timeout=15000)
    # A historical range constrains both its stream and its unread-count request.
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
    deadline = time.monotonic() + 10
    while int(sql(state, "SELECT count(*) FROM events WHERE stream_position IS NULL")):
        assert time.monotonic() < deadline, "pre-remount event was not published"
        time.sleep(0.1)
    held_history = []
    bootstrap_requests = []

    def watch_bootstrap(request):
        if request.url.endswith("/StreamEvents") or (
            request.url.endswith("/ListEvents")
            and request.post_data_json.get("afterCursor")
        ):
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
        page, "ListEvents", lambda body: bool(body.get("afterCursor"))
    ) as historical_unread:
        for route in held_history:
            route.continue_()
        page.unroute(history_rpc, hold_history)
    page.remove_listener("request", watch_bootstrap)
    count_input = historical_unread.value.request.post_data_json
    assert "endTime" in count_input, count_input
    assert historical_unread.value.json().get("totalCount", 0) == 0
    batches = page.evaluate("window.__eventStreamBatches")
    sql(
        state,
        f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,message,data)
VALUES('resource.recovered','{org}','{workspace}','{resource}','{environment}','api','Outside historical range',jsonb_build_object('region','outside-range'));""",
    )
    deadline = time.monotonic() + 10
    while int(sql(state, "SELECT count(*) FROM events WHERE stream_position IS NULL")):
        assert time.monotonic() < deadline, "out-of-range event was not published"
        time.sleep(0.1)
    # Let the subscription process the actual out-of-range publication.
    page.wait_for_timeout(2500)
    assert page.evaluate("window.__eventStreamBatches") == batches
    expect(
        events.get_by_role("button", name=re.compile(r"^\d+ new events?$"))
    ).to_have_count(0)
    assert not errors, errors
    context.close()
    context, page, errors = open_page(browser, user="reader", state=state)
    page.goto(
        state["ui_url"] + base + "/observability?view=events&live=0&q=@region:us-ca-1"
    )
    page.get_by_role("region", name="Events", exact=True).get_by_role(
        "row", name="Degraded in us-ca-1", exact=True
    ).first.click()
    drawer = page.get_by_role("dialog", name="Degraded in us-ca-1", exact=True)
    expect(drawer).to_be_visible()
    expect(drawer.get_by_role("link", name="Subscribe", exact=True)).to_have_count(0)
    with page.expect_request(lambda request: request.url.endswith("/StreamEvents")):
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
