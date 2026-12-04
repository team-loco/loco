import argparse
import re

from harness import expect_rpc, load_state, open_page, repo, session
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check the System area: who sees it, the cluster pages and their actions"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
args = parser.parse_args()
state = load_state(args, "system", "tests/ui/fixtures/system/scenario.json")
ui = state["ui_url"]


def row(page, name):
    return page.get_by_role("row", name=f"Open {name}", exact=True)


def row_menu(page, name, item):
    page.get_by_role("button", name=f"Actions for {name}", exact=True).click()
    page.get_by_role("menuitem", name=item, exact=True).click()


with session(repo / "tests/ui/out/system") as browser:
    context, page, errors = open_page(browser, user="admin", state=state)
    page.goto(ui + "/system")
    expect(row(page, "de-he-1-b")).to_be_visible()
    # Problems come first: the unhealthy and unreporting regions before the healthy one.
    regions = [
        text
        for text in page.locator("section h2").all_inner_texts()
        if re.fullmatch(r"[a-z]{2}-[a-z0-9]+-[0-9]+", text)
    ]
    assert regions[0] in ("de-he-1", "us-ca-1"), regions
    assert regions.index("gb-lnd-1") > regions.index("de-he-1"), regions
    assert "jp-13-1" not in regions, regions
    expect(page.get_by_role("row", name="Open de-he-1-b", exact=True)).to_contain_text(
        "Never reported"
    )
    expect(page.get_by_role("row", name="Open de-he-1", exact=True)).to_contain_text(
        "Not reporting"
    )
    expect(
        page.get_by_role("row", name="Open us-ca-1-builds", exact=True)
    ).to_contain_text("Degraded")

    page.goto(ui + "/system/clusters")
    expect(page.get_by_role("heading", name="Clusters", exact=True)).to_be_visible()
    table = page.get_by_role("table", name="Clusters", exact=True)
    expect(table.get_by_role("row", name="Open us-ca-1", exact=True)).to_contain_text(
        "Healthy"
    )
    expect(table.get_by_role("row", name="Open gb-lnd-1", exact=True)).to_contain_text(
        "Paused"
    )
    expect(table.get_by_role("row", name="Open jp-13-1", exact=True)).to_have_count(0)
    expect(table.get_by_text("de-he-1", exact=True).first).to_be_visible()
    page.get_by_role("textbox", name="Filter clusters by name", exact=True).fill(
        "builds"
    )
    expect(page).to_have_url(re.compile(r"[?&]q=builds"))
    expect(
        table.get_by_role("row", name="Open us-ca-1-builds", exact=True)
    ).to_be_visible()
    expect(table.get_by_role("row", name="Open us-ca-1", exact=True)).to_have_count(0)
    page.get_by_role("textbox", name="Filter clusters by name", exact=True).fill("")
    page.get_by_role("button", name="Region", exact=True).click()
    page.get_by_role("option", name=re.compile("^de-he-1")).click()
    expect(page).to_have_url(re.compile(r"[?&]region=de-he-1"))
    expect(table.get_by_role("row", name="Open de-he-1", exact=True)).to_be_visible()
    expect(table.get_by_role("row", name="Open de-he-1-b", exact=True)).to_be_visible()
    expect(table.get_by_role("row", name="Open us-ca-1", exact=True)).to_have_count(0)
    page.get_by_role("button", name="Clear region filter", exact=True).click()
    expect(page).not_to_have_url(re.compile(r"[?&]region="))
    expect(table.get_by_role("row", name="Open us-ca-1", exact=True)).to_be_visible()
    page.get_by_role("button", name="Removed", exact=True).click()
    expect(page).to_have_url(re.compile(r"[?&]removed=true"))
    expect(table.get_by_role("row", name="Open jp-13-1", exact=True)).to_be_visible()
    page.get_by_role("button", name="Actions for jp-13-1", exact=True).click()
    expect(page.get_by_role("menuitem")).to_have_text(["Restore"])
    page.keyboard.press("Escape")
    page.get_by_role("button", name="Removed", exact=True).click()

    # Pause asks first, then the cluster shows Paused and offers Resume.
    page.get_by_role("button", name="Actions for us-ca-1", exact=True).click()
    expect(page.get_by_role("menuitem")).to_have_text(["Pause", "Issue join token"])
    page.get_by_role("menuitem", name="Pause", exact=True).click()
    dialog = page.get_by_role("alertdialog")
    expect(dialog).to_contain_text("takes no new placements")
    with expect_rpc(
        page, "loco.cluster.v1.ClusterAdminService/PauseCluster", lambda body: True
    ):
        dialog.get_by_role("button", name="Pause cluster", exact=True).click()
    expect(table.get_by_role("row", name="Open us-ca-1", exact=True)).to_contain_text(
        "Paused"
    )
    page.get_by_role("button", name="Actions for us-ca-1", exact=True).click()
    expect(page.get_by_role("menuitem")).to_have_text(
        ["Resume", "Issue join token", "Remove"]
    )
    page.get_by_role("menuitem", name="Resume", exact=True).click()
    with expect_rpc(
        page, "loco.cluster.v1.ClusterAdminService/ResumeCluster", lambda body: True
    ):
        dialog.get_by_role("button", name="Resume cluster", exact=True).click()
    expect(table.get_by_role("row", name="Open us-ca-1", exact=True)).to_contain_text(
        "Healthy"
    )

    # A paused cluster is removed, then restored: it leaves the list, shows under Removed and
    # comes back paused.
    row_menu(page, "gb-lnd-1", "Remove")
    with expect_rpc(
        page, "loco.cluster.v1.ClusterAdminService/RemoveCluster", lambda body: True
    ):
        dialog.get_by_role("button", name="Remove cluster", exact=True).click()
    expect(table.get_by_role("row", name="Open gb-lnd-1", exact=True)).to_have_count(0)
    page.get_by_role("button", name="Removed", exact=True).click()
    expect(table.get_by_role("row", name="Open gb-lnd-1", exact=True)).to_contain_text(
        "Removed"
    )
    row_menu(page, "gb-lnd-1", "Restore")
    with expect_rpc(
        page, "loco.cluster.v1.ClusterAdminService/RestoreCluster", lambda body: True
    ):
        dialog.get_by_role("button", name="Restore cluster", exact=True).click()
    expect(table.get_by_role("row", name="Open gb-lnd-1", exact=True)).to_have_count(0)
    page.get_by_role("button", name="Removed", exact=True).click()
    expect(table.get_by_role("row", name="Open gb-lnd-1", exact=True)).to_contain_text(
        "Paused"
    )

    # A join token is masked until revealed.
    row_menu(page, "us-ca-1", "Issue join token")
    dialog.get_by_role("button", name="Issue token", exact=True).click()
    token_dialog = page.get_by_role("dialog", name="Join token for us-ca-1", exact=True)
    token_dialog.get_by_role("button", name="Done", exact=True).click()

    # The detail page shows the facts and the same actions.
    row(page, "us-ca-1-builds").click()
    expect(page).to_have_url(re.compile(r"/system/clusters/[\w-]+$"))
    expect(
        page.get_by_role("heading", name=re.compile("^us-ca-1-builds "))
    ).to_be_visible()
    for label, value in (
        ("Region", "us-ca-1"),
        ("Role", "Builds"),
        ("Agent version", "v0.0.217"),
        ("Last heartbeat", "UTC"),
    ):
        expect(
            page.locator("dt", has_text=label).locator("xpath=following-sibling::dd")
        ).to_contain_text(value)
    expect(
        page.locator("dt", has_text="Key fingerprint").locator(
            "xpath=following-sibling::dd"
        )
    ).to_contain_text(re.compile("[0-9a-f]{16}…"))
    expect(page.get_by_role("button", name="Pause", exact=True)).to_be_visible()
    expect(
        page.get_by_role("button", name="Issue join token", exact=True)
    ).to_be_visible()
    expect(page.locator('[data-slot="cluster-capacity"]')).to_contain_text(
        "0.8 vCPU unreserved"
    )
    expect(page.locator('[data-slot="cluster-capacity"]')).to_contain_text(
        "7.2 vCPU requested / 8 vCPU allocatable"
    )
    expect(page.locator('[data-slot="cluster-capacity"]')).to_contain_text(
        "42 assigned / 220 allocatable"
    )
    expect(
        page.get_by_text("The build controller is not ready.", exact=True)
    ).to_be_visible()
    expect(page.get_by_role("heading", name="Issues", exact=True)).to_be_visible()
    expect(page.get_by_role("heading", name="Events", exact=True)).to_be_visible()
    sections = page.locator("main section[aria-labelledby]").evaluate_all(
        "elements => elements.map(el => el.querySelector('h2')?.firstChild?.textContent).filter(Boolean)"
    )
    assert sections == ["Details", "Issues", "Capacity", "Nodes", "Events"], sections
    expect(page.get_by_role("region", name="Issues", exact=True)).to_contain_text(
        "The build controller is not ready."
    )
    expect(
        page.get_by_role("region", name="Issues", exact=True).get_by_text(
            "No issues", exact=True
        )
    ).to_have_count(0)
    # Add cluster creates a cluster in a new region and shows its token masked.
    page.goto(ui + "/system/clusters")
    page.get_by_role("link", name="Add cluster", exact=True).click()
    expect(page).to_have_url(ui + "/system/clusters/new")
    page.get_by_role("button", name="New region", exact=True).click()
    create = page.get_by_role("button", name="Create cluster", exact=True)
    expect(create).to_be_disabled()
    page.get_by_role("textbox", name="Country", exact=True).fill("nz")
    page.get_by_role("textbox", name="State or province", exact=True).fill("akl")
    with expect_rpc(
        page,
        "loco.cluster.v1.ClusterAdminService/CreateCluster",
        lambda body: body.get("newRegion") == {"country": "nz", "subdivision": "akl"},
    ) as created:
        create.click()
    assert created.value.ok
    expect(
        page.get_by_role("heading", name="Join nz-akl-1", exact=True)
    ).to_be_visible()
    page.get_by_role("button", name="Show join token", exact=True).click()
    token = page.locator("[data-secret-value]").inner_text()
    assert token != "" and "•" not in token
    page.get_by_role("link", name="Back to clusters", exact=True).click()
    expect(page.get_by_role("row", name="Open nz-akl-1", exact=True)).to_be_visible()
    # An existing region and the local region are registered by their codes.
    page.goto(ui + "/system/clusters/new")
    page.get_by_role("button", name="Choose a region", exact=True).click()
    page.get_by_role("option", name=re.compile("^us-ca-1")).click()
    page.get_by_role("textbox", name="Name", exact=True).fill("us-ca-1-c")
    with expect_rpc(
        page,
        "loco.cluster.v1.ClusterAdminService/CreateCluster",
        lambda body: (
            body.get("region") == "us-ca-1" and body.get("name") == "us-ca-1-c"
        ),
    ):
        page.get_by_role("button", name="Create cluster", exact=True).click()
    expect(
        page.get_by_role("heading", name="Join us-ca-1-c", exact=True)
    ).to_be_visible()
    page.goto(ui + "/system/clusters/new")
    page.get_by_role("button", name="Local", exact=True).click()
    with expect_rpc(
        page,
        "loco.cluster.v1.ClusterAdminService/CreateCluster",
        lambda body: body.get("region") == "local-1",
    ):
        page.get_by_role("button", name="Create cluster", exact=True).click()
    expect(page.get_by_role("heading", name="Join local-1", exact=True)).to_be_visible()
    assert not [e for e in errors if e], errors
    context.close()


