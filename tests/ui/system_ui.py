import argparse
import re
import time
from urllib.parse import parse_qs, urlsplit

from capacity_fixture import install_capacity
from harness import copied_text, expect_rpc, load_state, open_page, repo, session
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check the System area: who sees it, the cluster pages and their actions"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
args = parser.parse_args()
state = load_state(args, "system", "tests/ui/fixtures/system/scenario.json")
ui = state["ui_url"]

SCOPES = "**/loco.token.v1.TokenService/GetScopes"
USER_ORGS = "**/loco.org.v1.OrgService/ListUserOrgs"
SHELL_WATCH_JS = """
window.__systemChrome = false;
new MutationObserver(() => {
  if (document.querySelector('[data-slot="system-tag"], a[href="/system/clusters"]') !== null) window.__systemChrome = true;
}).observe(document, { childList: true, subtree: true });
"""


def system_page(*args, **kwargs):
    context, page, errors = open_page(*args, **kwargs)
    install_capacity(context, state)
    return context, page, errors


def hold(context, pattern):
    """Keeps the requests that match `pattern` pending until the test releases them."""
    held = []
    context.route(pattern, lambda route: held.append(route))
    return held


def fleet_calls(requests):
    return [url for url in requests if "ClusterAdminService" in url]


def pick_dialog(page):
    return page.get_by_role("alertdialog")


def open_menu(page):
    page.locator('[data-slot="account-button"]').click()


def row(page, name):
    return page.get_by_role("row", name=f"Open {name}", exact=True)


def row_menu(page, name, item):
    page.get_by_role("button", name=f"Actions for {name}", exact=True).click()
    page.get_by_role("menuitem", name=item, exact=True).click()


