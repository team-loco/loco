import argparse
import re
from pathlib import Path
from urllib.parse import parse_qs, urlparse

from harness import expect_rpc, load_state, open_page, repo, session, sql
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check real webhook and environment changes from workspace settings"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/settings-labels"))
args = parser.parse_args()
state = load_state(
    args, "settings-labels", "tests/ui/fixtures/settings-labels/scenario.json"
)
org_id = state["orgs"]["acme"]["id"]
workspace_id = state["workspaces"]["acme/shared"]
base = f"/org/{org_id}/wks/{workspace_id}/settings"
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
    create = page.get_by_role("button", name="Create webhook", exact=True)
    create.click()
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
    environments = page.get_by_role("region", name="Environments", exact=True)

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
    page.goto(state["ui_url"] + base + "?scope=workspace")
    check_environments(page)
    page.goto(state["ui_url"] + base.rsplit("/settings", 1)[0] + "/webhooks")
    check_webhooks(page)
    assert not errors, errors
    context.close()
print("PASS: real environment and webhook changes")
