import argparse
import re
import time
from pathlib import Path
from urllib.parse import parse_qs, urlparse

from harness import (
    call,
    copied_text,
    expect_rpc,
    load_state,
    open_page,
    repo,
    session,
    sql,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Exercise webhook management and server delivery paging in Chromium"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/webhooks-ui"))
args = parser.parse_args()
state = load_state(args, "webhooks-ui", "tests/ui/fixtures/webhooks/scenario.json")
workspace = state["workspaces"]["acme/shared"]
org = state["orgs"]["acme"]["id"]
service = "loco.webhook.v1.WebhookService/"

held = []


def slow(route):
    held.append(route)


def take_held(page, timeout=5):
    """Waits for the route handler to hold a request and returns that route."""
    deadline = time.monotonic() + timeout
    while not held:
        assert time.monotonic() < deadline, "no request was held"
        page.wait_for_timeout(50)
    return held.pop()


def unavailable(route):
    route.fulfill(status=503, json={"code": "unavailable"})


out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)


def check_webhooks(page):
    new_webhook = page.get_by_role("button", name="New webhook", exact=True).first
    new_webhook.click()
    endpoint = "https://hooks.invalid/loco"
    page.get_by_role("textbox", name="Endpoint URL", exact=True).fill(endpoint)
    page.get_by_role("button", name="Choose events", exact=True).click()
    picker = page.get_by_role("group", name="Events to send", exact=True)
    picker.get_by_role("checkbox", name=re.compile(r"^Builds ")).click()
    picker.get_by_role("button", name="Show builds events", exact=True).click()
    picker.get_by_role("checkbox", name="build.failed", exact=True).click()
    page.get_by_role("button", name="Create webhook", exact=True).click()
    page.get_by_role("dialog", name="Signing secret").wait_for()
    page.get_by_role("button", name="Copy signing secret", exact=True).wait_for()
    page.get_by_role("button", name="Done", exact=True).click()
    expect(new_webhook).to_be_focused()
    page.get_by_role("button", name=f"Deliveries for {endpoint}", exact=True).click()
    drawer = page.get_by_role("dialog", name="hooks.invalid")
    drawer.get_by_text("build.created", exact=True).wait_for()
    drawer.get_by_role("button", name=re.compile(r"^Failing")).wait_for()
    page.keyboard.press("Escape")
    drawer.wait_for(state="hidden")
    page.get_by_role("button", name=f"Actions for {endpoint}", exact=True).click()
    page.get_by_role("menuitem", name="Delete", exact=True).click()
    page.get_by_role("alertdialog", name="Delete webhook?").get_by_role(
        "button", name="Delete webhook", exact=True
    ).click()
    page.get_by_role("heading", name="No webhooks yet", exact=True).wait_for()


def check_environments(page):
    environments = page.get_by_role("region", name="Environments", exact=True)
    environments.get_by_role("button", name="Edit production", exact=True).click()
    dialog = page.get_by_role("dialog", name="Edit production", exact=True)
    name = dialog.get_by_role("textbox", name="Name", exact=True)
    expect(name).to_have_value("production")
    save = dialog.get_by_role("button", name="Save", exact=True)
    description = dialog.get_by_role("textbox", name="Description", exact=True)
    description.fill("Customer traffic")
    name.fill("Production EU")
    save.click()
    expect(dialog).to_be_hidden()
    expect(environments.get_by_text("Customer traffic", exact=True)).to_be_visible()
    expect(environments.get_by_text("Production EU", exact=True)).to_be_visible()
    row = environments.get_by_role("row").filter(has_text="Production EU")
    settings_url = page.url
    workspace_url = settings_url.split("/settings")[0]
    row.get_by_role("link", name="Manage secrets", exact=True).click()
    page.wait_for_url(workspace_url + "/secrets?env=production")
    page.go_back()
    row.get_by_role("link", name="Manage resources", exact=True).click()
    page.wait_for_url(workspace_url + "/resources?env=production")
    switcher = page.get_by_title("Switch environment", exact=True)
    expect(switcher).to_have_text("Production EU")
    page.wait_for_url(
        lambda url: parse_qs(urlparse(url).query).get("env") == ["production"]
    )
    page.goto(settings_url)

    page.get_by_role("button", name="New environment", exact=True).click()
    dialog = page.get_by_role("dialog", name=re.compile(r"^New environment in "))
    name = dialog.get_by_role("textbox", name="Name", exact=True)
    create = dialog.get_by_role("button", name="Create", exact=True)
    name.fill("QA Preview 🚀")
    with expect_rpc(
        page, "CreateEnvironment", lambda body: body.get("name") == "QA Preview 🚀"
    ) as created:
        create.click()
    assert created.value.ok, created.value.text()
    assert "slug" not in created.value.request.post_data_json
    expect(dialog).to_be_hidden()
    expect(environments.get_by_text("QA Preview 🚀", exact=True)).to_be_visible()
    stored = sql(state, "SELECT slug FROM environments WHERE name='QA Preview 🚀';")
    assert stored == "qa-preview", stored


