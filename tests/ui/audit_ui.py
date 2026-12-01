import argparse
import re
from pathlib import Path

from harness import (
    call,
    event_stream_input,
    evidence,
    expect_rpc,
    load_state,
    observe_event_batches,
    open_page as new_page,
    repo,
    session,
    sql,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check the audit log page for organization admins, workspace admins and members"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/audit-ui"))
args = parser.parse_args()
state = load_state(args, "audit", "tests/ui/fixtures/audit/scenario.json")
users = state["users"]
org = state["orgs"]["acme"]["id"]
shared = state["workspaces"]["acme/shared"]
sibling = state["workspaces"]["acme/sibling"]
if "audit" not in state:
    service = {
        "routing": {"port": 8080},
        "regions": {"us-ca-1": {"enabled": True, "cpu": "100m", "memory": "128Mi"}},
    }
    resources = evidence.seed_resources(
        state,
        [
            {"workspace": "acme/shared", "name": "retired", "service": service},
            {"workspace": "acme/shared", "name": "checkout", "service": service},
            {"workspace": "acme/sibling", "name": "inventory", "service": service},
        ],
    )
    checkout = resources["acme/shared/checkout"]
    inventory = resources["acme/sibling/inventory"]
    # More than one page of records, so the pager has an older page.
    for index in range(55):
        call(
            state,
            "loco.resource.v1.ResourceService/UpdateResource",
            {"resourceId": checkout, "description": f"Checkout revision {index}"},
        )
    evidence.seed_resources(
        state, [{"workspace": "acme/private", "name": "ledger", "service": service}]
    )
    call(
        state,
        "loco.workspace.v1.WorkspaceService/UpdateWorkspace",
        {"workspaceId": sibling, "description": "Stock levels"},
        user="workspace_admin",
    )
    call(
        state,
        "loco.resource.v1.ResourceService/DeleteResource",
        {"resourceId": resources["acme/shared/retired"]},
    )
    call(
        state,
        "loco.org.v1.OrgService/InviteOrgMember",
        {"orgId": org, "email": "newhire@acme.test"},
    )
    sql(
        state,
        f"""INSERT INTO audit_log(action,org_id,workspace_id,principal_type,principal_id,principal_name,credential_type,credential_id,credential_name,token_owner_type,token_owner_id)
VALUES('webhook.created','{org}','{shared}','api_token',gen_random_uuid(),'deploy-bot','api_token',gen_random_uuid(),'deploy-bot','workspace','{shared}');""",
    )
    owner = users["owner"]["id"]
    sql(
        state,
        f"""INSERT INTO audit_log(action,outcome,outcome_reason,repeat_count,org_id,workspace_id,principal_type,principal_id,principal_name,principal_email,credential_type,client_ip,user_agent)
VALUES('webhook.deleted','denied','needs workspace admin',11,'{org}','{shared}','user','{owner}','Olivia Owner','owner@acme.test','cli_session','203.0.113.7','loco-cli/1.4');
INSERT INTO audit_log(action,org_id,workspace_id,resource_id,principal_type,principal_id,principal_name,principal_email,credential_type,client_ip,user_agent,changes)
VALUES('resource.scaled','{org}','{shared}','{checkout}','user','{owner}','Olivia Owner','owner@acme.test','session','203.0.113.8','Mozilla/5.0 (fixture)',
'{{"regions.local-1.replicas.max":{{"before":1,"after":3}},"WEBHOOK_SECRET_FOR_EXTERNAL_FULFILLMENT_PROVIDER_PRODUCTION_ACCOUNT":{{"before":"[masked]","after":"[masked]"}}}}');""",
    )
    state["audit"] = {"checkout": checkout, "inventory": inventory}
    evidence.write_json(Path(args.state), state)
audit_path = f"/org/{org}/audit"
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)