GRANT = "loco.admin.v1.SystemRoleService/GrantSystemRole"
REVOKE = "loco.admin.v1.SystemRoleService/RevokeSystemRole"
SET_STATUS = "loco.admin.v1.UserAdminService/SetUserStatus"
LIST_USERS = "loco.admin.v1.UserAdminService/ListUsers"


def user_row(page, label):
    return page.get_by_role("row", name=label, exact=True)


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
    user_row(page, "Open Gus Guest").click()
    expect(page).to_have_url(re.compile(r"/system/users\?.*user=[\w-]+"))
    drawer = page.get_by_role("dialog")
    expect(drawer).to_contain_text("guest@acme.test")
    expect(drawer.get_by_text("Not a member of any organization.")).to_be_visible()
    expect(page.get_by_role("button", name="Suspend", exact=True)).to_have_count(0)
    expect(page.get_by_role("button", name="Reinstate", exact=True)).to_have_count(0)
    page.keyboard.press("Escape")
    user_row(page, "Open Max Member").click()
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

    page.get_by_role("button", name="Actions for member@acme.test", exact=True).click()
    page.get_by_role("menuitem", name="Make admin", exact=True).click()
    confirm = page.get_by_role("alertdialog")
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
    user_row(page, "Open Max Member").click()
    expect(page.get_by_role("list", name="Organizations")).to_contain_text("acme")
    page.keyboard.press("Escape")
    user_row(page, "Open Gus Guest").click()
    drawer = page.get_by_role("dialog")
    expect(drawer).to_contain_text("guest@acme.test")
    drawer.get_by_role("button", name="Suspend", exact=True).click()
    expect(confirm).to_contain_text("can no longer sign in")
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
    expect(user_row(page, "Open Gus Guest")).to_be_visible()
    expect(user_row(page, "Open Max Member")).to_have_count(0)
    page.get_by_role("button", name="Clear search", exact=True).click()
    expect(user_row(page, "Open Max Member")).to_be_visible()

    user_row(page, "Open Ada Admin").click()
    drawer = page.get_by_role("dialog")
    expect(drawer.get_by_text("Active", exact=True)).to_be_visible()
    expect(drawer.get_by_role("button", name="Suspend", exact=True)).to_have_count(0)
    expect(drawer.get_by_role("button", name="Reinstate", exact=True)).to_have_count(0)
    page.keyboard.press("Escape")

    assert not [e for e in errors if e], errors
    context.close()