with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    page.goto(state["ui_url"] + f"/org/{org}/wks/{workspace}/settings?scope=workspace")
    check_environments(page)
    page.goto(state["ui_url"] + f"/org/{org}/wks/{workspace}/webhooks")
    check_webhooks(page)
    print("PASS: environment metadata, stable slugs and webhook creation/deletion")
    requests = []
    page.on(
        "request",
        lambda req: (
            requests.append((req.url.rsplit("/", 1)[-1], req.post_data_json))
            if service in req.url
            else None
        ),
    )
    page.goto(state["ui_url"] + f"/org/{org}/wks/{workspace}/webhooks")
    expect(page.get_by_role("link", name="Webhooks", exact=True)).to_be_visible()
    # A workspace without webhooks offers the first one and the webhook docs.
    hero = page.locator("section").filter(
        has=page.get_by_role("heading", name="No webhooks yet", exact=True)
    )
    expect(hero.get_by_role("link", name="Docs", exact=True)).to_have_attribute(
        "href", re.compile(r"/operations/webhooks/$")
    )
    hero.get_by_role("button", name="New webhook", exact=True).click()
    first = page.get_by_role("dialog", name="New webhook in shared", exact=True)
    first.get_by_role("button", name="Cancel", exact=True).click()
    expect(first).to_have_count(0)
    hook = call(
        state,
        service + "CreateWebhook",
        {
            "workspaceId": workspace,
            "url": "https://hooks.invalid/loco",
            "eventTypes": ["resource.created"],
        },
    )["webhook"]
    hook_id = hook["id"]
    # Seed through the real audit-to-delivery trigger in one transaction and drop the send
    # jobs it queues, so no delivery is sent and every fixture status stays.
    sql(
        state,
        f"""BEGIN;
INSERT INTO audit_log(action,workspace_id,principal_type,credential_type,occurred_at)
SELECT 'resource.created','{workspace}','system','none',NOW() - n * INTERVAL '1 minute' FROM generate_series(1,31) n;
UPDATE webhook_deliveries SET status=CASE WHEN mod(audit_seq,3)=0 THEN 'failed' WHEN mod(audit_seq,3)=1 THEN 'succeeded' ELSE 'pending' END,
next_attempt_at=NOW()+INTERVAL '1 day',attempts=1,last_error='fixture receiver unavailable' WHERE webhook_id='{hook_id}';
DELETE FROM river_job WHERE kind='webhook_delivery' AND (args->>'delivery_id')::uuid IN (
SELECT id FROM webhook_deliveries WHERE webhook_id='{hook_id}');
COMMIT;""",
    )
    page.reload()
    search = page.get_by_role("textbox", name="Search webhooks", exact=True)
    search.fill("no-match")
    expect(page.get_by_text("No webhooks match.", exact=True)).to_be_visible()
    search.fill("resource.created")
    hook_button = page.get_by_role(
        "button", name="Deliveries for https://hooks.invalid/loco", exact=True
    )
    cells = hook_button.locator("xpath=ancestor::tr").get_by_role("cell")
    deliveries_cell = cells.nth(2)
    strip = deliveries_cell.get_by_role("img")
    expect(strip).to_be_visible()
    page.get_by_role(
        "button", name="Deliveries for https://hooks.invalid/loco", exact=True
    ).click()
    drawer = page.get_by_role("dialog", name="hooks.invalid", exact=True)
    expect(page).to_have_url(re.compile(rf"[?&]hook={hook_id}(&|$)"))
    page.reload()
    expect(drawer).to_be_visible()
    fields = drawer.locator("dl").first
    url_text = fields.get_by_text("https://hooks.invalid/loco", exact=True)
    expect(url_text).to_be_visible()
    url_copy = fields.get_by_role("button", name="Copy URL", exact=True)
    id_copy = fields.get_by_role("button", name=hook_id, exact=True)
    for control, expected in (
        (url_copy, "https://hooks.invalid/loco"),
        (id_copy, hook_id),
    ):
        control.click()
        assert copied_text(page) == expected
    deliveries = drawer.get_by_role("list", name="Deliveries", exact=True)
    expect(deliveries.locator("li")).to_have_count(25)
    all_filter = drawer.get_by_role("button", name=re.compile(r"^All\b"))
    expect(all_filter).to_have_attribute("aria-pressed", "true")
    total_count = int(
        sql(
            state,
            f"SELECT COUNT(*) FROM webhook_deliveries WHERE webhook_id='{hook_id}';",
        )
    )
    failing_count = int(
        sql(
            state,
            f"SELECT COUNT(*) FROM webhook_deliveries WHERE webhook_id='{hook_id}' AND mod(audit_seq,3)<>1;",
        )
    )
    expect(all_filter).to_have_text(f"All{total_count}")
    failing_filter = drawer.get_by_role("button", name=re.compile(r"^Failing\b"))
    expect(failing_filter).to_have_text(f"Failing{failing_count}")
    failing_filter.click()
    expect(deliveries.locator("li")).to_have_count(failing_count)
    assert all(
        "Failed" in text or "Retrying" in text
        for text in deliveries.locator("li").all_text_contents()
    )
    assert any(
        method == "ListWebhookDeliveries" and body.get("failing")
        for method, body in requests
    )
    all_filter.click()
    expect(deliveries.locator("li")).to_have_count(25)

    # Hold requests while checking keyboard focus during loading.
    page.route("**/" + service + "ListWebhookDeliveries", slow)
    next_page = drawer.get_by_role("button", name="Next page", exact=True)
    next_page.focus()
    with page.expect_request("**/" + service + "ListWebhookDeliveries"):
        page.keyboard.press("Enter")
    expect(next_page).to_be_focused()
    take_held(page).continue_()
    expect(drawer.get_by_text("26–31 of 31", exact=True)).to_be_visible()
    expect(deliveries.locator("li")).to_have_count(6)
    page.unroute("**/" + service + "ListWebhookDeliveries")
    assert any(
        method == "ListWebhookDeliveries" and body.get("pageToken")
        for method, body in requests
    )
    assert not any(
        method == "ListWebhookDeliveries"
        and body.get("pageToken")
        and body.get("includeTotalCount")
        for method, body in requests
    ), "only the first-page count request asks for totals"
    drawer.get_by_role("button", name="50", exact=True).click()
    expect(drawer.get_by_text("1–31 of 31", exact=True)).to_be_visible()
    assert any(
        method == "ListWebhookDeliveries" and body.get("pageSize") == 50
        for method, body in requests
    )
    drawer.get_by_role("button", name="25", exact=True).click()
    expect(deliveries.locator("li")).to_have_count(25)
    # A failed background refresh keeps the loaded rows and offers a retry.
    page.route("**/" + service + "ListWebhookDeliveries", unavailable)
    page.route("**/" + service + "SendTestEvent", slow)
    send_test = drawer.get_by_role("button", name="Send test event", exact=True)
    send_test.focus()
    with page.expect_request("**/" + service + "SendTestEvent"):
        page.keyboard.press("Enter")
    expect(send_test).to_be_focused()
    # A test event that reaches the server queues a delivery the sender fails against
    # hooks.invalid, which changes the Failing count checked below.
    take_held(page).fulfill(json={})
    expect(page.get_by_text("Sent a test event", exact=True)).to_be_visible()
    expect(send_test).to_be_focused()
    assert any(method == "SendTestEvent" for method, _ in requests)
    expect(drawer.get_by_role("alert")).to_have_text("Could not refresh deliveries.")
    expect(deliveries.locator("li")).to_have_count(25)
    # A press that starts in the drawer and is released over a toast leaves the drawer open.
    retry = drawer.get_by_role("button", name="Retry deliveries", exact=True)
    box = retry.bounding_box()
    page.mouse.move(box["x"] + 10, box["y"] + box["height"] / 2)
    page.mouse.down()
    page.get_by_text("Sent a test event", exact=True).hover()
    page.mouse.up()
    expect(drawer).to_have_attribute("data-open", "")
    retry.focus()
    with expect_rpc(
        page, "ListWebhookDeliveries", lambda body: body.get("webhookId") == hook_id
    ):
        page.keyboard.press("Enter")
    expect(retry).to_be_focused()
    page.unroute("**/" + service + "ListWebhookDeliveries")
    page.keyboard.press("Enter")
    expect(drawer.get_by_role("alert")).to_have_count(0)
    failing_filter.click()
    expect(deliveries.locator("li")).to_have_count(failing_count)
    page.route("**/" + service + "RedeliverWebhookDelivery", slow)
    redeliver = deliveries.get_by_role(
        "button", name="Redeliver resource.created", exact=True
    ).first
    redeliver.focus()
    with page.expect_request("**/" + service + "RedeliverWebhookDelivery"):
        page.keyboard.press("Enter")
    expect(redeliver).to_be_focused()
    take_held(page).continue_()
    expect(
        page.get_by_text("Redelivering resource.created", exact=True)
    ).to_be_visible()
    assert any(method == "RedeliverWebhookDelivery" for method, _ in requests)
    all_filter.click()
    expect(deliveries.locator("li")).to_have_count(25)
    drawer.get_by_role("button", name="Actions for https://hooks.invalid/loco").click()
    page.get_by_role("menuitem", name="Edit", exact=True).click()
    edit = page.get_by_role("dialog", name="Edit webhook", exact=True)
    url = edit.get_by_role("textbox", name="Endpoint URL", exact=True)
    expect(url).to_have_value("https://hooks.invalid/loco")
    url.fill("http://hooks.invalid/loco")
    expect(edit.get_by_role("button", name="Save", exact=True)).to_be_disabled()
    expect(url).to_have_attribute("aria-invalid", "true")
    expect(edit.get_by_text("Use an https:// URL.", exact=True)).to_be_visible()
    url.fill("https://hooks.invalid/updated")
    edit.get_by_role("button", name="All events", exact=True).click()
    page.route("**/" + service + "UpdateWebhook", unavailable)
    edit.get_by_role("button", name="Save", exact=True).click()
    expect(edit.get_by_text("Could not save the webhook.", exact=True)).to_be_visible()
    expect(edit.get_by_role("button", name="Save", exact=True)).to_be_focused()
    page.unroute("**/" + service + "UpdateWebhook")
    edit.get_by_role("button", name="Save", exact=True).click()
    expect(edit).not_to_be_visible()
    updated = call(state, service + "ListWebhooks", {"workspaceId": workspace})[
        "webhooks"
    ]
    assert (
        next(h for h in updated if h["id"] == hook_id)["url"]
        == "https://hooks.invalid/updated"
    )
    drawer = page.get_by_role("dialog", name="hooks.invalid", exact=True)
    drawer.get_by_role(
        "button", name="Actions for https://hooks.invalid/updated"
    ).click()
    page.get_by_role("menuitem", name="Rotate signing secret", exact=True).click()
    rotation = page.get_by_role("dialog", name="Rotate signing secret", exact=True)
    rotation.get_by_role("button", name="1 hour", exact=True).click()
    rotation.get_by_role("button", name="Rotate", exact=True).click()
    secret_dialog = page.get_by_role("dialog", name="New signing secret", exact=True)
    value = secret_dialog.locator("[data-secret-value]")
    assert re.fullmatch(r"•+", value.inner_text()), "the secret starts masked"
    expect(secret_dialog.get_by_text("Copy it now.", exact=False)).to_be_visible()
    secret_dialog.get_by_role("button", name="Show signing secret", exact=True).click()
    secret = value.inner_text()
    assert re.fullmatch(r"whsec_\S+", secret), secret
    secret_dialog.get_by_role("button", name="Hide signing secret", exact=True).click()
    assert re.fullmatch(r"•+", value.inner_text())
    assert secret not in secret_dialog.inner_html(), (
        "the masked dialog holds the secret"
    )
    secret_dialog.get_by_role("button", name="Copy signing secret", exact=True).click()
    assert copied_text(page) == secret
    page.mouse.click(5, 5)
    expect(secret_dialog).to_be_visible()
    secret_dialog.get_by_role("button", name="Done", exact=True).click()
    assert any(
        method == "RotateWebhookSecret" and body["gracePeriodSeconds"] == 3600
        for method, body in requests
    )
    expect(
        drawer.get_by_text("Also signed with the previous secret until", exact=False)
    ).to_be_visible()

    drawer.get_by_role("button", name="Close", exact=True).click()
    page.goto(
        state["ui_url"]
        + f"/org/{org}/wks/{workspace}/webhooks?new=1&types=build.failed"
    )
    creation = page.get_by_role("dialog", name="New webhook in shared", exact=True)
    expect(
        creation.get_by_role("button", name="Choose events", exact=True)
    ).to_have_attribute("aria-pressed", "true")
    builds = creation.get_by_role("checkbox", name=re.compile(r"^Builds "))
    expect(builds).to_have_attribute("aria-checked", "mixed")
    expect(builds).to_have_accessible_name(re.compile(r"^Builds 1 of \d+$"))
    expect(
        creation.get_by_role("button", name="Hide builds events", exact=True)
    ).to_have_attribute("aria-expanded", "true")
    expect(
        creation.get_by_role("checkbox", name="build.failed", exact=True)
    ).to_be_checked()
    expect(creation.get_by_text(re.compile(r"^1 of \d+ events$"))).to_be_visible()
    name = creation.get_by_role("textbox", name="Name (optional)", exact=True)
    expect(name).to_be_focused()
    expect(name).to_have_accessible_description("Shown in the webhook list.")
    expect(creation.get_by_role("textbox").first).to_have_accessible_name(
        "Name (optional)"
    )
    endpoint = creation.get_by_role("textbox", name="Endpoint URL", exact=True)
    endpoint.fill("https://127.0.0.1/hook")
    expect(
        creation.get_by_text("Private and reserved addresses are blocked.", exact=True)
    ).to_be_visible()
    expect(
        creation.get_by_role("button", name="Create webhook", exact=True)
    ).to_be_disabled()
    endpoint.fill("https://hooks.invalid/named")
    name.fill("Billing alerts")
    creation.get_by_role("button", name="Show deployments events", exact=True).click()
    for outcome in ("ready", "failed", "crashed"):
        expect(
            creation.get_by_role("checkbox", name=f"deployment.{outcome}", exact=True)
        ).to_be_visible()
    creation.get_by_role("button", name="Create webhook", exact=True).click()
    signing = page.get_by_role("dialog", name="Signing secret", exact=True)
    page.mouse.click(5, 5)
    expect(signing).to_be_visible()
    expect(signing.get_by_role("button", name="Close", exact=True)).to_have_count(0)
    page.mouse.click(5, 5)
    expect(signing).to_be_visible()
    signing.get_by_role("button", name="Done", exact=True).click()
    named = page.get_by_role(
        "button", name="Deliveries for https://hooks.invalid/named", exact=True
    )
    expect(named).to_contain_text("Billing alerts")
    expect(named).to_contain_text("hooks.invalid/named")
    named.hover()
    expect(page.locator('[data-slot="tooltip-content"]')).to_have_text(
        "https://hooks.invalid/named"
    )
    expect(
        page.get_by_role("button", name="Deliveries for https://hooks.invalid/updated")
    ).to_contain_text("hooks.invalid")
    page.get_by_role("textbox", name="Search webhooks", exact=True).fill("billing")
    expect(named).to_be_visible()
    expect(page.get_by_role("row")).to_have_count(2)
    named.click()
    expect(
        page.get_by_role("dialog", name="Billing alerts", exact=True)
    ).to_be_visible()
    page.keyboard.press("Escape")
    # At the workspace's webhook limit the header says so and blocks a new one.
    sql(
        state,
        f"INSERT INTO org_limit_overrides(org_id, webhooks_per_workspace, reason) VALUES('{org}', 2, 'fixture');",
    )
    try:
        page.reload()
        expect(
            page.get_by_role("link", name="Workspace limit reached", exact=True)
        ).to_be_visible()
        expect(
            page.get_by_role("button", name="New webhook", exact=True)
        ).to_be_disabled()
    finally:
        sql(state, f"DELETE FROM org_limit_overrides WHERE org_id='{org}';")
    assert not errors, errors
    context.close()
    browser.close()
print(
    "PASS: webhook empty state, limit, names, event picker, edit, rotation, test, redelivery, server status filters and paging",
    flush=True,
)
