import argparse
import re
import uuid

from harness import (
    call,
    choose,
    copied_text,
    evidence,
    expect_rpc,
    load_state,
    open_page,
    repo,
    session,
    sql,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check organization role changes in the production UI"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
args = parser.parse_args()
state = load_state(args, "org-access", "tests/ui/fixtures/org-roles/scenario.json")
org = state["orgs"]["acme"]["id"]
path = state["ui_url"] + f"/org/{org}/team"

with session(repo / "tests/ui/out/org_roles") as browser:
    context, page, errors = open_page(browser, state=state)
    requests = []
    page.on("request", lambda request: requests.append(request.url))
    page.goto(state["ui_url"] + "/organizations")
    organizations = page.get_by_role("table", name="Organizations", exact=True)
    expect(
        organizations.get_by_role("columnheader", name="Workspaces", exact=True)
    ).to_be_visible()
    expect(organizations.get_by_text("Admin", exact=True)).to_be_visible()
    row = organizations.get_by_role("row", name="Open acme", exact=True)
    expect(row.get_by_role("cell").nth(2)).to_have_text("2")
    expect(row.get_by_role("cell").nth(3)).to_have_text("3")
    page.get_by_role("button", name="Actions for acme", exact=True).click()
    expect(page.get_by_role("menuitem", name="Settings", exact=True)).to_be_visible()
    choose(page.get_by_role("menuitem", name="Delete organization", exact=True))
    expect(page).to_have_url(re.compile(r"#organization-danger$"))
    expect(
        page.get_by_role("button", name="Delete organization", exact=True)
    ).to_be_in_viewport()
    page.goto(state["ui_url"] + "/organizations?new=1")
    dialog = page.get_by_role("dialog", name="New organization", exact=True)
    name = dialog.get_by_role("textbox", name="Name", exact=True)
    create = dialog.get_by_role("button", name="Create", exact=True)
    for duplicate in ("acme", "ACME"):
        with expect_rpc(
            page,
            "ListUserOrgs",
            lambda body, expected=duplicate: body.get("name") == expected,
        ):
            name.fill(duplicate)
        expect(dialog.get_by_text(f"{duplicate} is taken.", exact=True)).to_be_visible()
        expect(create).to_be_disabled()
    name.fill("  Acme & Partners 🚀  ")
    with expect_rpc(
        page, "CreateOrg", lambda body: body.get("name") == "Acme & Partners 🚀"
    ) as creation:
        create.click()
    assert creation.value.ok
    assert creation.value.request.post_data_json == {"name": "Acme & Partners 🚀"}
    expect(dialog).to_be_hidden()
    created_org = creation.value.json()["orgId"]
    workspaces = call(
        state,
        "loco.workspace.v1.WorkspaceService/ListOrgWorkspaces",
        {"orgId": created_org},
    ).get("workspaces", [])
    assert [workspace["name"] for workspace in workspaces] == ["default"], workspaces
    expect(page).to_have_url(
        re.compile(rf"/org/{created_org}/wks/{workspaces[0]['id']}(\?env=[\w-]+)?$")
    )
    call(state, "loco.org.v1.OrgService/DeleteOrg", {"orgId": created_org})
    shared = state["workspaces"]["acme/shared"]
    page.goto(state["ui_url"] + f"/org/{org}/wks/{shared}/resources")
    page.get_by_title("Switch workspace", exact=True).click()
    workspaces_menu = page.get_by_role("group", name="Workspaces in acme", exact=True)
    expect(
        workspaces_menu.get_by_role("menuitem", name="shared", exact=True)
    ).to_be_visible()
    expect(page.get_by_role("menuitem", name="New organization")).to_have_count(0)
    page.keyboard.press("Escape")
    page.get_by_title("Switch organization", exact=True).click()
    expect(page.get_by_role("menuitem", name="acme", exact=True)).to_be_visible()
    expect(
        page.get_by_role("menuitem", name="Organization settings", exact=True)
    ).to_have_count(0)
    page.get_by_role("menuitem", name="New organization", exact=True).click()
    sidebar_name = "sidebar-" + uuid.uuid4().hex[:8]
    name.fill(sidebar_name)
    workspace_rpc = "**/loco.workspace.v1.WorkspaceService/CreateWorkspace"
    context.route(
        workspace_rpc,
        lambda route: route.fulfill(
            status=503,
            json={"code": "unavailable", "message": "Workspace creation unavailable"},
        ),
    )
    before_orgs = sum(url.endswith("/CreateOrg") for url in requests)
    with expect_rpc(
        page, "CreateOrg", lambda body: body.get("name") == sidebar_name
    ) as sidebar_creation:
        create.click()
    expect(
        page.get_by_text("Workspace creation unavailable.", exact=True)
    ).to_be_visible()
    expect(name).to_be_disabled()
    expect(create).to_be_enabled()
    sidebar_org = sidebar_creation.value.json()["orgId"]
    context.unroute(workspace_rpc)
    with expect_rpc(
        page, "CreateWorkspace", lambda body: body.get("orgId") == sidebar_org
    ) as workspace_creation:
        create.click()
    assert workspace_creation.value.ok
    workspace_id = workspace_creation.value.json()["workspaceId"]
    expect(dialog).to_be_hidden()
    expect(page).to_have_url(
        re.compile(rf"/org/{sidebar_org}/wks/{workspace_id}(\?env=[\w-]+)?$")
    )
    assert sum(url.endswith("/CreateOrg") for url in requests) == before_orgs + 1
    workspaces = call(
        state,
        "loco.workspace.v1.WorkspaceService/ListOrgWorkspaces",
        {"orgId": sidebar_org},
    ).get("workspaces", [])
    assert [workspace["name"] for workspace in workspaces] == ["default"], workspaces
    call(state, "loco.org.v1.OrgService/DeleteOrg", {"orgId": sidebar_org})
    page.goto(path)
    scopes_before = sum(url.endswith("/GetScopes") for url in requests)
    member_role = page.get_by_role(
        "button", name="Change role for Max Member", exact=True
    )
    owner_role = page.get_by_role(
        "button", name="Change role for Olivia Owner", exact=True
    )
    expect(member_role).to_have_text("Member")
    expect(owner_role).to_be_disabled()
    expect(owner_role).to_have_text("Admin")
    member_role.click()
    choose(page.get_by_role("menuitem", name=re.compile(r"^Admin")))
    page.get_by_role("button", name="Change role", exact=True).click()
    expect(member_role).to_have_text("Admin")
    member_row = page.get_by_role("row").filter(has_text="Max Member")
    expect(member_row.get_by_role("cell").nth(1)).to_have_text("Member")
    expect(member_row.get_by_text("All workspaces", exact=True)).to_be_visible()
    page.get_by_role("button", name="Actions for Max Member", exact=True).click()
    choose(page.get_by_role("menuitem", name="Change role", exact=True))
    choose(page.get_by_role("menuitem", name=re.compile(r"^Member")))
    page.get_by_role("button", name="Change role", exact=True).click()
    expect(member_role).to_have_text("Member")
    expect(member_row.get_by_text("shared", exact=True)).to_be_visible()
    page.get_by_role("button", name="Workspace", exact=True).click()
    find = page.get_by_placeholder("Find a workspace", exact=True)
    shared_option = page.get_by_role("option", name=re.compile(r"^shared"))
    sibling_option = page.get_by_role("option", name=re.compile(r"^sibling"))
    with expect_rpc(page, "ListOrgWorkspaces", lambda body: body.get("query") == "sib"):
        find.fill("sib")
    expect(sibling_option).to_be_visible()
    expect(shared_option).to_have_count(0)
    find.fill("")
    shared_option.click()
    expect(page).to_have_url(re.compile(r"[?&]ws="))
    page.locator('[data-slot="filter-control"]').get_by_role(
        "button", name="shared", exact=True
    ).click()
    find.fill("sib")
    expect(sibling_option).to_be_visible()
    expect(shared_option).to_be_visible()
    page.keyboard.press("Escape")
    expect(page.get_by_role("row").filter(has_text="Lee Leaver")).to_have_count(0)
    expect(member_row).to_be_visible()
    page.get_by_role("button", name="Clear workspace filter", exact=True).click()
    expect(page.get_by_role("row").filter(has_text="Lee Leaver")).to_have_count(1)
    page.get_by_role("button", name="Actions for Max Member", exact=True).click()
    choose(page.get_by_role("menuitem", name="Workspace access", exact=True))
    drawer = page.get_by_role("dialog", name="Max Member")
    expect(page).to_have_url(re.compile(r"[?&]access="))
    expect(
        drawer.get_by_role("group", name="Access to shared", exact=True)
    ).to_be_visible()
    expect(
        drawer.get_by_role("group", name="Access to sibling", exact=True)
    ).to_have_count(0)
    drawer.get_by_role("button", name=re.compile(r"^All workspaces")).click()
    expect(
        drawer.get_by_role("group", name="Access to sibling", exact=True)
    ).to_be_visible()
    with expect_rpc(page, "ListOrgWorkspaces", lambda body: body.get("query") == "sib"):
        drawer.get_by_label("Search workspaces", exact=True).fill("sib")
    expect(
        drawer.get_by_role("group", name="Access to sibling", exact=True)
    ).to_be_visible()
    expect(
        drawer.get_by_role("group", name="Access to shared", exact=True)
    ).to_have_count(0)
    expect(page).to_have_url(re.compile(r"[?&]af=all(&|$)"))
    expect(page).to_have_url(re.compile(r"[?&]aq=sib(&|$)"))
    page.reload()
    expect(drawer.get_by_label("Search workspaces", exact=True)).to_have_value("sib")
    expect(
        drawer.get_by_role("button", name=re.compile(r"^All workspaces"))
    ).to_have_attribute("aria-pressed", "true")
    sibling_access = drawer.get_by_role("group", name="Access to sibling", exact=True)
    sibling_read = sibling_access.get_by_role("button", name="Read", exact=True)
    sibling_read.click()
    expect(sibling_read).to_have_attribute("aria-pressed", "true")
    resource = evidence.seed_resources(
        state,
        [
            {
                "workspace": "acme/sibling",
                "name": "api",
                "service": {
                    "routing": {"port": 8080},
                    "regions": {
                        "us-ca-1": {"enabled": True, "cpu": "100m", "memory": "128Mi"}
                    },
                },
            }
        ],
    )["acme/sibling/api"]
    grants = (
        "SELECT count(*) FROM user_scopes WHERE entity_type = 'resource' "
        f"AND entity_id = '{resource}' AND user_id = '{state['users']['member']['id']}'"
    )
    sql(
        state,
        "INSERT INTO user_scopes (user_id, entity_type, entity_id, scope) "
        f"VALUES ('{state['users']['member']['id']}', 'resource', '{resource}', 'write')",
    )
    sibling_write = sibling_access.get_by_role("button", name="Write", exact=True)
    sibling_write.click()
    expect(sibling_write).to_have_attribute("aria-pressed", "true")
    sibling_read.click()
    expect(sibling_read).to_have_attribute("aria-pressed", "true")
    assert sql(state, grants).strip() == "1"
    page.keyboard.press("Escape")
    expect(page).not_to_have_url(re.compile(r"[?&](access|aq|af)="))
    # Filtering by a workspace puts that workspace first in each row.
    sibling = state["workspaces"]["acme/sibling"]
    page.goto(path + f"?ws={sibling}")
    expect(member_row.get_by_text("sibling", exact=True)).to_be_visible()
    expect(member_row.get_by_text("shared", exact=True)).to_have_count(0)
    expect(member_row).to_contain_text("+1 more")
    page.get_by_role("button", name="Clear workspace filter", exact=True).click()
    expect(member_row.get_by_text("shared", exact=True)).to_be_visible()
    scopes_before = sum(url.endswith("/GetScopes") for url in requests)
    page.get_by_role("button", name="Actions for Max Member", exact=True).click()
    choose(page.get_by_role("menuitem", name="Workspace access", exact=True))
    drawer.get_by_role("button", name=re.compile(r"^Has access")).click()
    expect(sibling_read).to_have_attribute("aria-pressed", "true")
    sibling_access.get_by_role("button", name="None", exact=True).click()
    expect(sibling_access).to_have_count(0)
    assert sql(state, grants).strip() == "0"
    page.keyboard.press("Escape")
    expect(page).not_to_have_url(re.compile(r"[?&]access="))
    member_role.click()
    choose(page.get_by_role("menuitem", name=re.compile(r"^Admin")))
    page.get_by_role("button", name="Change role", exact=True).click()
    expect(member_role).to_have_text("Admin")
    assert sum(url.endswith("/GetScopes") for url in requests) == scopes_before
    page.get_by_role("button", name="Actions for Lee Leaver", exact=True).click()
    choose(page.get_by_role("menuitem", name="Remove from acme", exact=True))
    expect(page.get_by_role("alertdialog")).to_contain_text("Remove Lee Leaver?")
    page.get_by_role("button", name="Remove", exact=True).click()
    expect(page.get_by_text("Removed Lee Leaver", exact=True)).to_be_visible()
    expect(page.get_by_role("row").filter(has_text="Lee Leaver")).to_have_count(0)
    call(
        state,
        "loco.org.v1.OrgService/SetOrgMemberRole",
        {
            "orgId": org,
            "userId": state["users"]["owner"]["id"],
            "role": "ORG_ROLE_MEMBER",
        },
        user="member",
    )
    page.reload()
    expect(owner_role).to_have_text("Member")
    expect(owner_role).to_be_disabled()
    expect(member_role).to_be_disabled()
    for user, role in (("owner", "ORG_ROLE_ADMIN"), ("member", "ORG_ROLE_MEMBER")):
        call(
            state,
            "loco.org.v1.OrgService/SetOrgMemberRole",
            {
                "orgId": org,
                "userId": state["users"][user]["id"],
                "role": role,
            },
            user="member",
        )
    assert not errors, errors
    context.close()
    context, page, errors = open_page(browser, "member", state=state)
    call(
        state,
        "loco.workspace.v1.WorkspaceService/CreateMember",
        {
            "workspaceId": sibling,
            "userId": state["users"]["member"]["id"],
            "scopes": ["read"],
        },
    )
    page.goto(path)
    expect(
        page.get_by_role("button", name="Change role for Max Member", exact=True)
    ).to_be_disabled()
    page.get_by_role(
        "button", name="All workspace access for Max Member", exact=True
    ).click()
    own_drawer = page.get_by_role("dialog", name="Max Member")
    own_sibling = own_drawer.get_by_role("group", name="Access to sibling", exact=True)
    expect(own_sibling).to_be_visible()
    expect(own_sibling.get_by_role("button", name="None", exact=True)).to_be_disabled()
    assert not errors, errors
    context.close()

    # Organizations page through the API: 26 more memberships make two pages of 25.
    member = state["users"]["member"]["id"]
    owner = state["users"]["owner"]["id"]
    sql(
        state,
        "WITH made AS (INSERT INTO organizations (name, created_by) "
        f"SELECT 'paged-' || lpad(g::text, 2, '0'), '{owner}' FROM generate_series(1, 26) g RETURNING id) "
        "INSERT INTO user_scopes (user_id, scope, entity_type, entity_id) "
        f"SELECT '{member}', 'read', 'organization', id FROM made;",
    )
    context, page, errors = open_page(browser, "member", state=state)
    with expect_rpc(
        page, "ListUserOrgs", lambda body: body.get("pageSize") == 25
    ) as first_page:
        page.goto(state["ui_url"] + "/organizations?size=25")
    assert not first_page.value.request.post_data_json.get("includeTotalCount")
    organizations = page.get_by_role("table", name="Organizations", exact=True)
    rows = organizations.locator("tbody tr")
    expect(rows).to_have_count(25)
    expect(page.get_by_text("1–25 of 27", exact=True)).to_be_visible()
    expect(page.get_by_text("Page 1", exact=True)).to_be_visible()
    with expect_rpc(
        page, "ListUserOrgs", lambda body: bool(body.get("pageToken"))
    ) as later:
        page.get_by_role("button", name="Next page", exact=True).click()
    assert not later.value.request.post_data_json.get("includeTotalCount")
    expect(rows).to_have_count(2)
    expect(page.get_by_text("26–27 of 27", exact=True)).to_be_visible()
    expect(page.get_by_text("Page 2", exact=True)).to_be_visible()
    expect(page.get_by_role("button", name="Next page", exact=True)).to_be_disabled()
    expect(page).to_have_url(re.compile(r"[?&]pages="))
    page.get_by_role("button", name="Previous page", exact=True).click()
    expect(rows).to_have_count(25)
    expect(page.get_by_text("Page 1", exact=True)).to_be_visible()
    assert not errors, errors
    context.close()

    context, page, errors = open_page(browser, state=state)
    page.goto(path + "?invite=1")
    email = "invite@acme.test"
    page.get_by_role("textbox", name="Emails").fill(email)
    role = page.get_by_role("group", name="Role", exact=True)
    expect(role.get_by_role("button", name="Member", exact=True)).to_have_attribute(
        "aria-pressed", "true"
    )
    role.get_by_role("button", name="Admin", exact=True).click()
    page.get_by_role("button", name="Send invite", exact=True).click()
    expect(page.get_by_role("button", name="Copy link", exact=True)).to_be_visible()
    page.get_by_role("button", name="Copy link", exact=True).click()
    invitation = call(state, "loco.org.v1.OrgService/ListInvitations", {"orgId": org})[
        "invitations"
    ][0]
    assert copied_text(page) == invitation["link"]
    page.get_by_role("button", name="Done", exact=True).click()
    assert invitation["role"] == "ORG_ROLE_ADMIN", invitation
    row = page.get_by_role("row").filter(has_text=email)
    expect(row.get_by_text("Invited", exact=True)).to_be_visible()
    expect(row.get_by_role("cell", name="Admin", exact=True)).to_be_visible()
    sql(
        state,
        f"UPDATE invitations SET expires_at = NOW() - INTERVAL '1 hour' WHERE id = {evidence.sql_literal(invitation['id'])};",
    )
    page.reload()
    expect(row.get_by_text("Expired", exact=True)).to_be_visible()
    row.get_by_role("button", name=f"Actions for invite to {email}", exact=True).click()
    choose(page.get_by_role("menuitem", name="Send a new invite", exact=True))
    expect(page.get_by_text(f"Sent invite to {email}", exact=True)).to_be_visible()
    expect(row.get_by_text("Invited", exact=True)).to_be_visible()
    row.get_by_role("button", name=f"Actions for invite to {email}", exact=True).click()
    choose(page.get_by_role("menuitem", name="Copy invite link", exact=True))
    assert copied_text(page) == invitation["link"]
    assert not errors, errors
    context.close()
    browser.close()
print("Organization roles, real grants, filtering and membership paging passed")