def open_page(browser, user, path=None):
    context, page, errors = new_page(browser, user, state=state)
    observe_event_batches(page)
    calls = []

    def record(response):
        # Streams send an enveloped body, not JSON; only unary calls are recorded.
        unary = response.request.headers.get("content-type", "").startswith(
            "application/json"
        )
        if "/loco." in response.url and unary:
            calls.append(
                {
                    "method": response.url.rsplit("/", 1)[-1],
                    "body": response.request.post_data_json,
                    "status": response.status,
                }
            )

    page.on("response", record)
    if path is not None:
        page.goto(state["ui_url"] + path)
    return context, page, calls, errors


def list_audit(calls):
    """The ListAudit calls that read records, without the ones that count facet values."""
    return [
        call
        for call in calls
        if call["method"] == "ListAudit" and not call["body"].get("includeFacets")
    ]


with session(out) as browser:
    # Opening a page directly shows its placeholder inside the shell while its code loads.
    context, page, calls, errors = open_page(browser, "owner")
    held_audit = []
    page.route(
        re.compile(r"/assets/Audit-[^/]+\.js$"), lambda route: held_audit.append(route)
    )
    page.goto(state["ui_url"] + audit_path)
    expect(page.locator('[data-slot="page-loader"]')).to_be_visible()
    expect(page.get_by_role("link", name="Audit log", exact=True)).to_be_visible()
    expect(page.locator('[data-slot="app-loader"]')).to_have_count(0)
    for route in held_audit:
        route.continue_()
    expect(page.get_by_role("table", name="Audit events")).to_be_visible()
    context.close()

    # Organization admins read the whole organization from the sidebar entry.
    context, page, calls, errors = open_page(browser, "owner")
    environments = []
    context.route(
        "**/loco.environment.v1.EnvironmentService/ListEnvironments",
        lambda route: environments.append(route),
        times=1,
    )

    # Reproduce a lazy import that exceeds Playwright's default assertion timeout,
    # with the workspace's environments arriving while it loads. The shell starts
    # the download as soon as it mounts.
    def delayed_audit(route):
        response = route.fetch()
        page.wait_for_timeout(6000)
        route.fulfill(response=response)

    audit_module = re.compile(r"/assets/Audit-[^/]+\.js$")
    page.route(audit_module, delayed_audit, times=1)
    with page.expect_request(audit_module):
        page.goto(state["ui_url"] + f"/org/{org}/wks/{shared}")
    page.get_by_role("link", name="Audit log", exact=True).click()
    assert environments, "the workspace's environments loaded before the click"
    environments[0].continue_()
    page.wait_for_url("**" + audit_path)
    expect(page.get_by_role("table", name="Audit events")).to_be_visible(
        timeout=evidence.STEP_TIMEOUT_MS
    )
    rows = page.get_by_role("table", name="Audit events").locator(
        "tbody tr[data-interactive]"
    )
    expect(rows).to_have_count(50)
    assert all(
        call["body"]["orgId"] == org and call["body"].get("workspaceId") == shared
        for call in list_audit(calls)
    ), list_audit(calls)
    assert any(call["body"].get("includeTotalCount") for call in list_audit(calls))
    expect(page.get_by_text(re.compile(r"^1–50 of [\d,]+ events,"))).to_be_visible()
    # The navbar's workspace scopes the log: another workspace's resources stay out.
    expect(page.get_by_role("table", name="Audit events")).not_to_contain_text("ledger")
    events = page.get_by_role("table", name="Audit events")
    expect(
        events.locator("tbody tr[data-interactive]").filter(has_text="Invited someone")
    ).to_contain_text("newhire@acme.test")
    expect(
        events.locator("tbody tr[data-interactive]")
        .filter(has_text="Deleted a resource")
        .first
    ).to_contain_text("retired")

    with expect_rpc(
        page, "ListAudit", lambda body: bool(body.get("pageToken"))
    ) as older:
        page.get_by_role("button", name="Older events", exact=True).click()
    assert older.value.request.post_data_json.get("pageToken"), (
        older.value.request.post_data_json
    )
    expect(rows).not_to_have_count(50)
    expect(page).to_have_url(re.compile(r"[?&]before="))
    expect(page.get_by_text(re.compile(r"^51–\d+ of [\d,]+ events,"))).to_be_visible()
    assert not older.value.request.post_data_json.get("includeTotalCount")
    page.reload()
    expect(rows).not_to_have_count(50)
    page.get_by_role("button", name="Newest events", exact=True).click()
    expect(rows).to_have_count(50)

    with page.expect_request(lambda request: request.url.endswith("/StreamAudit")):
        page.get_by_role("button", name="Live", exact=True).click()
    expect(page).to_have_url(re.compile(r"[?&]live=1"))
    call(
        state,
        "loco.workspace.v1.WorkspaceService/UpdateWorkspace",
        {"workspaceId": shared, "description": "live audit update"},
    )
    expect(rows.first).to_contain_text(
        "Changed the workspace description", timeout=15000
    )
    # Synthetic earlier created_at models a transaction begun before the page mounted.
    sql(
        state,
        f"""INSERT INTO audit_log(action,org_id,workspace_id,principal_type,credential_type,data,occurred_at)
VALUES('workspace.created','{org}','{shared}','system','none',jsonb_build_object('name','late audit transaction'),NOW()-INTERVAL '2 minutes');""",
    )
    expect(events).to_contain_text("late audit transaction", timeout=15000)
    # Pause after the real batch arrives, before its delayed history refresh can run.
    paused_id = sql(
        state,
        f"""INSERT INTO audit_log(action,org_id,workspace_id,principal_type,credential_type,data)
VALUES('workspace.created','{org}','{shared}','system','none',jsonb_build_object('name','paused audit update')) RETURNING id;""",
    ).strip()
    page.wait_for_function(
        "id => Object.hasOwn(window.__eventStreamCursorById, id)", arg=paused_id
    )
    page.evaluate(
        "() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))"
    )
    paused_cursor = page.evaluate("id => window.__eventStreamCursorById[id]", paused_id)
    page.get_by_role("button", name="Pause", exact=True).click()
    page.wait_for_timeout(2500)
    expect(events).not_to_contain_text("paused audit update")
    with page.expect_request(
        lambda request: request.url.endswith("/StreamAudit")
    ) as resumed:
        page.get_by_role("button", name="Live", exact=True).click()
    assert event_stream_input(resumed.value).get("cursor") == paused_cursor
    expect(events).to_contain_text("paused audit update", timeout=15000)
    # A refused live subscription leaves history visible and offers an explicit reconnect.
    stream_url = "**/loco.audit.v1.AuditService/StreamAudit"
    page.route(
        stream_url,
        lambda route: route.fulfill(
            status=403,
            json={"code": "permission_denied", "message": "Audit stream refused"},
        ),
    )
    page.reload()
    notice = page.get_by_role("status").filter(has_text="Live updates disconnected")
    expect(notice).to_contain_text("HTTP 403")
    expect(events).to_contain_text("paused audit update")
    page.unroute(stream_url)
    with page.expect_request(lambda request: request.url.endswith("/StreamAudit")):
        notice.get_by_role("button", name="Reconnect", exact=True).click()
    expect(notice).to_have_count(0)
    page.get_by_role("button", name="Pause", exact=True).click()
    expect(page).not_to_have_url(re.compile(r"[?&]live="))

    page.goto(state["ui_url"] + audit_path)
    expect(rows).to_have_count(50)
    page.get_by_role("button", name="Event", exact=True).click()
    page.get_by_role("option", name=re.compile(r"^Created a resource")).click()
    page.keyboard.press("Escape")
    expect(page).to_have_url(re.compile(r"[?&]types=resource\.created"))
    expect(rows).to_have_count(2)
    assert list_audit(calls)[-1]["body"]["query"] == "(@type:resource.created)"

    rows.first.click()
    drawer = page.get_by_role("dialog")
    expect(
        drawer.get_by_role("heading", name="Created a resource", exact=True)
    ).to_be_visible()
    page.mouse.move(0, 0)
    request_cell = drawer.get_by_text("Request ID", exact=True).locator(
        "xpath=following-sibling::dd"
    )
    expect(request_cell).to_be_visible()
    request_id = request_cell.inner_text().strip()
    drawer.get_by_role("button", name="Older", exact=True).click()
    page.mouse.move(0, 0)
    expect(request_cell).not_to_have_text(request_id)
    request_id = request_cell.inner_text().strip()
    expect(drawer.get_by_role("button", name="Newer", exact=True)).to_be_enabled()
    page.keyboard.press("Escape")
    expect(page).not_to_have_url(re.compile(r"[?&]event="))
    search = page.get_by_role("combobox", name="Search and filter")
    suggestions = page.get_by_role("listbox", name="Suggestions")

    def close_suggestions():
        # The open list hides the table from role queries and keeps the bar's width while it closes.
        search.press("Escape")
        expect(suggestions).to_have_count(0)

    def clear_query():
        page.get_by_role("button", name="Clear", exact=True).click()
        close_suggestions()

    def search_for(text):
        search.fill(text)
        search.press("Enter")
        close_suggestions()

    with expect_rpc(
        page,
        "ListAudit",
        lambda body: body.get("query") == "(@type:resource.created) checkout",
    ):
        search_for("checkout")
    expect(rows).to_have_count(1)
    clear_query()
    expect(rows).to_have_count(2)
    page.get_by_role("button", name="Clear event filter", exact=True).click()
    expect(rows).to_have_count(50)
    # The search stays in the navbar's workspace: inventory belongs to the sibling workspace.
    with expect_rpc(
        page,
        "ListAudit",
        lambda body: (
            body.get("query") == "INVENTORY" and body.get("workspaceId") == shared
        ),
    ):
        search_for("INVENTORY")
    expect(page.get_by_text("No events match these filters.")).to_be_visible()
    # A token that acted is named, with its owner kind beneath, and the search matches its name.
    with expect_rpc(page, "ListAudit", lambda body: body.get("query") == "deploy-bot"):
        search_for("deploy-bot")
    token_row = (
        page.get_by_role("table", name="Audit events")
        .locator("tbody tr[data-interactive]")
        .filter(has_text="Added a webhook")
    )
    expect(token_row).to_contain_text("deploy-bot")
    expect(token_row).to_contain_text("Workspace token")
    expect(token_row).to_contain_text("via API token")
    token_row.click()
    expect(
        page.get_by_role("dialog")
        .get_by_role("definition")
        .filter(has_text=re.compile(r"^deploy-bot\s*$"))
    ).to_be_visible()
    page.keyboard.press("Escape")
    # The search matches a workspace name: the shared workspace names events on its resources.
    with expect_rpc(page, "ListAudit", lambda body: body.get("query") == "shared"):
        search_for("shared")
    page.get_by_role("button", name="Add column", exact=True).click()
    page.get_by_role("checkbox", name="Workspace").click()
    page.keyboard.press("Escape")
    created_row = (
        page.get_by_role("table", name="Audit events")
        .locator("tbody tr[data-interactive]")
        .filter(has_text="Deleted a resource")
        .first
    )
    expect(created_row).to_contain_text("shared")
    page.get_by_role("button", name="Remove column Workspace", exact=True).click()
    clear_query()
    expect(rows).to_have_count(50)
    # The server still rejects invalid query syntax; browser tests cover its presentation.
    with expect_rpc(
        page,
        "ListAudit",
        lambda body: body.get("query") == "@type:>1",
    ) as rejected:
        search_for("@type:>1")
    assert rejected.value.status == 400, rejected.value.status
    page.get_by_role("button", name="Remove type >1", exact=True).click()
    with expect_rpc(
        page,
        "ListAudit",
        lambda body: body.get("query") == "@wrong:value",
    ) as unknown:
        search_for("@wrong:value")
    assert unknown.value.status == 400, unknown.value.status
    clear_query()

    with expect_rpc(
        page,
        "ListAudit",
        lambda body: body.get("query") == request_id,
    ) as searched:
        search_for(request_id)
    assert not searched.value.request.post_data_json.get("pageToken")
    expect(rows).to_have_count(1)
    expect(page.get_by_role("table", name="Audit events")).to_contain_text("retired")
    expect(page).to_have_url(re.compile(r"[?&]q=" + request_id))
    page.set_viewport_size({"width": 390, "height": 844})
    expect(search).to_be_visible()
    page.set_viewport_size(evidence.DESKTOP)
    clear_query()
    expect(rows).to_have_count(50)
    page.get_by_role("button", name="Event", exact=True).click()
    page.get_by_role("option", name=re.compile(r"^Created a resource")).click()
    page.keyboard.press("Escape")
    expect(rows).to_have_count(2)
    page.get_by_role("button", name="Actor", exact=True).click()
    expect(page.get_by_role("option", name="Loco System", exact=True)).to_be_visible()
    expect(page.get_by_role("option", name="Cluster agent", exact=True)).to_be_visible()
    with expect_rpc(
        page,
        "ListAudit",
        lambda body: "@actor_type:system" in body.get("query", ""),
    ) as system_events:
        page.get_by_role("option", name="Loco System", exact=True).click()
    assert (
        system_events.value.request.post_data_json["query"]
        == "(@type:resource.created) @actor_type:system"
    )
    expect(
        page.get_by_text(re.compile(r"^No events match these filters\. Clear filters$"))
    ).to_be_visible()
    search_for("no-such-event")
    page.get_by_role("button", name="Clear filters", exact=True).click()
    expect(search).to_have_value("")
    expect(page).not_to_have_url(re.compile(r"[?&](actor|types|q)="))
    expect(rows).to_have_count(50)
    page.get_by_role("button", name="Event", exact=True).click()
    page.get_by_role("option", name=re.compile(r"^Created a resource")).click()
    page.keyboard.press("Escape")
    expect(rows).to_have_count(2)
    rows.first.click()
    with expect_rpc(
        page,
        "ListAudit",
        lambda body: "@actor:" + users["owner"]["id"] in body.get("query", ""),
    ) as by_actor:
        page.get_by_role("dialog").get_by_role(
            "button", name="More for this event", exact=True
        ).click()
        page.get_by_role("menuitem", name=re.compile(r"^More by ")).click()
    assert (
        "@actor:" + users["owner"]["id"]
        in by_actor.value.request.post_data_json["query"]
    )
    expect(page.get_by_role("dialog")).not_to_be_visible()
    expect(page).to_have_url(re.compile(r"[?&]actor=" + users["owner"]["id"]))
    page.reload()
    expect(rows).to_have_count(2)
    assert "@actor:" + users["owner"]["id"] in list_audit(calls)[-1]["body"]["query"]

    page.goto(state["ui_url"] + audit_path + "?before=bad")
    expect(page.get_by_text("Couldn’t load events for this page")).to_be_visible()
    page.get_by_role("button", name="Show newest events", exact=True).click()
    expect(rows).to_have_count(50)
    expect(page).not_to_have_url(re.compile(r"[?&]before="))

    assert not errors, errors
    context.close()

    # Organization admins reach the log from workspace settings: the navbar's workspace and the organization's own actions.
    context, page, calls, errors = open_page(
        browser, "owner", f"/org/{org}/wks/{sibling}/settings?scope=workspace"
    )
    with expect_rpc(page, "ListAudit", lambda body: body.get("workspaceId") == sibling):
        page.get_by_role("link", name="Activity in audit log", exact=True).click()
    page.wait_for_url(f"**{audit_path}?range=90d")
    expect(
        page.get_by_role("button", name=re.compile(r"^Past 90 days"))
    ).to_be_visible()
    expect(page.get_by_role("table", name="Audit events")).to_contain_text(
        "newhire@acme.test"
    )
    with expect_rpc(
        page,
        "ListAudit",
        lambda body: (
            body.get("resourceId") == state["audit"]["inventory"]
            and body.get("workspaceId") == sibling
        ),
    ) as filtered:
        page.goto(state["ui_url"] + f"{audit_path}?res={state['audit']['inventory']}")
    expect(page.get_by_role("button", name="inventory", exact=True)).to_be_visible()
    expect(page.get_by_role("table", name="Audit events")).not_to_contain_text(
        "Wren Workspace"
    )
    first = filtered.value.request.post_data_json
    assert (
        first["workspaceId"] == sibling
        and first["resourceId"] == state["audit"]["inventory"]
    ), first
    # Switching the navbar workspace keeps the audit log and reads the new workspace, without the old one's resource.
    page.get_by_title("Switch workspace", exact=True).click()
    with expect_rpc(page, "ListAudit", lambda body: body.get("workspaceId") == shared):
        page.get_by_role("menuitem", name="shared", exact=True).click()
    expect(page).to_have_url(re.compile(re.escape(audit_path) + r"$"))
    assert not errors, errors
    context.close()

    # Workspace admins see no entry or workspace link, and the page says only admins can read it.
    context, page, calls, errors = open_page(
        browser, "workspace_admin", f"/org/{org}/wks/{shared}"
    )
    page.get_by_role("link", name="Team", exact=True).wait_for()
    expect(page.get_by_role("link", name="Audit log", exact=True)).to_have_count(0)
    page.goto(state["ui_url"] + f"/org/{org}/wks/{sibling}/settings?scope=workspace")
    expect(page.get_by_placeholder("storefront")).to_be_visible()
    expect(
        page.get_by_role("link", name="Activity in audit log", exact=True)
    ).to_have_count(0)
    page.goto(state["ui_url"] + audit_path)
    expect(
        page.get_by_text("Only admins can see the audit log", exact=True)
    ).to_be_visible()
    denied = [call for call in calls if call["method"] == "ListAudit"]
    assert denied and all(call["status"] == 403 for call in denied), denied
    context.close()

    # A workspace admin without an organization scope reads the limits that apply to their workspace.
    wren = users["workspace_admin"]["id"]
    org_scopes = sql(
        state,
        f"SELECT scope FROM user_scopes WHERE user_id='{wren}' AND entity_type='organization';",
    ).split()
    sql(
        state,
        f"DELETE FROM user_scopes WHERE user_id='{wren}' AND entity_type='organization';"
        f"INSERT INTO org_limit_overrides(org_id, resources_per_workspace, reason) VALUES('{org}', 1, 'fixture');",
    )
    try:
        context, page, calls, errors = open_page(
            browser, "workspace_admin", f"/org/{org}/wks/{shared}/resources"
        )
        expect(
            page.get_by_role("link", name="Workspace limit reached", exact=True)
        ).to_be_visible()
        context.close()
    finally:
        restore = "".join(
            f"INSERT INTO user_scopes(user_id, scope, entity_type, entity_id) VALUES('{wren}', '{scope}', 'organization', '{org}');"
            for scope in org_scopes
        )
        sql(
            state,
            f"DELETE FROM org_limit_overrides WHERE org_id='{org}';" + restore,
        )

    # Members see no entry, and the page itself says only admins can read it.
    context, page, calls, errors = open_page(
        browser, "member", f"/org/{org}/wks/{shared}"
    )
    page.get_by_role("link", name="Team", exact=True).wait_for()
    expect(page.get_by_role("link", name="Audit log", exact=True)).to_have_count(0)
    page.goto(state["ui_url"] + audit_path)
    expect(
        page.get_by_text("Only admins can see the audit log", exact=True)
    ).to_be_visible()
    expect(page.get_by_role("button", name="Live", exact=True)).to_have_count(0)
    expect(page.get_by_role("button", name=re.compile(r"^Past 7 days"))).to_have_count(
        0
    )
    expect(page.get_by_role("combobox", name="Search and filter")).to_have_count(0)
    assert not errors, errors
    context.close()
    browser.close()
print(
    "audit log page passed for organization admins, workspace admins and members",
    flush=True,
)
