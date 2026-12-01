import argparse
import re
import uuid
from datetime import UTC, datetime, timedelta

from harness import (
    call,
    evidence,
    expect_rpc,
    load_state,
    open_page,
    repo,
    session,
    sql,
    wait_for_query,
)
from playwright.sync_api import TimeoutError as PlaywrightTimeout, expect

parser = argparse.ArgumentParser(
    description="Check row navigation, row actions and column resizing of every table"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
args = parser.parse_args()
state = load_state(args, "tables", "tests/ui/fixtures/settings-labels/scenario.json")
org = state["orgs"]["acme"]["id"]
workspace = state["workspaces"]["acme/shared"]
base = state["ui_url"] + f"/org/{org}/wks/{workspace}"

TOOLTIP = '[data-slot="tooltip-content"]'
LONG_NAME = "checkout-payments-reconciliation-worker-eu"
LONG_IMAGE = "registry.example.test/team/checkout-payments:2026.11.19-build-4812"
DIGEST = "sha256:" + "a" * 64


def runtime(image, regions):
    return {
        "observability": {"injectOtel": True},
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
    ids = evidence.seed_resources(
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
    production = next(e["id"] for e in environments if e["slug"] == "production")
    owner = state["users"]["owner"]["id"]
    sql(
        state,
        f"UPDATE resources SET description='Public API' WHERE id='{ids['acme/shared/api']}';",
    )
    audit = str(uuid.uuid4())
    sql(
        state,
        "BEGIN;"
        + evidence.user_audit_sql(audit, owner, "cli_session", "build.requested")
        + "INSERT INTO builds (origin_environment_id, platform, id, resource_id, status, source_type, source_key,"
        " source_size, dockerfile_path, context, image_repository, image_digest, message, requested_by_audit_id, created_at,"
        " started_at, finished_at) VALUES"
        + ",".join(
            f"('{production}', 'linux/amd64', gen_random_uuid(), '{ids['acme/shared/api']}', 'succeeded', 'upload',"
            f" 'api/{i}', 1024, 'Dockerfile', '.', 'registry.example.test/team/checkout-payments', '{DIGEST}', '', '{audit}',"
            f" NOW() - INTERVAL '{i * 10 + 5} minutes', NOW() - INTERVAL '{i * 10 + 4} minutes',"
            f" NOW() - INTERVAL '{i * 10 + 2} minutes')"
            for i in range(3)
        )
        + ";COMMIT;",
    )
    long_id = ids[f"acme/shared/{LONG_NAME}"]
    sql(
        state,
        "INSERT INTO events(type, org_id, workspace_id, resource_id, environment_id, producer_type, subject_type,"
        " request_id, reason, message, data, occurred_at) VALUES"
        + ",".join(
            f"('resource.degraded', '{org}', '{workspace}', '{long_id}', '{production}', 'agent', 'resource',"
            f" 'req-tables-{i}', 'restarting', 'Back-off restarting app ' || repeat('layer-', 30),"
            f" jsonb_build_object('region', 'us-ca-1', 'environmentId', '{production}'),"
            f" NOW() - INTERVAL '{i + 1} minutes')"
            for i in range(3)
        ),
    )
    call(
        state,
        "loco.token.v1.TokenService/CreateToken",
        {
            "name": "ci-deploy-checkout-payments-reconciliation",
            "entityType": "ENTITY_TYPE_ORGANIZATION",
            "entityId": org,
            "expiresInSec": "3600",
            "scopes": [
                {
                    "entityType": "ENTITY_TYPE_ORGANIZATION",
                    "entityId": org,
                    "scope": "SCOPE_READ",
                }
            ],
        },
    )
    call(
        state,
        "loco.webhook.v1.WebhookService/CreateWebhook",
        {
            "workspaceId": workspace,
            "url": "https://hooks.invalid/checkout/payments/reconciliation",
            "eventTypes": ["resource.created", "deployment.ready"],
        },
    )


seed()


def head_width(table, label):
    return table.get_by_role("columnheader", name=label, exact=True).evaluate(
        "node => node.getBoundingClientRect().width"
    )


# The element is on top at its own centre, so a click there reaches it without scrolling.
ON_TOP_JS = """node => { const b = node.getBoundingClientRect();
const c = node.closest('[data-slot="data-table"]').getBoundingClientRect();
const hit = document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2);
return b.left >= c.left && b.right <= c.right && node.contains(hit)
  || `${b.left}-${b.right} in ${c.left}-${c.right}, hit ${hit?.outerHTML.slice(0, 120)}`; }"""


def on_top(node):
    """Waits until `node` is on top, then reports where it is if it never gets there."""
    node.evaluate(
        "node => node.scrollIntoView({ block: 'center', inline: 'nearest', behavior: 'instant' })"
    )
    try:
        node.page.wait_for_function(
            f"node => ({ON_TOP_JS})(node) === true",
            arg=node.element_handle(),
            timeout=5000,
        )
    except PlaywrightTimeout:
        raise AssertionError(node.evaluate(ON_TOP_JS)) from None


def check_row_menu(table, name, titled=True):
    """The row's action menu opens for its own row, named in the menu when it has a title, and leaves the page where it is."""
    page = table.page
    url = page.url
    table.get_by_role("button", name=f"Actions for {name}", exact=True).click()
    menu = page.get_by_role("menu")
    expect(menu).to_be_visible()
    if titled:
        expect(menu.get_by_text(name, exact=True)).to_be_visible()
    assert page.url == url, page.url
    page.keyboard.press("Escape")
    expect(menu).to_be_hidden()


def scroller_of(page, table):
    return page.locator('[data-slot="data-table"]').filter(has=table)


def drag_handle(page, table, label, dx):
    """Drags the column's handle `dx` pixels toward widening it and returns the column's width before the pointer is released."""
    handle = table.get_by_role("separator", name=f"Resize {label}")
    handle.evaluate(
        "node => node.scrollIntoView({ block: 'nearest', inline: 'center', behavior: 'instant' })"
    )
    on_top(handle)
    # hover waits until the handle holds still and receives the pointer.
    handle.hover()
    box = handle.bounding_box()
    x, y = box["x"] + box["width"] / 2, box["y"] + box["height"] / 2
    head = table.get_by_role("columnheader", name=label, exact=True).bounding_box()
    if x < head["x"] + head["width"] / 2:
        # The last column's handle sits on its left edge, so dragging left widens it.
        dx = -dx
    start = head_width(table, label)
    page.mouse.move(x, y)
    page.mouse.down()
    page.mouse.move(x + dx, y, steps=4)
    # React renders the pointermove preview in a later task; wait for it before measuring.
    page.wait_for_function(
        "([node, start]) => node.getBoundingClientRect().width !== start",
        arg=[
            table.get_by_role("columnheader", name=label, exact=True).element_handle(),
            start,
        ],
        timeout=5000,
    )
    during = head_width(table, label)
    page.mouse.up()
    return during


def check_shrink(page, table, label):
    """Dragging the column that takes the spare width 120px left narrows it by 120px."""
    before = head_width(table, label)
    drag_handle(page, table, label, -120)
    after = head_width(table, label)
    assert abs(after - (before - 120)) <= 1, (before, after)


def check_resize(page, table, keyboard, drag, reopen, key="ArrowLeft", url_ids=()):
    """Moves `keyboard` 32px with two `key` presses and widens `drag` by a 40px drag, then checks both widths after `reopen`."""
    before = head_width(table, keyboard)
    handle = table.get_by_role("separator", name=f"Resize {keyboard}")
    handle.focus()
    handle.press(key)
    handle.press(key)
    keyed = head_width(table, keyboard)
    step = 32 if key == "ArrowRight" else -32
    assert abs(keyed - (before + step)) <= 1, (before, keyed)
    before = head_width(table, drag)
    during = drag_handle(page, table, drag, 40)
    assert abs(during - (before + 40)) <= 1, ("mid-drag", before, during)
    dragged = head_width(table, drag)
    assert abs(dragged - (before + 40)) <= 1, (before, dragged)
    for column, width in zip(url_ids, (keyed, dragged), strict=False):
        expect(page).to_have_url(
            re.compile(rf"widths=[^&]*{column}(:|%3A){round(width)}\b"), timeout=1000
        )
    page.reload()
    table = reopen(page)
    reloaded = head_width(table, keyboard), head_width(table, drag)
    assert abs(reloaded[0] - keyed) <= 1 and abs(reloaded[1] - dragged) <= 1, (
        (keyed, dragged),
        reloaded,
        page.url,
    )
    return table


def production_id():
    return sql(
        state,
        f"SELECT id FROM environments WHERE workspace_id='{workspace}' AND slug='production';",
    )


def resources_table(page):
    table = page.get_by_role("table", name="Resources")
    expect(table.get_by_role("row").filter(has_text=LONG_NAME)).to_be_visible()
    return table


def show_all_columns(page, table):
    button = table.get_by_role("button", name="Add a column", exact=True)
    created = page.get_by_role("menuitemcheckbox", name="Created")
    # Focus without scrolling and open with Enter, so the test itself never moves the table.
    button.evaluate("node => node.focus({ preventScroll: true })")
    page.keyboard.press("Enter")
    expect(created).to_be_visible()
    for item in page.get_by_role("menuitemcheckbox").all():
        if item.get_attribute("aria-checked") != "true":
            item.click()
    page.keyboard.press("Escape")


def resources(page):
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
    expect(
        table.get_by_role("columnheader", name="Staging EU West", exact=True)
    ).to_be_visible()
    expect(table.get_by_role("checkbox")).to_have_count(0)
    expect(
        table.get_by_role("columnheader", name="Production", exact=True)
    ).to_have_attribute("aria-sort", "ascending")
    long_link = table.get_by_role("link", name=LONG_NAME, exact=True)
    if long_link.evaluate("node => node.scrollWidth > node.clientWidth"):
        long_link.hover()
        expect(page.locator(TOOLTIP)).to_have_text(LONG_NAME)
    table.get_by_role("link", name="api", exact=True).hover()
    expect(page.locator(TOOLTIP)).to_have_count(0)

    row = table.get_by_role("row").filter(has_text="api").first
    check_row_menu(table, "api")
    table = check_resize(page, table, "Resource", "Configured size", resources_table)

    show_all_columns(page, table)
    expect(table.get_by_role("columnheader", name="Image", exact=True)).to_be_visible()
    created = table.get_by_role("row").filter(has_text="api").first.get_by_role("cell")
    expect(created.get_by_text("Olivia Owner", exact=True)).to_be_visible()
    scroller = scroller_of(page, table)
    assert scroller.evaluate("node => node.scrollWidth > node.clientWidth")
    assert scroller.evaluate("node => node.scrollLeft") == 0
    columns = table.get_by_role("button", name="Add a column", exact=True)
    row = table.get_by_role("row").filter(has_text="api").first
    actions = row.get_by_role("button", name="Actions for api", exact=True)
    on_top(columns)
    on_top(actions)

    cell_box = row.get_by_role("cell").nth(2).bounding_box()
    page.mouse.move(cell_box["x"] + 10, cell_box["y"] + 10)
    page.mouse.wheel(300, 0)
    page.wait_for_function("node => node.scrollLeft > 0", arg=scroller.element_handle())
    on_top(columns)
    on_top(actions)
    page.mouse.move(0, 0)
    columns.click()
    expect(page.get_by_role("menuitemcheckbox", name="Image")).to_be_visible()
    cost = page.get_by_role("menuitemcheckbox", name="Est. cost", exact=True)
    expect(cost).to_have_attribute("aria-checked", "true")
    page.keyboard.press("Escape")
    expect(page.get_by_role("menu")).to_be_hidden()

    row.get_by_role("cell").nth(4).click()
    expect(page).to_have_url(re.compile(r"/resource/"))


def dashboard_table(page):
    table = page.get_by_role("table", name="Resources")
    expect(table.get_by_role("row").filter(has_text=LONG_NAME)).to_be_visible()
    return table


def dashboard(page):
    with expect_rpc(
        page,
        "ListWorkspaceResources",
        lambda body: (
            body.get("environmentScoped") is True
            and body.get("environmentId") == production_id()
            and body.get("orderBy") == "RESOURCE_ORDER_STATUS"
            and body.get("pageSize") == 25
        ),
    ):
        page.goto(base + "?env=production")
    table = dashboard_table(page)
    check_row_menu(table, "api")
    check_resize(
        page, table, "Traffic, last hour", "Region", dashboard_table, "ArrowRight"
    )
    table = dashboard_table(page)
    table.get_by_role("row").filter(has_text="api").first.get_by_role("cell").nth(
        3
    ).click()
    expect(page).to_have_url(re.compile(r"/resource/"))


def audit_table(page):
    table = page.get_by_role("table", name="Audit events")
    expect(table.locator("tbody tr[data-interactive]").first).to_be_visible()
    return table


def audit(page):
    page.goto(state["ui_url"] + f"/org/{org}/audit")
    table = audit_table(page)
    expect(table.locator("tbody tr[data-group]").first).to_have_text("Today")
    expect(table.locator('[data-slot="nav-arrow"]')).to_have_count(0)
    table = check_resize(page, table, "Time", "Actor", audit_table, "ArrowRight")
    table.locator("tbody tr[data-interactive]").first.get_by_role("cell").nth(1).click()
    expect(page.get_by_role("dialog")).to_be_visible()


def stamp(delta):
    return (datetime.now(UTC) - delta).isoformat().replace("+00:00", "Z")


def mock_telemetry(page):
    entries = [
        {
            "timestamp": stamp(timedelta(seconds=i * 7 + 1)),
            "level": "LOG_LEVEL_INFO",
            "body": f"Served checkout request {i} " + "with a long message " * 6,
            "resourceAttributes": {
                "service.name": LONG_NAME,
                "cloud.region": "us-va-1",
            },
            "logAttributes": {
                "http.request.method": "GET",
                "url.path": "/api/checkout/payments/reconciliation/" + "x" * 40,
                "http.response.status_code": "200",
                "duration_ms": "12",
            },
        }
        for i in range(6)
    ]
    page.route(
        "**/loco.observability.v1.ObservabilityService/QueryLogs",
        lambda route: route.fulfill(json={"entries": entries}),
    )
    summaries = [
        {
            "traceId": f"{i + 1:032x}",
            "rootSpanName": f"GET /api/checkout/payments/reconciliation/{i}",
            "serviceName": LONG_NAME,
            "startTime": stamp(timedelta(seconds=i * 30 + 5)),
            "durationNanos": "427600000",
            "status": "TRACE_STATUS_OK",
            "spanCount": "12",
        }
        for i in range(6)
    ]
    page.route(
        "**/loco.observability.v1.ObservabilityService/ListTraces",
        lambda route: route.fulfill(
            json={"totalCount": str(len(summaries)), "summaries": summaries}
        ),
    )


LOG_COLUMNS = "level,resource,replica,region,method,path,status,duration,trace"


def logs_table(page):
    table = page.get_by_role("table", name="Log lines")
    expect(
        table.get_by_role("row", name=re.compile("Served checkout request 0"))
    ).to_be_visible()
    return table


def logs(page):
    mock_telemetry(page)
    page.goto(base + f"/observability?env=production&view=logs&cols={LOG_COLUMNS}")
    table = logs_table(page)
    scroller = scroller_of(page, table)
    assert scroller.evaluate("node => node.scrollWidth > node.clientWidth")
    on_top(table.get_by_role("button", name="Add a column", exact=True))
    expect(table.locator('[data-slot="nav-arrow"]')).to_have_count(0)
    table = check_resize(
        page, table, "Time", "Resource", logs_table, "ArrowRight", ("time", "resource")
    )
    check_shrink(page, table, "Message")
    region = table.get_by_role("columnheader", name="Region", exact=True)
    resource = table.get_by_role("columnheader", name="Resource", exact=True)
    expect(region).to_have_attribute("draggable", "true")
    expect(
        table.get_by_role("columnheader", name="Message", exact=True)
    ).to_have_attribute("draggable", "false")
    # Headless Chromium starts no native drag from synthetic mouse input, so the drag events are sent directly.
    transfer = page.evaluate_handle("() => new DataTransfer()")
    region.dispatch_event("dragstart", {"dataTransfer": transfer})
    resource.dispatch_event("dragover", {"dataTransfer": transfer})
    resource.dispatch_event("drop", {"dataTransfer": transfer})
    region.dispatch_event("dragend", {"dataTransfer": transfer})
    wait_for_query(
        page,
        lambda query: query.get("cols", [""])[0].startswith("level,region,resource"),
    )
    cell = table.get_by_role("cell").nth(3)
    cell.evaluate(
        "node => node.scrollIntoView({ block: 'center', behavior: 'instant' })"
    )
    box = cell.bounding_box()
    point = [box["x"] + 5, box["y"] + 5]
    # The wheel goes to whatever is on top, so wait until the table is, past any loading overlay.
    scroller.evaluate(
        """(node, [x, y]) => new Promise(resolve => {
        const check = () => node.contains(document.elementFromPoint(x, y)) ? resolve() : requestAnimationFrame(check);
        check(); })""",
        point,
    )
    page.mouse.move(*point)
    page.mouse.wheel(300, 0)
    try:
        page.wait_for_function(
            "node => node.scrollLeft > 0", arg=scroller.element_handle(), timeout=5000
        )
    except PlaywrightTimeout:
        raise AssertionError(
            scroller.evaluate(
                """(node, [x, y]) => [node.scrollLeft, node.scrollWidth, node.clientWidth,
                document.elementFromPoint(x, y)?.outerHTML.slice(0, 120)]""",
                point,
            )
        ) from None
    table.get_by_role("row", name=re.compile("Served checkout request 1")).get_by_role(
        "cell"
    ).nth(2).click()
    expect(page.get_by_role("dialog")).to_contain_text("Served checkout request 1")


def traces_table(page):
    table = page.get_by_role("table", name="Traces")
    expect(table.get_by_role("row", name=re.compile("^Open trace "))).to_have_count(6)
    return table


def traces(page):
    mock_telemetry(page)
    page.goto(base + "/observability?env=production&view=traces")
    table = traces_table(page)
    row = table.get_by_role(
        "row", name="Open trace GET /api/checkout/payments/reconciliation/1"
    )
    expect(table.locator('[data-slot="nav-arrow"]')).to_have_count(0)
    # Closing the drawer opened by a click returns focus to the row without a focus ring.
    row.get_by_role("cell").nth(2).click()
    dialog = page.get_by_role("dialog")
    dialog.get_by_role("button", name="Close").click()
    expect(dialog).to_be_hidden()
    expect(row).to_be_focused()
    assert not row.evaluate("node => node.matches(':focus-visible')")
    table = check_resize(
        page, table, "Time", "Root span", traces_table, url_ids=("when", "span")
    )
    check_shrink(page, table, "Root span")
    table.get_by_role(
        "row", name="Open trace GET /api/checkout/payments/reconciliation/1"
    ).press("Enter")
    expect(page).to_have_url(re.compile(f"trace={1 + 1:032x}"))


def events_table(page):
    table = page.get_by_role("table", name="Events")
    expect(table.get_by_role("row", name="Degraded in us-ca-1")).to_have_count(3)
    return table


def events(page):
    page.goto(base + "/observability?env=production&view=events&live=0")
    table = events_table(page)
    expect(table.locator('[data-slot="nav-arrow"]')).to_have_count(0)
    table = check_resize(page, table, "Time", "Resource", events_table, "ArrowRight")
    table.get_by_role("row", name="Degraded in us-ca-1").first.get_by_role("cell").nth(
        2
    ).click()
    expect(
        page.get_by_role("dialog", name="Degraded in us-ca-1", exact=True)
    ).to_be_visible()
    page.keyboard.press("Escape")


def named_table(name, ready):
    """Opens the table called `name` once a row containing `ready` shows."""

    def reopen(page):
        table = page.get_by_role("table", name=name, exact=True)
        expect(table.get_by_role("row").filter(has_text=ready).first).to_be_visible()
        return table

    return reopen


def check_table(page, reopen, keyboard, drag, key="ArrowRight", clickable=True):
    """Checks arrow-free rows for a table that opens details in place, then resizing."""
    table = reopen(page)
    if not clickable:
        expect(table.locator("tbody tr[data-interactive]")).to_have_count(0)
    expect(table.locator('[data-slot="nav-arrow"]')).to_have_count(0)
    return check_resize(page, table, keyboard, drag, reopen, key)


def recent_deployments(page):
    page.goto(base + "?env=production")
    reopen = named_table("Deployments", LONG_NAME)
    table = reopen(page)
    table = check_resize(page, table, "Deployed by", "Region", reopen, "ArrowLeft")
    table.get_by_role("row").filter(has_text="api").first.get_by_role("cell").nth(
        5
    ).click()
    expect(page).to_have_url(re.compile(r"/resource/"))


def history(page):
    resource = next(
        r["id"]
        for r in call(
            state,
            "loco.resource.v1.ResourceService/ListWorkspaceResources",
            {"workspaceId": workspace},
        )["resources"]
        if r["name"] == "api"
    )
    page.goto(base + f"/resource/{resource}?env=production")
    reopen = named_table("Deployments", "Running")
    table = check_table(page, reopen, "Deployed by", "Status", clickable=False)
    page.get_by_role("tab", name=re.compile(r"^Builds")).click()
    reopen = named_table("Builds", "Olivia Owner")
    table = check_table(page, reopen, "Started by", "Status", "ArrowLeft")
    table.locator("tbody tr[data-interactive]").first.get_by_role("cell").nth(4).click()
    expect(table.get_by_role("button", name=re.compile("^Hide build"))).to_be_visible()


def organizations(page):
    page.goto(state["ui_url"] + "/organizations")
    reopen = named_table("Organizations", "beta")
    table = reopen(page)
    check_row_menu(table, "beta", titled=False)
    table = check_resize(page, table, "Your role", "Created", reopen, "ArrowRight")
    table.get_by_role("row", name="Open beta", exact=True).get_by_role("cell").nth(
        1
    ).click()
    expect(page).not_to_have_url(re.compile(r"/organizations"))


def settings(page):
    page.goto(base + "/settings?scope=org")
    reopen = named_table("Workspaces", "sibling")
    table = reopen(page)
    check_resize(page, table, "Resources", "Name", reopen, "ArrowRight")
    reopen = named_table("Limits", "Build images")
    table = reopen(page)
    expect(table.locator("tbody tr[data-group]")).to_have_text("History kept")
    expect(table.locator("tbody tr[data-interactive]")).to_have_count(0)
    before = head_width(table, "In use")
    handle = table.get_by_role("separator", name="Resize In use")
    handle.focus()
    handle.press("ArrowRight")
    handle.press("ArrowRight")
    assert abs(head_width(table, "In use") - (before + 32)) <= 1
    page.reload()
    assert abs(head_width(reopen(page), "In use") - (before + 32)) <= 1
    named_table("Workspaces", "sibling")(page).get_by_role("row").filter(
        has_text="sibling"
    ).get_by_role("cell").nth(2).click()
    expect(page).to_have_url(
        re.compile(f"/wks/{state['workspaces']['acme/sibling']}/settings")
    )

    page.goto(base + "/settings?scope=workspace")
    check_table(
        page,
        named_table("Environments", "Staging EU West"),
        "Description",
        "Name",
        clickable=False,
    )
    check_table(
        page,
        named_table("Data retention", "Traces"),
        "Organization limit",
        "Signal",
        clickable=False,
    )


def team(page):
    page.goto(state["ui_url"] + f"/org/{org}/team")
    check_table(
        page,
        named_table("People", "Max Member"),
        "Last active",
        "Role",
        clickable=False,
    )


def tokens(page):
    page.goto(state["ui_url"] + "/tokens?owner=org")
    table = check_table(
        page,
        named_table("Tokens", "ci-deploy"),
        "Last used",
        "Created by",
    )

    table.locator("tbody tr[data-interactive]").first.get_by_role("cell").nth(1).click()
    details = page.get_by_role("dialog", name="Token details", exact=True)
    expect(details.get_by_label("Name", exact=True)).to_have_attribute("readonly", "")
    page.keyboard.press("Escape")
    expect(details).to_be_hidden()


def webhooks(page):
    page.goto(base + "/webhooks")
    reopen = named_table("Webhooks", "hooks.invalid")
    table = check_table(page, reopen, "Events", "Created")
    table.locator("tbody tr[data-interactive]").first.get_by_role("cell").nth(2).click()
    expect(page.get_by_role("dialog", name="hooks.invalid", exact=True)).to_be_visible()


with session(repo / "tests/ui/out/tables") as browser:
    context, page, errors = open_page(browser, state=state)
    for check in (
        resources,
        dashboard,
        recent_deployments,
        history,
        logs,
        traces,
        events,
        audit,
        organizations,
        settings,
        team,
        tokens,
        webhooks,
    ):
        check(page)
    assert not errors, errors
    context.close()

    # A link from before the tables paged by token opens the first page; the API's rejection logs a console error.
    context, page, _ = open_page(browser, state=state)
    for path in ("/resources?env=production&page=2", "?env=production&page=2"):
        page.goto(base + path)
        expect(
            page.get_by_role("table", name="Resources").get_by_role(
                "link", name="api", exact=True
            )
        ).to_be_visible()
        expect(page).not_to_have_url(re.compile(r"[?&]page="))
    context.close()
print(
    "PASS: tables open rows, target row actions, resize by drag and keyboard and keep widths after reload"
)
