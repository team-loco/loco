import argparse
import json
import re
import urllib.request
from pathlib import Path

import evidence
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

parser = argparse.ArgumentParser(description="Check the new token drawer")
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
args = parser.parse_args()
state = load_state(args, "token-access", "tests/ui/fixtures/audit/scenario.json")
org = state["orgs"]["acme"]["id"]
shared = state["workspaces"]["acme/shared"]
sibling = state["workspaces"]["acme/sibling"]
private = state["workspaces"]["acme/private"]
if "tokens_resources" not in state:
    service = {
        "routing": {"port": 8080},
        "regions": {"us-ca-1": {"enabled": True, "cpu": "100m", "memory": "128Mi"}},
    }
    state["tokens_resources"] = evidence.seed_resources(
        state,
        [
            {"workspace": "acme/shared", "name": "storefront-web", "service": service},
            {"workspace": "acme/sibling", "name": "inventory-api", "service": service},
            {"workspace": "acme/private", "name": "ledger", "service": service},
        ],
    )
    evidence.write_json(Path(args.state), state)
call(
    state,
    "loco.token.v1.TokenService/CreateToken",
    {
        "name": "ci-source",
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

with session(repo / "tests/ui/out/tokens") as browser:
    # An expired token is listed but leaves room under a limit of one.
    sql(
        state,
        f"INSERT INTO org_limit_overrides (org_id, tokens_per_entity, reason) VALUES ('{org}', 1, 'test');"
        " UPDATE api_tokens SET expires_at = NOW() - INTERVAL '1 day' WHERE name = 'ci-source';",
    )
    context, page, errors = open_page(browser, state=state)
    page.goto(state["ui_url"] + "/tokens?owner=org")
    expect(page.get_by_text("expired 1d ago")).to_be_visible()
    expect(page.get_by_role("button", name="New token", exact=True)).to_be_enabled()
    assert not errors, errors
    context.close()
    sql(
        state,
        f"DELETE FROM org_limit_overrides WHERE org_id = '{org}';"
        " UPDATE api_tokens SET expires_at = NOW() + INTERVAL '1 hour' WHERE name = 'ci-source';",
    )

    context, page, errors = open_page(browser, narrow=True, state=state)
    page.goto(state["ui_url"] + "/tokens?owner=org")
    page.get_by_role("button", name="Actions for ci-source").click()
    page.get_by_role("menuitem", name="Duplicate").click()
    drawer = page.get_by_role("dialog", name="New token")
    name = drawer.get_by_label("Name", exact=True)
    expect(name).to_have_value("ci-source-copy")

    name.fill("QA Token <script>")
    drawer.get_by_role("button", name="Create token", exact=True).click()
    created = page.get_by_role("dialog", name="Token created")
    expect(created.get_by_text("qa-token--script-", exact=True)).to_be_visible()
    value = created.locator("[data-secret-value]")
    created.get_by_role("button", name="Show token", exact=True).click()
    token = value.inner_text()
    assert token.startswith("loco_"), token
    evidence.rpc(state["api_url"], token, "loco.token.v1.TokenService/GetScopes", {})
    page.keyboard.press("Escape")
    assert not errors, errors
    context.close()

    # The picker lists one page of workspaces and one page of the organization's resources, both searched on the server.
    context, page, errors = open_page(
        browser,
        state=state,
        storage={"loco:active-org:v1": org, "loco:active-workspace:v1": shared},
    )
    listed = []
    page.on(
        "request",
        lambda request: (
            listed.append(request.post_data_json["workspaceId"])
            if request.url.endswith("/ListWorkspaceResources")
            else None
        ),
    )
    page.goto(state["ui_url"] + "/tokens?owner=org")
    with expect_rpc(
        page,
        "loco.resource.v1.ResourceService/ListOrgResources",
        lambda body: body.get("orgId") == org and body.get("pageSize") == 40,
    ):
        page.get_by_role("button", name="New token", exact=True).first.click()
    drawer = page.get_by_role("dialog", name="New token")
    search = drawer.locator('input[aria-label="Add a workspace or resource"]')
    search.focus()
    options = page.get_by_role("listbox")
    expect(
        options.get_by_role("option", name=re.compile(r"^storefront-web"))
    ).to_be_visible()
    expect(options.get_by_role("option", name=re.compile(r"^private"))).to_be_visible()
    expect(
        options.get_by_role("option", name=re.compile(r"^inventory-api"))
    ).to_contain_text("sibling")
    assert sibling not in listed and private not in listed, listed

    # A search without a slash finds resources in workspaces other than the active one.
    with expect_rpc(
        page,
        "loco.resource.v1.ResourceService/ListOrgResources",
        lambda body: body.get("query") == "ledg",
    ):
        search.fill("ledg")
    expect(options.get_by_role("option", name=re.compile(r"^ledger"))).to_contain_text(
        "private"
    )

    with (
        expect_rpc(
            page,
            "loco.workspace.v1.WorkspaceService/ListOrgWorkspaces",
            lambda body: body.get("query") == "sib" and body.get("pageSize") == 40,
        ),
        expect_rpc(
            page,
            "loco.resource.v1.ResourceService/ListOrgResources",
            lambda body: body.get("query") == "sib",
        ),
    ):
        search.fill("sib")
    workspace = options.get_by_role("option", name=re.compile(r"^sibling"))
    expect(workspace.get_by_text("Workspace: 1 resource", exact=True)).to_be_visible()
    expect(options.get_by_role("option", name=re.compile(r"^private"))).to_have_count(0)
    with expect_rpc(
        page,
        "loco.resource.v1.ResourceService/ListWorkspaceResources",
        lambda body: body.get("workspaceId") == sibling and "query" not in body,
    ):
        workspace.get_by_role("button", name="Show resources in sibling").click()
    expect(search).to_have_value("sibling/")
    expect(drawer.get_by_role("group", name="Level for sibling")).to_have_count(0)
    options.get_by_role("option", name=re.compile(r"^inventory-api")).click()
    expect(drawer.get_by_role("group", name="Level for inventory-api")).to_be_visible()

    search.focus()
    with expect_rpc(
        page,
        "loco.resource.v1.ResourceService/ListWorkspaceResources",
        lambda body: body.get("workspaceId") == shared and body.get("query") == "front",
    ):
        search.fill("shared/front")
    expect(
        options.get_by_role("option", name=re.compile(r"^storefront-web"))
    ).to_be_visible()
    assert private not in listed, listed

    assert not errors, errors
    context.close()

    inventory = state["tokens_resources"]["acme/sibling/inventory-api"]
    # A member is not offered a workspace it has no access to, and expanding a workspace it reaches only
    # through a resource grant lists that resource.
    member = state["users"]["member"]["id"]
    sql(
        state,
        "INSERT INTO user_scopes(user_id,scope,entity_type,entity_id) "
        f"VALUES ('{member}','read','resource','{inventory}');",
    )
    context, page, errors = open_page(browser, "member", state=state)
    page.goto(state["ui_url"] + "/tokens?owner=user")
    page.get_by_role("button", name="New token", exact=True).first.click()
    drawer = page.get_by_role("dialog", name="New token")
    search = drawer.locator('input[aria-label="Add a workspace or resource"]')
    search.focus()
    options = page.get_by_role("listbox")
    expect(options.get_by_role("option", name=re.compile(r"^shared"))).to_be_visible()
    expect(options.get_by_role("option", name=re.compile(r"^private"))).to_have_count(0)
    workspace = options.get_by_role("option", name=re.compile(r"^sibling"))
    expect(workspace).to_contain_text("No access")
    workspace.get_by_role("button", name="Show resources in sibling").click()
    expect(search).to_have_value("sibling/")
    resource = options.get_by_role("option", name=re.compile(r"^inventory-api"))
    expect(resource).not_to_contain_text("No access")
    resource.click()
    expect(drawer.get_by_role("group", name="Level for inventory-api")).to_be_visible()
    assert not errors, errors
    context.close()

    beta = call(state, "loco.org.v1.OrgService/CreateOrg", {"name": "beta"})["orgId"]
    outside = call(
        state,
        "loco.workspace.v1.WorkspaceService/CreateWorkspace",
        {"orgId": beta, "name": "outside"},
    )["workspaceId"]
    call(
        state,
        "loco.token.v1.TokenService/CreateToken",
        {
            "name": "laptop",
            "entityType": "ENTITY_TYPE_USER",
            "entityId": state["users"]["owner"]["id"],
            "expiresInSec": "3600",
            "scopes": [
                {
                    "entityType": "ENTITY_TYPE_WORKSPACE",
                    "entityId": outside,
                    "scope": "SCOPE_READ",
                }
            ],
        },
    )
    context, page, errors = open_page(
        browser, state=state, storage={"loco:active-org:v1": org}
    )
    page.goto(state["ui_url"] + "/tokens")
    owners = page.get_by_role("group", name="Owner")
    personal = owners.get_by_role("button", name=re.compile(r"^Personal"))
    personal.click()
    expect(page).to_have_url(re.compile(r"[?&]owner=user(&|$)"))
    page.reload()
    expect(personal).to_have_attribute("aria-pressed", "true")
    row = page.get_by_role("row").filter(has_text="laptop")
    expect(row.get_by_text("outside workspace", exact=True)).to_be_visible()
    assert not errors, errors
    context.close()


AGENT = "loco/v1.2.3 (darwin arm64; build-box)"
ADDRESS = "127.0.0.1"


def start_device_login():
    request = urllib.request.Request(
        state["api_url"] + "/loco.auth.v1.AuthService/StartDeviceLogin",
        data=b"{}",
        headers={
            "Content-Type": "application/json",
            "User-Agent": AGENT,
        },
        method="POST",
    )
    with urllib.request.urlopen(request, timeout=30) as response:
        return json.loads(response.read())["userCode"]


with session(repo / "tests/ui/out/cli-device") as browser:
    context, page, errors = open_page(browser, state=state)
    code = start_device_login()
    page.goto(state["ui_url"] + "/cli/device?code=" + code)
    device = page.locator('dl[aria-label="Requesting device"]')
    expect(device).to_contain_text("Loco CLI on build-box")
    expect(device).to_contain_text("macOS arm64, v1.2.3")
    expect(device).to_contain_text(ADDRESS)

    page.goto(state["ui_url"] + "/cli/device")
    page.get_by_label("Device code").fill(start_device_login())
    expect(page.locator('dl[aria-label="Requesting device"]')).to_contain_text(ADDRESS)
    assert not errors, errors
    context.close()

    code = start_device_login()
    context, page, errors = open_page(browser, user=None, state=state)
    page.goto(state["ui_url"] + "/cli/device?code=" + code)
    expect(page.get_by_text("Check that this matches your terminal")).to_be_visible()
    expect(page.locator("output")).to_have_text(code)
    expect(page.get_by_role("button", name="Continue", exact=True)).to_be_visible()
    expect(page).to_have_url(state["ui_url"] + "/cli/device?code=" + code)
    assert not errors, errors
    context.close()
print(
    "Token creation, server access search, owner listing and device sign-in checks passed"
)
