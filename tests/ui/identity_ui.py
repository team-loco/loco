import argparse
import json
import re
import uuid
from functools import partial
from pathlib import Path

from harness import (
    call,
    evidence,
    expect_rpc,
    load_state,
    open_page as new_page,
    repo,
    session,
    sql,
)
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Test the not-found page for signed-in and signed-out visitors against an isolated API"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/identity"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
state = load_state(
    args, "identity", "tests/ui/fixtures/deployment-history/scenario.json"
)
ui = state["ui_url"]
shared = state["workspaces"]["acme/shared"]
sibling = state["workspaces"]["acme/sibling"]
org = state["orgs"]["acme"]["id"]
base = f"{ui}/org/{org}/wks/{shared}"
WORKSPACE_URL = re.compile(re.escape(base) + r"(\?env=[\w-]+)?$")
issuer = f"{ui}/dex"
TITLE = "Page not found"


open_page = partial(new_page, state=state)


def expect_not_found(page, path):
    expect(page.get_by_role("heading", name=TITLE, exact=True)).to_be_visible()
    expect(page.get_by_role("link", name="Loco dashboard")).to_be_visible()
    chip = page.get_by_text(re.compile("^" + re.escape(path) + r"(\?env=[\w-]+)?$"))
    expect(chip).to_be_visible()
    for name in ("Resources", "Logs", "Settings"):
        expect(page.get_by_role("link", name=name, exact=True)).to_have_count(0)
    expect(page.get_by_role("button", name="Search and run commands")).to_have_count(0)
    expect(
        page.get_by_role("button", name=re.compile("^Command palette"))
    ).to_have_count(0)
    dashboard = page.get_by_role("link", name="Go to dashboard", exact=True)
    expect(dashboard).to_be_visible()


def stub_sign_in(context, user):
    def start(route):
        redirect_to = route.request.post_data_json["redirectTo"]
        pending["redirect_to"] = redirect_to
        route.fulfill(json={"authorizationUrl": f"{issuer}/auth"})

    def complete(route):
        evidence.authenticate(context, state, state["users"][user]["token"])
        route.fulfill(json={"redirectTo": pending["redirect_to"]})

    pending = {}
    context.route("**/StartWebLogin", start)
    context.route(
        f"{issuer}/auth",
        lambda route: route.fulfill(
            status=302, headers={"Location": f"{ui}/auth/callback?code=test&state=test"}
        ),
    )
    context.route("**/CompleteWebLogin", complete)


WHOAMI = "**/loco.user.v1.UserService/WhoAmI"
# Sets window.__interrupted once the sidebar has rendered and then leaves the page, even for a moment.
WATCH_JS = """
window.__interrupted = false;
let seen = false;
new MutationObserver(() => {
  const up = document.querySelector('a[aria-label="Loco dashboard"]') !== null;
  if (up) seen = true;
  else if (seen) window.__interrupted = true;
}).observe(document, { childList: true, subtree: true });
"""
FAILURES = {
    401: '{"code":"unauthenticated","message":"expired"}',
}


def fail_once(context, status):
    context.route(
        WHOAMI,
        lambda route: route.fulfill(
            status=status, content_type="application/json", body=FAILURES[status]
        ),
        times=1,
    )


def refocus(page, status):
    with expect_rpc(page, "loco.user.v1.UserService/WhoAmI", lambda body: True) as info:
        page.evaluate(
            "document.dispatchEvent(new Event('visibilitychange', { bubbles: true }))"
        )
    assert info.value.status == status