with session(repo / "tests/ui/out/system") as browser:
    # The cluster list shows skeleton rows while its response is held, then the loaded rows.
    context, page, errors = system_page(browser, user="admin", narrow=True, state=state)
    pattern = "**/loco.cluster.v1.ClusterAdminService/ListClusters"
    held = hold(context, pattern)
    page.goto(ui + "/system/clusters")
    table = page.get_by_role("table", name="Clusters", exact=True)
    expect(
        table.get_by_role("columnheader", name="Actions", exact=True)
    ).to_be_visible()
    expect(table.locator("[data-slot=skeleton]").first).to_be_visible()
    for request in held:
        request.continue_()
    context.unroute(pattern)
    expect(row(page, "us-ca-1")).to_be_visible()
    expect(
        page.get_by_role("button", name="Actions for us-ca-1", exact=True)
    ).to_be_visible()
    assert not errors, errors
    context.close()

    # A user without a system role never sees the switch.
    context, page, errors = system_page(browser, user="member", state=state)
    page.goto(ui + "/dashboard")
    expect(page.get_by_title("Switch organization", exact=True)).to_be_visible()
    open_menu(page)
    expect(
        page.get_by_role("menuitem", name="Organizations", exact=True)
    ).to_be_visible()
    expect(
        page.get_by_role("menuitemcheckbox", name="System", exact=True)
    ).to_have_count(0)
    context.close()

    # Without a system role, /system is not found however the account's requests are timed:
    # no System page mounts and no fleet call goes out while the scopes or the organization
    # list are pending.
    for delayed in (SCOPES, USER_ORGS):
        for path in (
            "/system",
            "/system/clusters",
            "/System/Clusters",
            "/system/clusters/new",
        ):
            context, page, errors = system_page(browser, user="member", state=state)
            context.add_init_script(SHELL_WATCH_JS)
            requests = []
            page.on("request", lambda request, seen=requests: seen.append(request.url))
            held = hold(context, delayed)
            page.goto(ui + path, wait_until="commit")
            page.wait_for_timeout(500)
            assert not page.evaluate("window.__systemChrome"), (delayed, path)
            not_found = page.get_by_role("heading", name="Page not found", exact=True)
            if delayed == USER_ORGS:
                expect(not_found).to_be_visible()
            for route in held:
                route.continue_()
            expect(not_found).to_be_visible()
            assert not page.evaluate("window.__systemChrome"), (delayed, path)
            assert not fleet_calls(requests), (delayed, path, requests)
            context.close()

    # A system admin switches in and out, and sees the clusters with their actions.
    context, page, errors = system_page(browser, user="admin", state=state)
    page.goto(ui + "/dashboard")
    # Capture the settled dashboard route, after its workspace redirect.
    expect(page).to_have_url(re.compile(r"/org/[^/]+/wks/[^/?]+(?:\?|$)"))
    open_menu(page)
    switch = page.get_by_role("menuitemcheckbox", name="System", exact=True)
    expect(switch).to_have_attribute("aria-checked", "false")
    origin = re.compile(re.escape(page.url.split("?")[0]) + r"(?:\?|$)")
    thumb = switch.locator("[data-slot=switch-thumb]")
    thumb.evaluate("""el => el.addEventListener('transitionrun', () => {
      el.getAnimations().forEach(animation => animation.pause());
      window.systemSwitchPaused = true;
    }, {once: true})""")
    switch.click()
    page.wait_for_function("() => window.systemSwitchPaused === true")
    expect(switch).to_have_attribute("aria-checked", "true")
    expect(switch).to_be_visible()
    expect(page).to_have_url(origin)
    thumb.evaluate("el => el.getAnimations().forEach(animation => animation.finish())")
    expect(page).to_have_url(ui + "/system")
    expect(page.get_by_role("heading", name="Overview", exact=True)).to_be_visible()
    expect(page.locator('[data-slot="system-tag"]')).to_have_text("System")
    sidebar = page.locator('[data-slot="sidebar"]')
    expect(sidebar.get_by_role("link", name="Clusters", exact=True)).to_be_visible()
    expect(sidebar.get_by_role("link", name="Resources", exact=True)).to_have_count(0)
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

    # Switching System off returns to the page the user came from, in any organization the
    # scopes reach, listed or not.
    for org, workspace in (
        ("ops", "ops/main"),
        ("acme", "acme/shared"),
        ("labs", "labs/bench"),
    ):
        origin = f"/org/{state['orgs'][org]['id']}/wks/{state['workspaces'][workspace]}/resources"
        page.goto(ui + origin)
        open_menu(page)
        page.get_by_role("menuitemcheckbox", name="System", exact=True).click()
        expect(page).to_have_url(ui + "/system")
        open_menu(page)
        switch = page.get_by_role("menuitemcheckbox", name="System", exact=True)
        expect(switch).to_have_attribute("aria-checked", "true")
        switch.click()
        expect(page).to_have_url(re.compile("^" + re.escape(ui + origin)))
        expect(page.locator('[data-slot="system-tag"]')).to_have_count(0)

    # Each cluster shows when Loco last stored its telemetry, or Never.
    with expect_rpc(page, "ListClusters", lambda body: True) as fleet:
        page.goto(ui + "/system/clusters")
    ids = {c["name"]: c["id"] for c in fleet.value.json()["clusters"]}
    page.route(
        "**/loco.cluster.v1.ClusterAdminService/ListTelemetryFreshness",
        lambda route: route.fulfill(
            json={
                "clusters": [
                    {
                        "clusterId": ids["us-ca-1"],
                        "lastReceivedAt": "2026-01-02T03:04:05Z",
                        "stale": True,
                    },
                    {"clusterId": ids["us-ca-1-builds"]},
                ]
            }
        ),
    )
    page.reload()
    expect(page.get_by_role("heading", name="Clusters", exact=True)).to_be_visible()
    table = page.get_by_role("table", name="Clusters", exact=True)
    us_ca = table.get_by_role("row", name="Open us-ca-1", exact=True)
    expect(us_ca.locator('time[datetime="2026-01-02T03:04:05.000Z"]')).to_be_visible()
    expect(us_ca).to_contain_text("Stale")
    expect(
        table.get_by_role("row", name="Open us-ca-1-builds", exact=True)
    ).to_contain_text("Never")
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
    dialog.get_by_role("button", name="Cancel", exact=True).click()
    expect(table.get_by_role("row", name="Open us-ca-1", exact=True)).to_contain_text(
        "Healthy"
    )
    row_menu(page, "us-ca-1", "Pause")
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
    expect(token_dialog.get_by_role("img", name="Hidden join token")).to_be_visible()
    expect(
        token_dialog.get_by_role(
            "img", name="Install command with the join token hidden"
        )
    ).to_be_visible()
    token_dialog.get_by_role("button", name="Show join token", exact=True).click()
    expect(token_dialog.get_by_role("img", name="Hidden join token")).to_have_count(0)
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
    expect(page.get_by_role("heading", name="CPU usage", exact=True)).to_be_visible()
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
    # A full UUID and its copy icon stay inside their fact, including at larger text sizes.
    cluster_id = page.url.rsplit("/", 1)[-1]
    id_fact = page.locator("dt", has_text="Cluster ID").locator(
        "xpath=following-sibling::dd"
    )
    copy_id = id_fact.get_by_role("button")
    copy_id.click()
    assert copied_text(page) == cluster_id
    page.goto(ui + "/system/clusters/00000000-0000-0000-0000-000000000000")
    expect(
        page.get_by_role("heading", name="Page not found", exact=True)
    ).to_be_visible()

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
    expect(page.get_by_role("img", name="Hidden join token")).to_be_visible()
    page.get_by_role("button", name="Show join token", exact=True).click()
    token = page.locator("[data-secret-value]").inner_text()
    assert token != "" and "•" not in token
    page.get_by_role("button", name="Copy install command", exact=True).click()
    command = page.evaluate("window.__copied")
    assert f"--from-literal=join-token={token}" in command, command
    assert "--set global.region=nz-akl-1" in command, command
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

    # A system reader sees the same pages with no change controls.
    context, page, errors = system_page(browser, user="reader", state=state)
    page.goto(ui + "/dashboard")
    open_menu(page)
    page.get_by_role("menuitemcheckbox", name="System", exact=True).click()
    expect(page.get_by_role("heading", name="Overview", exact=True)).to_be_visible()
    page.goto(ui + "/system/clusters")
    table = page.get_by_role("table", name="Clusters", exact=True)
    expect(table.get_by_role("row", name="Open us-ca-1", exact=True)).to_be_visible()
    expect(page.get_by_role("button", name=re.compile("^Actions for"))).to_have_count(0)
    expect(page.get_by_role("link", name="Add cluster", exact=True)).to_have_count(0)
    page.get_by_role("row", name="Open us-ca-1", exact=True).click()
    expect(page.get_by_role("heading", name=re.compile("^us-ca-1 "))).to_be_visible()
    for name in ("Pause", "Resume", "Remove", "Restore", "Issue join token"):
        expect(page.get_by_role("button", name=name, exact=True)).to_have_count(0)
    # Synthetic responses isolate UI retry/empty and navigation behavior; backend coverage uses real reports.
    operations = "**/loco.cluster.v1.ClusterAdminService/GetClusterOperations"
    metrics_rpc = "**/loco.observability.v1.ObservabilityService/QueryMetrics"
    context.route(metrics_rpc, lambda route: route.fulfill(json={}))
    context.route(
        operations,
        lambda route: route.fulfill(
            status=503,
            json={"code": "unavailable", "message": "Activity temporarily unavailable"},
        ),
    )
    page.goto(ui + "/system/clusters")
    row(page, "us-ca-1").click()
    expect(page.get_by_role("heading", name="Issues", exact=True)).to_be_visible()
    expect(
        page.get_by_role("region", name="Issues", exact=True).get_by_role(
            "button", name="Retry", exact=True
        )
    ).to_be_visible()
    context.unroute(operations)
    build_id = "b0000000-0000-4000-8000-000000000001"
    failure_at = int(time.time()) - 6 * 60 * 60
    context.route(
        operations,
        lambda route: route.fulfill(
            json={
                "workloads": [
                    {
                        "id": build_id,
                        "kind": "build",
                        "resourceName": "synthetic-build",
                        "updatedAt": time.strftime(
                            "%Y-%m-%dT%H:%M:%SZ", time.gmtime(failure_at)
                        ),
                        "status": "failed",
                        "message": "The build failed while installing dependencies.",
                        "orgId": state["orgs"]["ops"]["id"],
                        "workspaceId": state["workspaces"]["ops/main"],
                        "resourceId": "b0000000-0000-4000-8000-000000000002",
                        "environmentSlug": "production",
                    }
                ]
            }
        ),
    )
    page.get_by_role("region", name="Issues", exact=True).get_by_role(
        "button", name="Retry", exact=True
    ).click()
    expect(page.get_by_role("heading", name="Issues", exact=True)).to_be_visible()
    expect(
        page.get_by_text("The build failed while installing dependencies.", exact=True)
    ).to_be_visible()
    build_url = urlsplit(
        page.get_by_role("link", name="synthetic-build", exact=True).get_attribute(
            "href"
        )
    )
    assert build_url.path == (
        f"/org/{state['orgs']['ops']['id']}"
        f"/wks/{state['workspaces']['ops/main']}/observability"
    )
    assert parse_qs(build_url.query).get("view") == ["logs"]
    assert parse_qs(build_url.query).get("q") == ["@build:" + build_id]
    assert parse_qs(build_url.query).get("at") == [str(failure_at * 1000)]
    expect(page.get_by_text("No events", exact=True)).to_be_visible()
    expect(
        page.get_by_text(
            "No data",
            exact=True,
        )
    ).to_have_count(2)
    # The cluster's audit records sit among its events, newest first.
    context.unroute(operations)

    def stamp(offset):
        return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() - offset))

    context.route(
        operations,
        lambda route: route.fulfill(
            json={
                "events": [
                    {
                        "id": "e1",
                        "type": "cluster.silent",
                        "title": "cluster.silent",
                        "producer": {"type": "scheduler"},
                        "occurredAt": stamp(120),
                    }
                ],
                "records": [
                    {
                        "id": "r1",
                        "action": "cluster.paused",
                        "principal": {"type": "user", "name": "Olivia Ops"},
                        "occurredAt": stamp(60),
                    },
                    {
                        "id": "r2",
                        "action": "cluster.resumed",
                        "principal": {"type": "system"},
                        "occurredAt": stamp(180),
                    },
                ],
            }
        ),
    )
    page.goto(ui + "/system/clusters")
    row(page, "us-ca-1").click()
    activity = page.get_by_role("region", name="Events", exact=True).get_by_role(
        "listitem"
    )
    expect(activity).to_have_count(3)
    expect(activity.nth(0)).to_contain_text("Paused a cluster")
    expect(activity.nth(0)).to_contain_text("Olivia Ops")
    expect(activity.nth(1)).to_contain_text("cluster.silent")
    expect(activity.nth(1)).to_contain_text("Loco scheduler")
    expect(activity.nth(2)).to_contain_text("Resumed a cluster")
    expect(activity.nth(2)).to_contain_text("Loco")
    context.unroute(operations)
    context.route(operations, lambda route: route.fulfill(json={}))
    page.goto(ui + "/system/clusters")
    row(page, "de-he-1").click()
    expect(page.locator('[data-slot="cluster-capacity"]')).to_contain_text("Stale")
    page.goto(ui + "/system/clusters")
    row(page, "de-he-1-b").click()
    expect(
        page.get_by_role("region", name="Capacity", exact=True).get_by_text(
            "Not reported", exact=True
        )
    ).to_be_visible()
    page.goto(ui + "/system/clusters/new")
    expect(
        page.get_by_role("heading", name="Page not found", exact=True)
    ).to_be_visible()
    context.close()


