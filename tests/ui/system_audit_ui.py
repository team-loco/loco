import argparse
import re

from harness import load_state, open_page, repo, session
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check the System audit log: cross-organization and installation events, its filters, the Loco admin tag"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
args = parser.parse_args()
state = load_state(args, "system-audit", "tests/ui/fixtures/system-audit/scenario.json")
ui = state["ui_url"]
acme = state["orgs"]["acme"]["id"]

with session(repo / "tests/ui/out/system-audit") as browser:
    # A user without a system role cannot reach the page.
    context, page, errors = open_page(browser, user="member", state=state)
    page.goto(ui + "/system/audit")
    expect(
        page.get_by_role("heading", name="Page not found", exact=True)
    ).to_be_visible()
    expect(page.get_by_role("table", name="Audit events")).to_have_count(0)
    context.close()

    # A system reader has no audit log: the System sidebar leaves it out and the page says only admins read it.
    context, page, errors = open_page(browser, user="reader", state=state)
    page.goto(ui + "/system/clusters")
    expect(
        page.locator('[data-slot="sidebar"]').get_by_role(
            "link", name="Clusters", exact=True
        )
    ).to_be_visible()
    expect(
        page.locator('[data-slot="sidebar"]').get_by_role(
            "link", name="Audit log", exact=True
        )
    ).to_have_count(0)
    page.goto(ui + "/system/audit")
    denied = page.get_by_role("alert")
    expect(
        denied.get_by_text(
            "Only installation admins can see the installation audit log", exact=True
        )
    ).to_be_visible()
    expect(denied).to_contain_text("System reader")
    expect(denied).not_to_contain_text("Member")
    # Nothing to search, filter or stream for someone who cannot read the log.
    expect(page.get_by_role("table", name="Audit events")).to_have_count(0)
    expect(page.get_by_role("combobox", name="Search and filter")).to_have_count(0)
    expect(page.get_by_role("button", name="Live", exact=True)).to_have_count(0)
    expect(page.get_by_role("button", name=re.compile(r"^Past 7 days"))).to_have_count(
        0
    )
    expect(page.get_by_role("button", name="Event", exact=True)).to_have_count(0)
    context.close()

    # A system admin reads every organization's records and the installation's own.
    context, page, errors = open_page(browser, user="admin", state=state)
    page.goto(ui + "/dashboard")
    page.locator('[data-slot="account-button"]').click()
    page.get_by_role("menuitemcheckbox", name="System", exact=True).click()
    sidebar = page.locator('[data-slot="sidebar"]')
    # An organization's sidebar has its own Audit log link; wait for the System sidebar.
    expect(sidebar.get_by_role("link", name="Clusters", exact=True)).to_be_visible()
    sidebar.get_by_role("link", name="Audit log", exact=True).click()
    expect(page).to_have_url(re.compile(r"/system/audit"))
    expect(page.locator('[data-slot="system-tag"]')).to_have_text("System")
    table = page.get_by_role("table", name="Audit events")
    expect(table).to_be_visible()
    expect(table.get_by_role("columnheader", name="Organization")).to_be_visible()
    suspended = table.get_by_role("row").filter(has_text="Suspended the organization")
    expect(suspended).to_have_count(1)
    expect(suspended.locator('[data-slot="operator-tag"]')).to_have_text("Loco admin")
    expect(suspended).to_contain_text("via the dashboard")
    expect(suspended.locator('[data-slot="outcome"]')).to_have_count(0)
    updated = table.get_by_role("row").filter(has_text="Updated the organization")
    expect(updated).to_have_count(2)
    expect(updated.locator('[data-slot="operator-tag"]')).to_have_count(0)
    paused = table.get_by_role("row").filter(has_text="Paused a cluster")
    expect(paused).to_have_count(1)
    expect(paused).to_contain_text("Installation")
    expect(table.get_by_role("row").filter(has_text="Suspended a user")).to_have_count(
        1
    )

    # The column names each organization.
    expect(suspended).to_contain_text("acme")
    expect(updated.filter(has_text="labs")).to_have_count(1)

    # The organization filter lists the 20 newest organizations and those the shown events name; search reaches the older acme, and choosing it filters the log.
    page.get_by_role("button", name="Organization", exact=True).click()
    expect(page.get_by_role("option", name="bulk-20")).to_have_count(1)
    page.get_by_placeholder("Find an organization").fill("acme")
    expect(page.get_by_role("option", name="bulk-20")).to_have_count(0)
    page.get_by_role("option", name="acme", exact=True).click()
    expect(page).to_have_url(re.compile(rf"[?&]org={acme}"))
    expect(updated).to_have_count(1)
    expect(paused).to_have_count(0)

    # Installation only keeps the events that belong to no organization.
    page.get_by_role("button", name="Installation only", exact=True).click()
    expect(page).to_have_url(re.compile(r"[?&]installation=true"))
    expect(page).not_to_have_url(re.compile(r"[?&]org="))
    expect(paused).to_have_count(1)
    expect(table.get_by_role("row").filter(has_text="Suspended a user")).to_have_count(
        1
    )
    expect(suspended).to_have_count(0)

    # The drawer opens from the URL and names the organization and the Loco admin.
    page.goto(ui + "/system/audit")
    suspended.click()
    expect(page).to_have_url(re.compile(r"[?&]event="))
    drawer = page.get_by_role("dialog")
    expect(
        drawer.get_by_role("heading", name="Suspended the organization", exact=True)
    ).to_be_visible()
    expect(drawer.locator('[data-slot="operator-tag"]')).to_have_text("Loco admin")
    organization = drawer.locator("dt", has_text=re.compile("^Organization$"))
    expect(organization.locator("xpath=following-sibling::dd")).to_have_text("acme")
    # JSON keys and string values use the normal application syntax colors.
    code = drawer.locator("[data-slot=code-block] code")
    colors = code.locator("span[style]").evaluate_all(
        "els => [...new Set(els.map(el => getComputedStyle(el).color))]"
    )
    assert len(colors) >= 3, colors
    # Reloading keeps the drawer open on the same event.
    event_url = page.url
    page.reload()
    expect(page).to_have_url(event_url)
    expect(
        page.get_by_role("dialog").get_by_role(
            "heading", name="Suspended the organization", exact=True
        )
    ).to_be_visible()

    # A link naming an organization and installation only keeps the organization.
    page.goto(ui + f"/system/audit?org={acme}&installation=true")
    expect(page).to_have_url(re.compile(rf"[?&]org={acme}"))
    expect(page).not_to_have_url(re.compile(r"[?&]installation="))
    expect(page.get_by_text("an organization is selected", exact=False)).to_be_visible()
    expect(page.get_by_role("table", name="Audit events")).to_contain_text(
        "Suspended the organization"
    )
    expect(page.get_by_role("table", name="Audit events")).not_to_contain_text(
        "Paused a cluster"
    )
    assert not [e for e in errors if e], errors
    context.close()

    # The organization's own log shows the tag, and its owner sees no installation events.
    context, page, errors = open_page(browser, user="member", state=state)
    page.goto(ui + f"/org/{acme}/audit")
    table = page.get_by_role("table", name="Audit events")
    suspended = table.get_by_role("row").filter(has_text="Suspended the organization")
    expect(suspended.locator('[data-slot="operator-tag"]')).to_have_text("Loco admin")
    expect(
        table.get_by_role("row")
        .filter(has_text="Updated the organization")
        .locator('[data-slot="operator-tag"]')
    ).to_have_count(0)
    expect(table.get_by_role("columnheader", name="Organization")).to_have_count(0)
    expect(table).not_to_contain_text("Paused a cluster")

    # An organization's log ignores the System-only filter in its link.
    page.goto(ui + f"/org/{acme}/audit?installation=true")
    expect(page).not_to_have_url(re.compile(r"[?&]installation="))
    expect(table).to_contain_text("Suspended the organization")
    expect(table).not_to_contain_text("Paused a cluster")
    context.close()
