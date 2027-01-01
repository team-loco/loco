import argparse
import re
from datetime import UTC, datetime
from pathlib import Path

from harness import (
    copied_text,
    expect_json,
    expect_rpc,
    load_state,
    open_page,
    repo,
    session,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check cross-tab log preferences and built dashboard reload"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/shell"))
args = parser.parse_args()
state = load_state(args, "shell", "tests/ui/fixtures/system/scenario.json")
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)


def log_preference(browser):
    context, page, errors = open_page(browser, user="admin", state=state)
    entry = {
        "timestamp": datetime.now(UTC).isoformat(),
        "level": "LOG_LEVEL_INFO",
        "body": "handled request",
        "resourceAttributes": {"service.name": "loco-api"},
        "logAttributes": {
            "request": '{"entity":null,"path":"/ListOrgs","id":9007199254740993}'
        },
    }
    context.route(
        "**/loco.admin.v1.ObservabilityAdminService/QueryLogs",
        lambda route: route.fulfill(json={"entries": [entry]}),
    )
    context.route(
        "**/loco.admin.v1.ObservabilityAdminService/QueryLogBuckets",
        lambda route: route.fulfill(json={"buckets": []}),
    )
    page.goto(state["ui_url"] + "/system/logs?live=0")
    page.get_by_role("region", name="Log lines").get_by_role(
        "row", name=re.compile("handled request")
    ).click()
    detail = page.get_by_role("dialog")
    detail.get_by_role("button", name="JSON", exact=True).click()
    toggle = detail.get_by_role("button", name="Parsed JSON", exact=True)
    # The toggle arrives with the JSON view; before it, the last code block is the message.
    expect(toggle).to_be_visible()
    original = detail.locator("[data-slot=code-block] pre").last.inner_text()
    with expect_rpc(
        page,
        "UpdatePreferences",
        lambda body: body == {"account": {"logParsedJson": True}},
    ):
        toggle.click()
    expect(toggle).to_have_attribute("aria-pressed", "true")
    settings = context.new_page()
    settings.goto(state["ui_url"] + "/profile")
    preference = settings.get_by_role("switch", name="Parsed JSON", exact=True)
    expect(preference).to_be_checked()
    with expect_rpc(
        settings,
        "UpdatePreferences",
        lambda body: body == {"account": {"logParsedJson": False}},
    ):
        preference.click()
    # Returning to a tab reads the preferences again.
    page.evaluate(
        "document.dispatchEvent(new Event('visibilitychange', { bubbles: true }))"
    )
    expect(toggle).to_have_attribute("aria-pressed", "false")
    expect(detail.locator("[data-slot=code-block] pre").last).to_have_text(original)
    detail.get_by_role("button", name="Copy JSON", exact=True).click()
    assert copied_text(page) == original
    settings.reload()
    expect(preference).not_to_be_checked()
    with expect_rpc(
        page,
        "UpdatePreferences",
        lambda body: body == {"account": {"logParsedJson": True}},
    ):
        toggle.click()
    settings.reload()
    expect(preference).to_be_checked()
    page.keyboard.press("Escape")
    page.route(
        "**/version.json", lambda route: route.fulfill(json={"version": "sha-newer"})
    )
    with expect_json(
        page, "/version.json", lambda body: body["version"] == "sha-newer"
    ):
        page.evaluate("document.dispatchEvent(new Event('visibilitychange'))")
    toast = page.locator("[data-sonner-toast]").filter(has_text="Loco has been updated")
    expect(toast).to_be_visible()
    reload = toast.get_by_role("button", name="Reload")
    page.evaluate("window.beforeReload = true")
    with page.expect_navigation():
        reload.click()
    assert page.evaluate("window.beforeReload") is None
    assert not errors, errors
    context.close()


with session(out) as browser:
    log_preference(browser)
print("PASS: shell cross-tab preferences and built page reload", flush=True)