# Synthetic metric responses verify request scope and prevent old samples leaking across cluster switches.
with session(repo / "tests/ui/out/system-metric-scope") as browser:
    context, page, errors = system_page(browser, user="reader", state=state)
    seen_metrics = []
    held_metrics = []
    hold_metrics = False

    def metric_response(route):
        seen_metrics.append(route.request.post_data_json)
        if hold_metrics:
            held_metrics.append(route)
            return
        now = int(time.time())
        route.fulfill(
            json={
                "series": [
                    {
                        "points": [
                            {
                                "timestamp": time.strftime(
                                    "%Y-%m-%dT%H:%M:%SZ", time.gmtime(now - 120)
                                ),
                                "value": 1.25,
                            },
                            {
                                "timestamp": time.strftime(
                                    "%Y-%m-%dT%H:%M:%SZ", time.gmtime(now - 60)
                                ),
                                "value": 1.5,
                            },
                        ]
                    }
                ]
            }
        )

    context.route(
        "**/loco.observability.v1.ObservabilityService/QueryMetrics", metric_response
    )
    context.route(
        "**/loco.cluster.v1.ClusterAdminService/GetClusterOperations",
        lambda route: route.fulfill(json={}),
    )
    with expect_rpc(
        page, "loco.cluster.v1.ClusterAdminService/ListClusters", lambda body: True
    ) as fleet:
        page.goto(ui + "/system/clusters")
    clusters = {
        cluster["name"]: cluster["id"] for cluster in fleet.value.json()["clusters"]
    }
    row(page, "us-ca-1").click()
    signals = page.locator('[data-slot="node-runtime-signal"]')
    expect(signals.get_by_label(re.compile(r"^(CPU|Memory) over time$"))).to_have_count(
        2
    )

    def assert_metric_scope(cluster_id, node_name="node-0000"):
        assert {body["metricName"] for body in seen_metrics} == {
            "k8s.node.cpu.usage",
            "k8s.node.memory.working_set",
        }, seen_metrics
        for body in seen_metrics:
            assert body["installation"] is True, body
            assert body.get("workspaceId", "") == "", body
            assert body["attributes"] == {"cluster": cluster_id, "node": node_name}, (
                body
            )
            assert body["aggregation"] == "avg", body

    assert_metric_scope(clusters["us-ca-1"])
    # Changing nodes also replaces the observer and must not paint the old node's samples.
    seen_metrics.clear()
    hold_metrics = True

    def selected_node_metric(request, metric):
        body = request.post_data_json or {}
        return (
            request.url.endswith("/QueryMetrics")
            and body.get("attributes", {}).get("node") == "node-0001"
            and body.get("metricName") == metric
        )

    with page.expect_request(
        lambda request: selected_node_metric(request, "k8s.node.cpu.usage")
    ):
        with page.expect_request(
            lambda request: selected_node_metric(request, "k8s.node.memory.working_set")
        ):
            page.get_by_role("row", name="Inspect node-0001", exact=True).click()
    expect(signals.locator('[data-slot="skeleton"]')).to_have_count(2)
    expect(signals.get_by_label(re.compile(r"^(CPU|Memory) over time$"))).to_have_count(
        0
    )
    assert_metric_scope(clusters["us-ca-1"], "node-0001")
    for route in held_metrics:
        route.fulfill(json={})
    held_metrics.clear()
    seen_metrics.clear()
    hold_metrics = True
    next_path = "/system/clusters/" + clusters["de-he-1"]

    # This is a same-component client route transition, so the old query observer could otherwise retain data.
    def next_metric(request, name):
        return (
            request.url.endswith(
                "/loco.observability.v1.ObservabilityService/QueryMetrics"
            )
            and request.post_data_json.get("metricName") == name
            and request.post_data_json.get("attributes", {}).get("cluster")
            == clusters["de-he-1"]
        )

    with page.expect_request(
        lambda request: next_metric(request, "k8s.node.cpu.usage")
    ) as cpu_request:
        with page.expect_request(
            lambda request: next_metric(request, "k8s.node.memory.working_set")
        ) as memory_request:
            page.evaluate(
                "path => { history.pushState({}, '', path); dispatchEvent(new PopStateEvent('popstate')); }",
                next_path,
            )
    expect(page).to_have_url(ui + next_path)
    expect(signals.locator('[data-slot="skeleton"]')).to_have_count(2)
    expect(signals.get_by_label(re.compile(r"^(CPU|Memory) over time$"))).to_have_count(
        0
    )
    seen_metrics = [
        cpu_request.value.post_data_json,
        memory_request.value.post_data_json,
    ]
    assert_metric_scope(clusters["de-he-1"])
    stale_node = page.get_by_role("row", name="Inspect node-0000", exact=True)
    expect(stale_node).not_to_contain_text("%")
    for route in held_metrics:
        route.fulfill(json={})
    expect(
        page.get_by_text(
            "No data",
            exact=True,
        )
    ).to_have_count(2)
    hold_metrics = False
    nodes_region = page.get_by_role("region", name="Nodes", exact=True)
    with expect_rpc(
        page,
        "loco.cluster.v1.ClusterAdminService/ListClusterNodes",
        lambda body: body.get("page") == 1,
    ):
        nodes_region.get_by_role("button", name="Next page", exact=True).first.click()
    expect(
        page.get_by_role("row", name="Inspect node-0010", exact=True)
    ).to_be_visible()
    page.get_by_role("textbox", name="Find a node", exact=True).fill("node-0999")
    expect(
        page.get_by_role("row", name="Inspect node-0999", exact=True)
    ).to_be_visible()
    page.get_by_role("row", name="Inspect node-0999", exact=True).click()
    expect(page.locator('[data-slot="allocation-treemap"]')).to_have_count(1)
    # Stale requests retain all observed groups but cannot establish available capacity.
    expect(page.locator('[data-slot="allocation-treemap"] > *')).to_have_count(14)
    with expect_rpc(
        page,
        "loco.cluster.v1.ClusterAdminService/GetNodeAllocations",
        lambda body: body.get("remainderOnly") is True,
    ):
        page.get_by_role("button", name=re.compile("^Inspect Other:")).click()
    page.get_by_role("textbox", name="Search node consumers", exact=True).fill("0999")
    consumers = page.get_by_role("table", name="Node consumers", exact=True)
    expect(
        consumers.get_by_role("button", name="Workspace 0999", exact=True)
    ).to_be_visible()
    expect(consumers.get_by_role("row")).to_have_count(2)

    # A rejected search keeps the controls that correct it mounted.
    def reject_search(route):
        if (route.request.post_data_json or {}).get("query") == "rejected-search":
            route.fulfill(
                status=400,
                json={
                    "code": "invalid_argument",
                    "message": "invalid allocation query",
                },
            )
        else:
            route.fallback()

    rejected = "**/loco.cluster.v1.ClusterAdminService/GetNodeAllocations"
    context.route(rejected, reject_search)
    consumer_search = page.get_by_role(
        "textbox", name="Search node consumers", exact=True
    )
    expect(consumer_search).to_have_attribute("maxlength", "200")
    consumer_search.fill("rejected-search")
    expect(
        page.get_by_text("Node reservations unavailable", exact=True)
    ).to_be_visible()
    expect(consumer_search).to_be_visible()
    expect(
        page.get_by_role("button", name="All workspaces", exact=True)
    ).to_be_visible()
    consumer_search.fill("0999")
    expect(consumers.get_by_role("row")).to_have_count(2)
    context.unroute(rejected, reject_search)
    page.get_by_role("button", name=re.compile("^Inspect Workspace 0000:")).click()
    expect(
        consumers.get_by_role("columnheader", name="Resource", exact=True)
    ).to_be_visible()
    resource_link = consumers.get_by_role("link", name="capacity-api", exact=True)
    expect(resource_link).to_have_attribute(
        "href",
        re.compile(
            r"^/org/.+/wks/.+/resource/"
            + re.escape(state["resources"]["acme/shared/capacity-api"])
        ),
    )
    resource_link.click()
    expect(page.get_by_role("heading", name="capacity-api", exact=True)).to_be_visible()

    # Native node usage remains available while pod reservations have never reported.
    context.route(
        "**/loco.cluster.v1.ClusterAdminService/ListClusterNodes",
        lambda route: route.fulfill(
            json={
                "nodes": [{"name": "node-without-sample", "ready": True}],
                "totalCount": 1,
            }
        ),
    )
    seen_metrics.clear()
    page.goto(ui + "/system/clusters/" + clusters["us-ca-1-builds"])
    expect(page.get_by_text("Reservations not reported", exact=True)).to_be_visible()
    expect(signals.get_by_label(re.compile(r"^(CPU|Memory) over time$"))).to_have_count(
        2
    )
    assert_metric_scope(clusters["us-ca-1-builds"], "node-without-sample")
    assert not errors, errors
    context.close()

