import argparse
import re

from harness import expect_rpc, load_state, open_page, repo, session
from playwright.sync_api import TimeoutError as PlaywrightTimeoutError, expect

parser = argparse.ArgumentParser(
    description="Check the System Operators and Users pages: who sees controls, role grants and suspension"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
args = parser.parse_args()
state = load_state(
    args, "system-people", "tests/ui/fixtures/system-people/scenario.json"
)
ui = state["ui_url"]

GRANT = "loco.admin.v1.SystemRoleService/GrantSystemRole"
REVOKE = "loco.admin.v1.SystemRoleService/RevokeSystemRole"
SET_STATUS = "loco.user.v1.UserService/SetUserStatus"
LIST_USERS = "loco.user.v1.UserService/ListUsers"
GET_USER = "loco.user.v1.UserService/GetUser"


def row(page, label):
    return page.get_by_role("row", name=label, exact=True)


def listing(route):
    """Answers ListUsers with two one-user pages, so paging is observable."""
    token = (route.request.post_data_json or {}).get("pageToken", "")
    first = token == ""
    route.fulfill(
        json={
            "users": [
                {
                    "id": "00000000-0000-4000-8000-00000000000"
                    + ("1" if first else "2"),
                    "email": "first@page.test" if first else "second@page.test",
                    "name": "First Page" if first else "Second Page",
                }
            ],
            **({"nextPageToken": "page-2"} if first else {}),
        }
    )


def toast(page, text):
    return page.locator("[data-sonner-toast]").filter(has_text=text)


def holder(page, email):
    return (
        page.get_by_role("table", name="Operators", exact=True)
        .get_by_role("row")
        .filter(has_text=email)
    )


with session(repo / "tests/ui/out/system-people") as browser:
    # A system reader sees both lists and no control that changes anything.
    context, page, errors = open_page(browser, user="reader", state=state)
    page.goto(ui + "/system/operators")
    expect(page.get_by_role("heading", name="Operators", exact=True)).to_be_visible()
    operators = page.get_by_role("table", name="Operators", exact=True)
    expect(operators).to_contain_text("admin@loco.test")
    expect(operators).to_contain_text("Configuration and grant")
    waiting = page.get_by_role("table", name="Pending", exact=True)
    expect(waiting).to_contain_text("ops@loco.test")
    expect(waiting).to_contain_text("audit@loco.test")
    expect(page.get_by_role("button", name="Grant role", exact=True)).to_have_count(0)
    expect(page.get_by_role("button", name=re.compile("^Actions for"))).to_have_count(0)
    page.goto(ui + "/system/users")
    users = page.get_by_role("table", name="Users", exact=True)
    row(page, "Open Gus Guest").click()
    expect(page).to_have_url(re.compile(r"/system/users\?.*user=[\w-]+"))
    drawer = page.get_by_role("dialog")
    expect(drawer).to_contain_text("guest@acme.test")
    expect(drawer.get_by_text("Not a member of any organization.")).to_be_visible()
    page.set_viewport_size({"width": 390, "height": 844})
    copy_id = drawer.get_by_title("Copy user ID", exact=True)
    expect(copy_id).to_be_visible()
    # The drawer lays out again after the resize; wait for the copy button to settle inside it.
    try:
        page.wait_for_function(
            "([copy, drawer]) => copy.getBoundingClientRect().right <= drawer.getBoundingClientRect().right",
            arg=[copy_id.element_handle(), drawer.element_handle()],
            timeout=5000,
        )
    except PlaywrightTimeoutError:
        copy_box, drawer_box = copy_id.bounding_box(), drawer.bounding_box()
        assert (
            copy_box["x"] + copy_box["width"] <= drawer_box["x"] + drawer_box["width"]
        ), (copy_box, drawer_box)
    page.set_viewport_size({"width": 1280, "height": 800})
    expect(page.get_by_role("button", name="Suspend", exact=True)).to_have_count(0)
    expect(page.get_by_role("button", name="Reinstate", exact=True)).to_have_count(0)
    page.keyboard.press("Escape")
    row(page, "Open Max Member").click()
    expect(page.get_by_role("list", name="Organizations")).to_contain_text("acme")
    assert not [e for e in errors if e], errors
    context.close()

    # A system admin grants, changes and revokes a role, and learns why some changes are refused.
    context, page, errors = open_page(browser, user="admin", state=state)
    page.goto(ui + "/system/operators")
    operators = page.get_by_role("table", name="Operators", exact=True)
    page.get_by_role("textbox", name="Filter operators by email", exact=True).fill(
        "reader"
    )
    expect(page).to_have_url(re.compile(r"[?&]q=reader"))
    expect(holder(page, "second@loco.test")).to_have_count(0)
    page.get_by_role("textbox", name="Filter operators by email", exact=True).fill("")

    page.get_by_role("button", name="Grant role", exact=True).click()
    dialog = page.get_by_role("dialog", name="Grant role", exact=True)
    submit = dialog.get_by_role("button", name="Grant read role", exact=True)
    expect(submit).to_be_disabled()
    dialog.get_by_role("textbox", name="Email", exact=True).fill("nobody@acme.test")
    expect(dialog).to_contain_text("No user has this email")
    dialog.get_by_role("textbox", name="Email", exact=True).fill("member@acme.test")
    expect(dialog).to_contain_text("Account found: Max Member")
    with expect_rpc(
        page, GRANT, lambda body: body.get("role") == "SYSTEM_ROLE_READ"
    ) as granted:
        submit.click()
    assert granted.value.ok
    member = holder(page, "member@acme.test")
    expect(member).to_contain_text("Read")
    expect(member).to_contain_text("Grant")

    # The API refuses a role below a configured one, and the page shows its message.
    page.get_by_role("button", name="Grant role", exact=True).click()
    dialog.get_by_role("textbox", name="Email", exact=True).fill("admin@loco.test")
    expect(dialog).to_contain_text("Account found: Ada Admin")
    dialog.get_by_role("button", name="Grant read role", exact=True).click()
    expect(
        toast(page, "change the configuration to lower or remove that role")
    ).to_be_visible()
    dialog.get_by_role("button", name="Cancel", exact=True).click()

    # A failed account lookup says so instead of claiming the user has no account.
    page.route(
        "**/" + GET_USER,
        lambda route: route.fulfill(
            status=412,
            json={"code": "failed_precondition", "message": "directory unavailable"},
        ),
    )
    page.get_by_role("button", name="Grant role", exact=True).click()
    dialog.get_by_role("textbox", name="Email", exact=True).fill("guest@acme.test")
    expect(dialog).to_contain_text("Directory unavailable")
    expect(dialog).not_to_contain_text("No user has this email")
    dialog.get_by_role("button", name="Cancel", exact=True).click()
    page.unroute("**/" + GET_USER)

    page.get_by_role("button", name="Actions for member@acme.test", exact=True).click()
    page.get_by_role("menuitem", name="Make admin", exact=True).click()
    confirm = page.get_by_role("alertdialog")
    confirm.get_by_role("button", name="Cancel", exact=True).click()
    expect(member).to_contain_text("Read")
    page.get_by_role("button", name="Actions for member@acme.test", exact=True).click()
    page.get_by_role("menuitem", name="Make admin", exact=True).click()
    with expect_rpc(page, GRANT, lambda body: body.get("role") == "SYSTEM_ROLE_ADMIN"):
        confirm.get_by_role("button", name="Make admin", exact=True).click()
    expect(member).to_contain_text("Admin")

    # A configured admin cannot be lowered, and a configured role has no grant to revoke.
    page.get_by_role("button", name="Actions for admin@loco.test", exact=True).click()
    expect(
        page.get_by_role("menuitem", name="Make reader", exact=True)
    ).to_have_attribute("aria-disabled", "true")
    expect(page.get_by_role("menu")).to_contain_text("configured admin")
    expect(
        page.get_by_role("menuitem", name="Revoke grant", exact=True)
    ).to_have_attribute("aria-disabled", "true")
    expect(page.get_by_role("menu")).to_contain_text("API configuration")
    page.keyboard.press("Escape")
    expect(page.get_by_role("menu")).to_have_count(0)

    page.get_by_role("button", name="Actions for member@acme.test", exact=True).click()
    page.get_by_role("menuitem", name="Revoke grant", exact=True).click()
    expect(confirm).to_contain_text("loses the role this grant gave")
    with expect_rpc(page, REVOKE, lambda body: True):
        confirm.get_by_role("button", name="Revoke grant", exact=True).click()
    expect(member).to_have_count(0)

    # A system admin sees a user's organizations and suspends and reinstates them behind a confirm step.
    page.goto(ui + "/system/users")
    row(page, "Open Max Member").click()
    expect(page.get_by_role("list", name="Organizations")).to_contain_text("acme")
    page.keyboard.press("Escape")
    row(page, "Open Gus Guest").click()
    drawer = page.get_by_role("dialog")
    expect(drawer).to_contain_text("guest@acme.test")
    drawer.get_by_role("button", name="Suspend", exact=True).click()
    expect(confirm).to_contain_text("can no longer sign in")
    confirm.get_by_role("button", name="Cancel", exact=True).click()
    drawer.get_by_role("button", name="Suspend", exact=True).click()
    with expect_rpc(
        page,
        SET_STATUS,
        lambda body: (
            body.get("status") == "USER_STATUS_SUSPENDED"
            and body.get("userId") is not None
        ),
    ) as suspended:
        confirm.get_by_role("button", name="Suspend user", exact=True).click()
    assert suspended.value.ok
    expect(confirm).to_have_count(0)
    expect(toast(page, "Suspended Gus Guest")).to_be_visible()
    expect(drawer.get_by_text("Suspended", exact=True)).to_be_visible()
    expect(drawer.get_by_role("button", name="Suspend", exact=True)).to_have_count(0)
    drawer.get_by_role("button", name="Reinstate", exact=True).click()
    with expect_rpc(
        page, SET_STATUS, lambda body: body.get("status") == "USER_STATUS_ACTIVE"
    ) as reinstated:
        confirm.get_by_role("button", name="Reinstate user", exact=True).click()
    assert reinstated.value.ok
    expect(toast(page, "Reinstated Gus Guest")).to_be_visible()
    page.keyboard.press("Escape")
    expect(page).not_to_have_url(re.compile(r"user="))

    # Search reaches the server, resets paging, and clears back to the full list.
    search = page.get_by_role("textbox", name="Search users", exact=True)
    with expect_rpc(page, LIST_USERS, lambda body: body.get("query") == "GUS"):
        search.fill("GUS")
    expect(row(page, "Open Gus Guest")).to_be_visible()
    expect(row(page, "Open Max Member")).to_have_count(0)
    page.get_by_role("button", name="Clear search", exact=True).click()
    expect(row(page, "Open Max Member")).to_be_visible()

    # A failed search keeps its controls available so clearing it recovers.
    def fail_search(route):
        if (route.request.post_data_json or {}).get("query") == "failure":
            route.fulfill(
                status=503,
                json={"code": "unavailable", "message": "User search unavailable"},
            )
        else:
            route.fallback()

    page.route("**/" + LIST_USERS, fail_search)
    search.fill("failure")
    expect(page.get_by_text("User search unavailable.", exact=True)).to_be_visible()
    expect(search).to_be_visible()
    page.get_by_role("button", name="Clear search", exact=True).click()
    expect(row(page, "Open Max Member")).to_be_visible()
    page.unroute("**/" + LIST_USERS, fail_search)
    row(page, "Open Ada Admin").click()
    drawer = page.get_by_role("dialog")
    expect(drawer.get_by_text("Active", exact=True)).to_be_visible()
    expect(drawer.get_by_role("button", name="Suspend", exact=True)).to_have_count(0)
    expect(drawer.get_by_role("button", name="Reinstate", exact=True)).to_have_count(0)
    page.keyboard.press("Escape")
    row(page, "Open Max Member").click()
    page.get_by_role("list", name="Organizations").get_by_role(
        "link", name="acme", exact=True
    ).click()
    expect(page).to_have_url(re.compile(r"/system/orgs/"))
    expect(page.get_by_role("table", name="Members", exact=True)).to_contain_text(
        "member@acme.test"
    )

    # System has no palette control or shortcut; leaving it restores both.
    expect(page.get_by_role("button", name="Search and run commands")).to_have_count(0)
    page.keyboard.press("ControlOrMeta+k")
    expect(page.get_by_role("dialog", name="Command palette")).to_have_count(0)
    page.goto(ui + "/dashboard")
    expect(page.get_by_role("button", name="Search and run commands")).to_be_visible()
    page.keyboard.press("ControlOrMeta+k")
    expect(page.get_by_role("dialog", name="Command palette")).to_be_visible()
    page.keyboard.press("Escape")

    # Pages follow the API's page tokens, kept in the URL.
    page.route("**/" + LIST_USERS, listing)
    page.goto(ui + "/system/users")
    expect(row(page, "Open First Page")).to_be_visible()
    page.get_by_role("button", name="Next page", exact=True).click()
    expect(page).to_have_url(re.compile(r"pages=page-2"))
    expect(row(page, "Open Second Page")).to_be_visible()
    expect(page.get_by_role("button", name="Next page", exact=True)).to_be_disabled()
    page.get_by_role("button", name="Previous page", exact=True).click()
    expect(row(page, "Open First Page")).to_be_visible()
    assert not [e for e in errors if e], errors
    context.close()