with session(out) as browser:
    for status in (401,):
        context, page, errors = open_page(browser, state=state)
        context.add_init_script(WATCH_JS)
        page.goto(state["ui_url"] + "/dashboard")
        expect(page.get_by_role("heading", level=1)).to_have_text("Dashboard")
        fail_once(context, status)
        refocus(page, status)
        refocus(page, 200)
        assert not page.evaluate("window.__interrupted"), status
        expect(page.get_by_role("heading", level=1)).to_have_text("Dashboard")
        assert not errors, errors
        context.close()

    cases = []
    context, page, errors = open_page(browser, "owner")
    page.goto(ui + "/no/such/page?x=1")
    expect_not_found(page, "/no/such/page?x=1")
    page.get_by_role("link", name="Go to dashboard", exact=True).click()
    expect(page).to_have_url(re.compile(rf"/org/{org}/wks/[0-9a-f-]+(\?env=[\w-]+)?$"))
    expect(page.get_by_role("heading", name=TITLE, exact=True)).to_have_count(0)

    page.goto(base + "/no-such-tab")
    expect_not_found(page, f"/org/{org}/wks/{shared}/no-such-tab")
    page.get_by_role("link", name="Go to dashboard", exact=True).click()
    expect(page).to_have_url(WORKSPACE_URL)
    expect(page.get_by_role("link", name="Resources", exact=True)).to_be_visible()

    missing = str(uuid.uuid4())
    page.goto(base + f"/resource/{missing}")
    expect_not_found(page, f"/org/{org}/wks/{shared}/resource/{missing}")
    page.goto(ui + "/404.html")
    expect(page.get_by_role("heading", name=TITLE, exact=True)).to_be_visible()
    expect(page.get_by_role("link", name="Loco dashboard")).to_be_visible()
    expect(
        page.get_by_role("button", name=re.compile("^Command palette"))
    ).to_have_count(0)

    unknown = f"/org/{uuid.uuid4()}/wks/{uuid.uuid4()}"
    page.goto(ui + unknown)
    expect_not_found(page, unknown)
    assert not errors, errors
    cases.append("owner")
    context.close()

    other_org_name = f"globex-{uuid.uuid4().hex}"
    other_org = call(state, evidence.RPC_CREATE_ORG, {"name": other_org_name})["orgId"]
    context, page, errors = open_page(browser, "owner")
    for path in (
        f"/org/{other_org}/wks/{shared}",
        f"/org/{org}/wks/{shared}/resource/not-a-uuid",
        f"/org/{uuid.uuid4()}/team",
        f"/org/{org}/wks/{uuid.UUID(int=0)}",
        f"/org/{org}/wks/not-a-uuid",
    ):
        page.goto(ui + path)
        expect_not_found(page, path)
    # A remembered workspace equal to the URL's shares its lookup; the failed lookup runs once.
    missing = f"/org/{org}/wks/{uuid.UUID(int=0)}"
    page.evaluate(
        f"localStorage.setItem('loco:active-workspace:v1', '{uuid.UUID(int=0)}')"
    )
    lookups = []
    page.on(
        "request",
        lambda request: (
            lookups.append(request.url)
            if request.url.endswith("/GetWorkspace")
            else None
        ),
    )
    page.goto(ui + missing)
    expect_not_found(page, missing)
    page.wait_for_timeout(1000)
    assert len(lookups) <= 2, len(lookups)
    page.goto(ui + "/team")
    expect(page).to_have_url(re.compile(r"/org/[0-9a-f-]+/team$"))
    page.goto(ui + f"/org/{org}/team")
    expect(page.get_by_role("button", name="Search and run commands")).to_be_visible()
    expect(page.get_by_role("heading", name=TITLE, exact=True)).to_have_count(0)

    # The owner is the new org's only member and it has no invitations.
    page.goto(ui + f"/org/{other_org}/team")
    owner_row = page.get_by_role("row").filter(
        has_text=state["users"]["owner"]["email"]
    )
    expect(owner_row).to_be_visible()
    for view in ("All", "Members"):
        expect(
            page.get_by_role("button", name=re.compile(rf"^{view}\s*1$"))
        ).to_be_visible()
    expect(page.get_by_role("row")).to_have_count(2)
    prompt = page.get_by_role("region", name="It’s just you so far")
    expect(prompt).to_be_visible()
    expect(prompt.get_by_role("button")).to_have_count(1)
    expect(prompt.get_by_role("button", name="Invite", exact=True)).to_be_visible()
    expect(prompt.get_by_role("link", name="Docs")).to_be_visible()
    page.get_by_role("button", name=re.compile(r"^Invitations")).click()
    expect(page.get_by_text("No invitations", exact=True)).to_be_visible()
    page.goto(ui + "/organizations")
    page.get_by_role("button", name="New organization", exact=True).click()
    new_org_name = f"initech-{uuid.uuid4().hex}"
    page.get_by_role("dialog", name="New organization").get_by_role(
        "textbox", name="Name"
    ).fill(new_org_name)
    with expect_rpc(
        page, "CreateOrg", lambda body: body.get("name") == new_org_name
    ) as creation:
        page.get_by_role("button", name="Create", exact=True).click()
    created_org = creation.value.json()["orgId"]
    expect(page).to_have_url(
        re.compile(rf"/org/{created_org}/wks/[0-9a-f-]+(\?env=[\w-]+)?$")
    )
    page.goto(ui + f"/org/{created_org}/team")
    expect(page.get_by_role("region", name="It’s just you so far")).to_be_visible()
    expect(page.get_by_role("heading", name=TITLE, exact=True)).to_have_count(0)
    assert not errors, errors
    cases.append("owner-other-org")
    context.close()
    context, page, errors = open_page(browser, "member")
    foreign = f"/org/{uuid.uuid4()}/wks/{sibling}"
    page.goto(ui + foreign)
    expect_not_found(page, foreign)
    page.get_by_role("link", name="Go to dashboard", exact=True).click()
    expect(page).to_have_url(WORKSPACE_URL)
    expect(page.get_by_role("heading", name=TITLE, exact=True)).to_have_count(0)
    page.goto(base + f"/resource/{uuid.uuid4()}")
    expect(page.get_by_role("heading", name=TITLE, exact=True)).to_be_visible()
    page.goto(base)
    expect(page).to_have_url(WORKSPACE_URL)
    expect(page.get_by_role("heading", name=TITLE, exact=True)).to_have_count(0)
    account = page.locator('[data-slot="account-button"]')
    expect(account).to_have_text(re.compile(r"Max Member$"))
    expect(account).not_to_contain_text(state["users"]["member"]["email"])
    account.click()
    page.get_by_role("menuitem", name="Sign out", exact=True).click()
    expect(page).to_have_url(ui + "/login")
    assert not errors, errors
    cases.append("member")
    context.close()

    # A system admin's scopes cover every organization, so the client's route check passes
    # for any ID and only the API's answer shows the organization is absent.
    sql(
        state,
        "INSERT INTO user_scopes (user_id, scope, entity_type, entity_id) VALUES "
        f"('{state['users']['resource_reader']['id']}', 'admin', 'system', "
        f"'{uuid.UUID(int=0)}');",
    )
    context, page, errors = open_page(browser, "resource_reader")
    # While the lookup of an organization outside the caller's list is in flight, the shell shows the loading rows.
    slow = context.new_page()
    pattern = "**/loco.org.v1.OrgService/GetOrg"

    def hold(route):
        pass

    slow.route(pattern, hold)
    slow.goto(ui + f"/org/{uuid.UUID(int=0)}/team", wait_until="commit")
    expect(slow.locator('[data-slot="page-loader"]')).to_be_visible()
    slow.unroute(pattern, hold)
    expect_not_found(slow, f"/org/{uuid.UUID(int=0)}/team")
    slow.close()
    # The not-found page appears once and nothing replaces it.
    context.add_init_script(
        f"const title = {json.dumps(TITLE)};"
        """window.shellAfterNotFound = 0;
        window.notFoundDraws = 0;
        let shown = false;
        new MutationObserver(() => {
            const shell = document.querySelector('[data-slot="sidebar-content"]');
            if (shell && window.notFoundDraws > 0) window.shellAfterNotFound++;
            const now = document.body?.innerText.includes(title) ?? false;
            if (now && !shown) window.notFoundDraws++;
            shown = now;
        }).observe(document, { childList: true, subtree: true, characterData: true });"""
    )
    settle = (
        "new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))"
    )

    def requests_to(page, method):
        urls = []
        page.on(
            "request",
            lambda r: urls.append(r.url) if r.url.endswith("/" + method) else None,
        )
        return urls

    for path, lookup in (
        (f"/org/{uuid.UUID(int=0)}/team", "GetOrg"),
        (f"/org/{uuid.uuid4()}/wks/{uuid.uuid4()}", "GetOrg"),
        (f"/org/{org}/wks/{uuid.UUID(int=0)}", "GetWorkspace"),
    ):
        with expect_rpc(page, lookup, lambda body: True):
            page.goto(ui + path)
        expect_not_found(page, path)
        page.evaluate(settle)
        draws = "[window.shellAfterNotFound, window.notFoundDraws]"
        assert page.evaluate(draws) == [0, 1], (path, page.evaluate(draws))
        # Returning to the tab refetches what is stale, but not the lookup that said the address is absent.
        asked = requests_to(page, lookup)
        with expect_rpc(page, "ListUserOrgs", lambda body: True):
            page.evaluate(
                "document.dispatchEvent(new Event('visibilitychange', { bubbles: true }))"
            )
        page.evaluate(settle)
        expect_not_found(page, path)
        assert asked == [], (path, asked)
        assert page.evaluate(draws) == [0, 1], ("refocus", path)
    page.goto(ui + f"/org/{org}/team")
    expect(page.get_by_role("button", name="Search and run commands")).to_be_visible()
    expect(page.get_by_role("heading", name=TITLE, exact=True)).to_have_count(0)
    assert not errors, errors
    cases.append("system-admin")
    context.close()

    # A self-hosted install, the default, sends / to sign-in, which waits for a click.
    context, page, errors = open_page(browser, None)
    page.goto(ui + "/?login_hint=owner%40acme.test")
    expect(page).to_have_url(ui + "/login?login_hint=owner%40acme.test")
    expect(
        page.get_by_role("button", name="Continue as owner@acme.test", exact=True)
    ).to_be_visible()
    assert not errors, errors
    cases.append("self-hosted-root")

    page.goto(ui + "/auth/callback?error=access_denied")
    expect(page).to_have_url(ui + "/login")
    expect(
        page.get_by_role("heading", name="Sign in to loco", exact=True)
    ).to_be_visible()

    expect(page.get_by_role("link", name="loco home", exact=True)).to_have_attribute(
        "href", "/"
    )

    deep = f"/org/{org}/wks/{shared}/no-such-tab?env=production"
    stub_sign_in(context, "owner")
    page.goto(ui + deep)
    expect(page).to_have_url(ui + deep)
    expect_not_found(page, deep)
    assert not errors, errors
    cases.append("signed-out")
    context.close()
print(f"PASS: not-found cases {', '.join(cases)}")