# The pinned inspector polls, so a selected node paged off the list still shows current capacity.
with session(repo / "tests/ui/out/system-inspector-refresh") as browser:
    context, page, errors = system_page(browser, user="admin", state=state)
    page.clock.install()
    page.goto(ui + "/system/clusters")
    page.get_by_role("row", name="Open us-ca-1", exact=True).click()
    page.get_by_role("row", name="Inspect node-0000", exact=True).click()
    inspector = page.locator('[data-node="node-0000"]')
    expect(inspector).to_contain_text(re.compile(r"CPU [\d.]+ vCPU / 8 vCPU"))
    expect(inspector.get_by_text("Reservations", exact=True)).to_be_visible()
    nodes_region = page.get_by_role("region", name="Nodes", exact=True)
    with expect_rpc(
        page,
        "loco.cluster.v1.ClusterAdminService/ListClusterNodes",
        lambda body: body.get("page") == 1,
    ):
        nodes_region.get_by_role("button", name="Next page", exact=True).first.click()
    expect(page.get_by_role("row", name="Inspect node-0000", exact=True)).to_have_count(
        0
    )

    def shrunk(route):
        body = route.request.post_data_json
        route.fulfill(
            json={
                "sample": {"id": body["sampleId"], "stale": True},
                "node": {
                    "name": body["node"],
                    "ready": True,
                    "cpuMillicoresAllocatable": "4000",
                    "memoryBytesAllocatable": str(8 * 1024**3),
                    "cpuMillicoresRequested": "100",
                    "memoryBytesRequested": str(1024**2),
                    "capacityReportedAt": time.strftime(
                        "%Y-%m-%dT%H:%M:%SZ", time.gmtime()
                    ),
                    "resourceCount": 1,
                },
                "consumers": [],
                "totalCount": 0,
                "memory": body.get("memory", False),
            }
        )

    allocations = "**/loco.cluster.v1.ClusterAdminService/GetNodeAllocations"
    context.route(allocations, shrunk)
    page.clock.run_for(31_000)
    expect(inspector).to_contain_text(re.compile(r"CPU 0\.1 vCPU / 4 vCPU"))
    expect(inspector.get_by_text("Reservations stale", exact=True)).to_be_visible()
    context.unroute(allocations, shrunk)
    assert not errors, errors
    context.close()

