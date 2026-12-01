import argparse
import re

from harness import (
    call,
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
    description="Check account deletion impact and confirmation in the production UI"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
args = parser.parse_args()
state = load_state(args, "account", "tests/ui/fixtures/account-deletion/scenario.json")


def role(caller, org_id, user, value):
    call(
        state,
        "loco.org.v1.OrgService/SetOrgMemberRole",
        {"orgId": org_id, "userId": state["users"][user]["id"], "role": value},
        user=caller,
    )


def token(name, workspace):
    return call(
        state,
        "loco.token.v1.TokenService/CreateToken",
        {
            "name": name,
            "entityType": "ENTITY_TYPE_WORKSPACE",
            "entityId": workspace,
            "expiresInSec": "3600",
            "scopes": [
                {
                    "entityType": "ENTITY_TYPE_WORKSPACE",
                    "entityId": workspace,
                    "scope": "SCOPE_READ",
                }
            ],
        },
        user="departing",
    )["token"]


acme = state["orgs"]["acme"]["id"]
private = state["orgs"]["private-owner"]["id"]
shared = state["workspaces"]["acme/shared"]
private_workspace = state["workspaces"]["private-owner/private-workspace"]
role("owner", acme, "departing", "ORG_ROLE_ADMIN")
role("other", private, "departing", "ORG_ROLE_ADMIN")
for index in range(12):
    surviving = token(f"automation-{index:02d}", shared)
token("private-credential", private_workspace)
call(
    state,
    "loco.org.v1.OrgService/RemoveOrgMember",
    {"orgId": private, "userId": state["users"]["departing"]["id"]},
    user="other",
)

with session(repo / "tests/ui/out/account-deletion") as browser:
    context, page, errors = open_page(browser, "departing", state=state)
    page.goto(state["ui_url"] + "/profile")
    delete = page.get_by_role("button", name="Delete account", exact=True)
    expect(
        page.get_by_text(
            "You also issued tokens for owners you can no longer access. Their administrators can review and revoke them.",
            exact=True,
        )
    ).to_be_visible()
    expect(page.get_by_text("private-credential", exact=True)).to_have_count(0)
    expect(page.get_by_text("private-owner", exact=True)).to_have_count(0)
    tokens = page.get_by_role("list", name="Surviving automation tokens", exact=True)
    expect(tokens.get_by_role("listitem")).to_have_count(10)
    page.get_by_role("button", name="Next page", exact=True).click()
    expect(tokens.get_by_role("listitem")).to_have_count(2)
    page.get_by_role("button", name="Previous page", exact=True).click()
    expect(tokens.get_by_role("listitem")).to_have_count(10)
    row = tokens.get_by_role("listitem").filter(
        has=page.get_by_text("automation-10", exact=True)
    )
    row.get_by_role("button", name="Revoke", exact=True).click()
    revoke = page.get_by_role("alertdialog", name="Revoke automation-10?", exact=True)
    revoke.get_by_role("button", name="Revoke", exact=True).click()
    expect(revoke).to_be_hidden()
    expect(tokens.get_by_text("automation-10", exact=True)).to_have_count(0)

    # A valid preview can become stale; the final backend decision remains authoritative.
    delete.click()
    dialog = page.get_by_role("alertdialog", name="Delete your account", exact=True)
    expect(
        dialog.get_by_text(re.compile("tokens you issued keep working"))
    ).to_be_visible()
    confirm = dialog.get_by_role("button", name="Delete account", exact=True)
    dialog.get_by_role("textbox").fill(state["users"]["departing"]["email"])
    role("owner", acme, "owner", "ORG_ROLE_MEMBER")
    confirm.click()
    expect(dialog).to_be_hidden()
    expect(
        page.get_by_text(
            re.compile('Organization "acme" must keep at least one active admin')
        )
    ).to_be_visible()
    blockers = "These organizations need another active administrator"
    expect(page.get_by_text(blockers, exact=True)).to_have_count(0)
    expect(delete).to_be_enabled()
    delete.click()
    expect(dialog.get_by_text(blockers, exact=True)).to_be_visible()
    expect(dialog.get_by_role("link", name="acme", exact=True)).to_have_attribute(
        "href", f"/org/{acme}/team"
    )
    dialog.get_by_role("textbox").fill(state["users"]["departing"]["email"])
    dialog.get_by_role("button", name="Cancel", exact=True).click()
    role("departing", acme, "owner", "ORG_ROLE_ADMIN")
    page.get_by_role("button", name="Check again", exact=True).click()
    expect(delete).to_be_enabled()
    delete.click()
    expect(dialog.get_by_text(blockers, exact=True)).to_have_count(0)
    dialog.get_by_role("button", name="Cancel", exact=True).click()
    delete.click()
    dialog.get_by_role("textbox").fill(state["users"]["departing"]["email"])
    # The server ends the session while the deletion response is still on its way back.
    held = []
    sign_in_starts = []

    def delete_user(route):
        held.append((route, route.fetch()))

    context.route("**/loco.user.v1.UserService/DeleteUser", delete_user)
    page.on(
        "request",
        lambda request: (
            request.url.endswith("/StartWebLogin")
            and sign_in_starts.append(request.url)
        ),
    )
    confirm.click()
    for _ in range(100):
        if held:
            break
        page.wait_for_timeout(50)
    assert held, "DeleteUser was not sent"
    page.evaluate(
        "document.dispatchEvent(new Event('visibilitychange', {bubbles: true}))"
    )
    expect(page).to_have_url(re.compile(r"/login"))
    expect(page.get_by_role("button", name="Continue", exact=True)).to_be_visible()
    route, response = held[0]
    with expect_rpc(
        page, "loco.auth.v1.AuthService/SignOut", lambda body: True
    ) as signed_out:
        route.fulfill(response=response)
    assert signed_out.value.ok, signed_out.value.status
    expect(page).to_have_url(re.compile(r"/login$"))
    expect(page.get_by_role("button", name="Continue", exact=True)).to_be_visible()
    assert sign_in_starts == [], sign_in_starts
    expect(page).not_to_have_url(re.compile(r"/dex/"))
    assert not any(
        cookie["name"] == evidence.SESSION_COOKIE for cookie in context.cookies()
    )
    assert errors == [], errors
    context.close()

    # After a rejected deletion, an ordinary session expiry starts sign-in on its own.
    context, page, errors = open_page(browser, "other", state=state)
    context.route(
        "**/loco.user.v1.UserService/GetAccountDeletionImpact",
        lambda route: route.fulfill(json={}),
    )
    page.goto(state["ui_url"] + "/profile")
    delete = page.get_by_role("button", name="Delete account", exact=True)
    expect(delete).to_be_enabled()
    context.route(
        "**/loco.user.v1.UserService/DeleteUser",
        lambda route: route.fulfill(
            status=412,
            json={"code": "failed_precondition", "message": "Deletion refused"},
        ),
    )
    delete.click()
    dialog = page.get_by_role("alertdialog", name="Delete your account", exact=True)
    dialog.get_by_role("textbox").fill("other@acme.test")
    dialog.get_by_role("button", name="Delete account", exact=True).click()
    expect(page.get_by_text("Deletion refused")).to_be_visible()
    rejected = {"code": "unauthenticated", "message": "session expired"}
    for method in (
        "loco.user.v1.UserService/GetAccountDeletionImpact",
        "loco.token.v1.TokenService/GetScopes",
        "loco.auth.v1.AuthService/RefreshWebSession",
        "loco.user.v1.UserService/WhoAmI",
    ):
        context.route(
            f"**/{method}", lambda route: route.fulfill(status=401, json=rejected)
        )
    page.evaluate(
        "document.dispatchEvent(new Event('visibilitychange', {bubbles: true}))"
    )
    expect(page).to_have_url(re.compile(r"/dex/"))
    context.close()

# The UI promised that automation and shared workspaces survive the human account.
evidence.rpc(
    state["api_url"],
    surviving,
    "loco.workspace.v1.WorkspaceService/GetWorkspace",
    {"workspaceId": shared},
)
call(state, "loco.workspace.v1.WorkspaceService/GetWorkspace", {"workspaceId": shared})
print(
    "Account deletion: filtered review, pagination, revoke, stale preview, typed confirmation and surviving automation passed"
)


USER_SERVICE = "loco.user.v1.UserService/"


def seed_sessions(state):
    owner = state["users"]["owner"]
    cli = evidence.session_token()
    psql = evidence.sql_literal
    sql(
        state,
        f"""UPDATE session_tokens
            SET user_agent = 'Mozilla/5.0 (Macintosh; Intel Mac OS X) Chrome/135.0.0.0'
            WHERE access_token_hash = {psql(evidence.token_hash(owner["token"]))};
        INSERT INTO session_tokens (
            access_token_hash, refresh_token_hash, user_id,
            access_expires_at, refresh_expires_at, kind, created_at, last_used_at, user_agent, ip_address
        ) VALUES (
            {psql(evidence.token_hash(cli))}, {psql(evidence.token_hash("refresh-" + cli))},
            {psql(owner["id"])}, NOW() + INTERVAL '1 hour', NOW() + INTERVAL '1 day',
            'cli', NOW() - INTERVAL '1 day', NOW() - INTERVAL '1 hour',
            'loco/v1.2.3 (darwin arm64; build-box)', '203.0.113.9'
        );""",
    )
    return cli


def verify(state):
    cli = seed_sessions(state)
    owner = state["users"]["owner"]
    list_result = call(state, USER_SERVICE + "ListSessions", {})
    cli_id = next(
        row["id"]
        for row in list_result["sessions"]
        if row["kind"] == "SESSION_KIND_CLI"
    )

    with session(repo / "tests/ui/out/active-sessions") as browser:
        context, page, errors = open_page(browser, state=state, narrow=True)
        page.goto(state["ui_url"] + "/profile")
        sessions = page.get_by_role("list", name="Active sessions", exact=True)
        current = sessions.get_by_role("listitem").first
        cli_row = sessions.get_by_role("listitem").filter(
            has_text="Loco CLI on build-box"
        )
        expect(cli_row).to_be_visible()
        # Wait for a fresh persisted cache snapshot after the session list has arrived.
        persisted_after = page.evaluate("Date.now()")
        with expect_rpc(page, USER_SERVICE + "ListSessions", lambda body: True):
            page.evaluate(
                "document.dispatchEvent(new Event('visibilitychange', {bubbles: true}))"
            )
        page.wait_for_function(
            "after => JSON.parse(localStorage.getItem('loco:query-cache:v1') || '{}').timestamp >= after",
            arg=persisted_after,
        )
        assert not page.evaluate(
            """id => JSON.stringify(Object.values(localStorage)).includes(id)""", cli_id
        )

        sign_out = sessions.get_by_role(
            "button", name="Sign out Loco CLI on build-box session"
        )
        sign_out.click()
        confirmation = cli_row.get_by_role("group", name="Confirm sign out")
        expect(confirmation).to_contain_text("Sign out this session?")
        expect(page.get_by_role("alertdialog")).to_have_count(0)
        confirmation.get_by_role("button", name="Cancel", exact=True).click()
        expect(sign_out).to_be_visible()
        assert (
            evidence.rpc(state["api_url"], cli, USER_SERVICE + "WhoAmI", {})["user"][
                "id"
            ]
            == owner["id"]
        )

        sign_out.click()
        confirmation.get_by_role("button", name="Sign out", exact=True).click()
        expect(cli_row).to_have_count(0)
        toast = page.locator("[data-sonner-toast]")
        expect(
            toast.filter(has_text="Signed out Loco CLI on build-box")
        ).to_be_visible()

        expect(current.get_by_text("This browser", exact=True)).to_be_visible()
        expect(page.get_by_role("button", name="Log out", exact=True)).to_have_count(1)
        expect(
            current.get_by_role("button", name="Log out", exact=True)
        ).to_be_visible()
        logout = page.get_by_role("alertdialog", name="Log out?", exact=True)
        current.get_by_role("button", name="Log out", exact=True).click()
        expect(logout).to_be_visible()
        logout.get_by_role("button", name="Log out", exact=True).click()
        expect(page.get_by_role("button", name="Log out", exact=True)).to_have_count(0)
        try:
            evidence.rpc(state["api_url"], cli, USER_SERVICE + "WhoAmI", {})
        except evidence.RPCError as error:
            assert error.code == "unauthenticated", error
        else:
            raise AssertionError("The signed-out CLI session still authenticates")
        assert not errors, errors
        context.close()


verify(state)
print("Active sessions: real credential cancellation, revocation and logout passed")
