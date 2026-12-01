import argparse
import re
from pathlib import Path
from urllib.parse import parse_qs, urlparse

from harness import (
    call,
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
parser.add_argument("--out", default=str(repo / "tests/ui/out/shell-webhooks"))
args = parser.parse_args()
state = load_state(args, "shell-webhooks", "tests/ui/fixtures/webhooks/scenario.json")
workspace = state["workspaces"]["acme/shared"]
org = state["orgs"]["acme"]["id"]
service = "loco.webhook.v1.WebhookService/"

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
    next_page = drawer.get_by_role("button", name="Next page", exact=True)
    next_page.click()
    expect(drawer.get_by_text("26–31 of 31", exact=True)).to_be_visible()
    expect(deliveries.locator("li")).to_have_count(6)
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
    failing_filter.click()
    expect(deliveries.locator("li")).to_have_count(failing_count)
    redeliver = deliveries.get_by_role(
        "button", name="Redeliver resource.created", exact=True
    ).first
    with expect_rpc(
        page, "RedeliverWebhookDelivery", lambda body: body.get("webhookId") == hook_id
    ):
        redeliver.click()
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
    url.fill("https://hooks.invalid/updated")
    edit.get_by_role("button", name="All events", exact=True).click()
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
    secret_dialog.get_by_role("button", name="Show signing secret", exact=True).click()
    secret = value.inner_text()
    assert re.fullmatch(r"whsec_\S+", secret), secret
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
    name = creation.get_by_role("textbox", name="Name (optional)", exact=True)
    endpoint = creation.get_by_role("textbox", name="Endpoint URL", exact=True)
    endpoint.fill("https://hooks.invalid/named")
    name.fill("Billing alerts")
    creation.get_by_role("button", name="Create webhook", exact=True).click()
    signing = page.get_by_role("dialog", name="Signing secret", exact=True)
    signing.get_by_role("button", name="Done", exact=True).click()
    named = page.get_by_role(
        "button", name="Deliveries for https://hooks.invalid/named", exact=True
    )
    expect(named).to_contain_text("Billing alerts")
    expect(named).to_contain_text("hooks.invalid/named")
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
    "PASS: real webhook deliveries, filters, paging, redelivery, edit, rotation, creation and limits",
    flush=True,
)