with session(repo / "tests/ui/out/system-capacity-outage") as browser:
    context, page, errors = system_page(browser, user="admin", state=state)
    # A telemetry outage leaves the agent's capacity report and cluster management in place.
    context.route(
        "**/loco.cluster.v1.ClusterAdminService/ListClusterNodes",
        lambda route: route.fulfill(
            status=503,
            content_type="application/json",
            body='{"code":"unavailable","message":"Capacity source unavailable"}',
        ),
    )
    page.goto(ui + "/system/clusters")
    page.get_by_role("row", name="Open us-ca-1", exact=True).click()
    expect(page.locator('[data-slot="cluster-capacity"]')).to_contain_text(
        "4.5 vCPU unreserved"
    )
    expect(
        page.get_by_role("region", name="Nodes", exact=True).get_by_role(
            "button", name="Retry", exact=True
        )
    ).to_be_visible()
    expect(
        page.get_by_role("button", name="Issue join token", exact=True)
    ).to_be_visible()
    assert not errors, errors
    context.close()


GRANT = "loco.admin.v1.SystemRoleService/GrantSystemRole"
REVOKE = "loco.admin.v1.SystemRoleService/RevokeSystemRole"
SET_STATUS = "loco.user.v1.UserService/SetUserStatus"
LIST_USERS = "loco.user.v1.UserService/ListUsers"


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
    user_row(page, "Open Max Member").click()
    page.get_by_role("list", name="Organizations").get_by_role(
        "link", name="acme", exact=True
    ).click()
    expect(page).to_have_url(re.compile(r"/system/orgs/"))
    expect(page.get_by_role("table", name="Members", exact=True)).to_contain_text(
        "member@acme.test"
    )

    assert not [e for e in errors if e], errors
    context.close()
