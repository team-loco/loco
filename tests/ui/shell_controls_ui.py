import argparse
import re
from datetime import UTC, datetime, timedelta
from pathlib import Path

from harness import evidence, expect_rpc, load_state, open_page, repo, session, sql
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check real shell authentication and dashboard data"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/shell-controls"))
args = parser.parse_args()
state = load_state(
    args, "shell-controls", "tests/ui/fixtures/settings-labels/scenario.json"
)
workspace = state["workspaces"]["acme/shared"]
org = state["orgs"]["acme"]["id"]


def service(cpu="100m"):
    return {
        "routing": {"port": 8080},
        "regions": {
            "us-ca-1": {
                "enabled": True,
                "cpu": cpu,
                "memory": "128Mi",
                "minReplicas": 1,
                "maxReplicas": 1,
            }
        },
    }


resource = state.get("shared_controls_resource")
if resource is None:
    resource = evidence.seed_resources(
        state,
        [{"workspace": "acme/shared", "name": "controls-pilot", "service": service()}],
    )["acme/shared/controls-pilot"]
    state["shared_controls_resource"] = resource
    evidence.write_json(Path(args.state), state)
sorted_resources = state.get("controls_resources")
if sorted_resources is None:
    sorted_resources = list(
        evidence.seed_resources(
            state,
            [
                {"workspace": "acme/shared", "name": name, "service": service(cpu)}
                for name, cpu in (("controls-alpha", "100m"), ("controls-zeta", "200m"))
            ],
        ).values()
    )
    state["controls_resources"] = sorted_resources
    evidence.write_json(Path(args.state), state)
base = f"/org/{org}/wks/{workspace}"


def stamp(now, delta):
    return (now - delta).isoformat().replace("+00:00", "Z")


def mock_telemetry(context):
    now = datetime.now(UTC)
    logs = [
        {
            "timestamp": stamp(now, timedelta(seconds=i * 13 + 1)),
            "level": (
                "LOG_LEVEL_INFO",
                "LOG_LEVEL_WARN",
                "LOG_LEVEL_ERROR",
                "LOG_LEVEL_DEBUG",
            )[i % 4],
            "body": f"Request completed ({i + 1})",
            "resourceId": resource,
            "resourceAttributes": {"cloud.region": "us-ca-1"},
        }
        for i in range(18)
    ]
    context.route(
        "**/loco.observability.v1.ObservabilityService/QueryLogs",
        lambda route: route.fulfill(json={"entries": logs}),
    )
    context.route(
        "**/loco.observability.v1.ObservabilityService/QueryLogBuckets",
        lambda route: route.fulfill(json={"buckets": []}),
    )
    context.route(
        "**/loco.observability.v1.ObservabilityService/QueryMetrics",
        lambda route: route.fulfill(json={"series": []}),
    )


def expired_session_leaves(browser, view, polled):
    rejected = {"code": "unauthenticated", "message": "session expired"}
    context, page, errors = open_page(
        browser, state=state, timezone_id="UTC", now=datetime.now(UTC)
    )
    mock_telemetry(context)
    expiry = []

    def answer(route):
        if expiry:
            route.fulfill(status=401, json=rejected)
        elif route.request.url.endswith("/StreamEvents"):
            route.fulfill(
                status=200, headers={"content-type": "application/connect+json"}
            )
        else:
            route.fallback()

    for method in (
        "loco.observability.v1.ObservabilityService/QueryLogBuckets",
        "loco.event.v1.EventService/StreamEvents",
        "loco.token.v1.TokenService/GetScopes",
        "loco.auth.v1.AuthService/RefreshWebSession",
        "loco.user.v1.UserService/WhoAmI",
    ):
        page.route(f"**/{method}", answer)
    page.goto(state["ui_url"] + base + view)
    expect(page.get_by_role("main")).to_be_visible()
    sent = []
    page.on(
        "request",
        lambda request: sent.append(request.url.rsplit("/", 1)[-1]),
    )
    expiry.append(True)
    # Live tail moves the volume window every 15 seconds and a failed stream reconnects every 15 seconds.
    page.clock.run_for(15_000)
    expect(page).to_have_url(re.compile(r"/(login|dex/auth)"))
    page.clock.run_for(60_000)
    assert sent.count(polled) <= 2, sent
    assert sent.count("WhoAmI") <= 2, sent
    assert not errors, errors
    context.close()


def refresh_unavailable(browser):
    context, page, errors = open_page(
        browser, state=state, timezone_id="UTC", now=datetime.now(UTC)
    )
    mock_telemetry(context)
    page.goto(state["ui_url"] + base + "/observability?env=production&view=logs")
    expect(page.get_by_role("main")).to_be_visible()
    sent = []
    page.on("request", lambda request: sent.append(request.url.rsplit("/", 1)[-1]))
    answers = {
        "loco.observability.v1.ObservabilityService/QueryLogBuckets": (
            401,
            "unauthenticated",
        ),
        "loco.token.v1.TokenService/GetScopes": (401, "unauthenticated"),
        "loco.auth.v1.AuthService/RefreshWebSession": (503, "unavailable"),
    }

    def refuse(status, code):
        return lambda route: route.fulfill(
            status=status, json={"code": code, "message": "refused"}
        )

    for method, (status, code) in answers.items():
        page.route(f"**/{method}", refuse(status, code))
    page.clock.run_for(15_000)
    expect(page.get_by_role("main")).to_be_visible()
    page.clock.run_for(15_000)
    # A refresh the server could not answer is not a refused session, so the user stays signed in.
    assert "/observability" in page.url, page.url
    assert "WhoAmI" not in sent, sent
    assert not errors, errors
    context.close()


def expired_session(browser):
    # Live logs poll the volume; every page streams the shell's events.
    expired_session_leaves(
        browser, "/observability?env=production&view=logs", "QueryLogBuckets"
    )
    expired_session_leaves(browser, "/settings", "StreamEvents")


def dashboard(page):
    page.set_viewport_size(evidence.DESKTOP)
    if not state.get("dashboard_resources"):
        cluster = evidence.seed_cluster(state, "us-ca-1", name="dashboard-pilot")
        evidence.seed_resources(
            state,
            [
                {
                    "workspace": "acme/shared",
                    "name": f"dashboard-{index}",
                    "service": service(),
                    "deployments": [
                        {
                            "environment": "production",
                            "placements": {"us-ca-1": {"cluster": cluster}},
                            "method": "cli",
                            "age": "1 hour",
                            "spec": {
                                "platform": "linux/amd64",
                                "build": {
                                    "type": "image",
                                    "image": "example.invalid/dashboard:1",
                                },
                                "port": 8080,
                                "regions": {
                                    "us-ca-1": {
                                        "cpu": f"{(index + 1) * 100}m",
                                        "memory": "128Mi",
                                        "minReplicas": 1,
                                        "maxReplicas": 1,
                                    }
                                },
                                "observability": {"injectOtel": True},
                            },
                        }
                    ],
                }
                for index in range(7)
            ],
        )
        state["dashboard_resources"] = True
        evidence.write_json(Path(args.state), state)
    sql(
        state,
        f"UPDATE deployment_placements SET replicas=CASE WHEN resources.slug='dashboard-0' THEN 48 ELSE 12 END FROM deployments, resources WHERE deployment_placements.deployment_id=deployments.id AND deployments.resource_id=resources.id AND resources.workspace_id='{workspace}' AND resources.slug IN ('dashboard-0','dashboard-1'); UPDATE placements SET ready_replicas=CASE WHEN resources.slug='dashboard-0' THEN 47 ELSE 12 END FROM resources WHERE placements.resource_id=resources.id AND resources.workspace_id='{workspace}' AND resources.slug IN ('dashboard-0','dashboard-1'); INSERT INTO resource_domains(resource_id, environment_id, domain, domain_source, subdomain_label, app_domain) SELECT resources.id, environments.id, 'dashboard-0.apps.example.test', 'app', 'dashboard-0', 'apps.example.test' FROM resources, environments WHERE resources.workspace_id='{workspace}' AND resources.slug='dashboard-0' AND environments.workspace_id='{workspace}' AND environments.slug='production' AND NOT EXISTS (SELECT 1 FROM resource_domains WHERE resource_id=resources.id);",
    )
    page.goto(state["ui_url"] + base + "?env=production")
    replicas = page.get_by_label("us-ca-1: 47/48", exact=True)
    expect(replicas).to_be_visible()
    expect(replicas).to_contain_text("47/48")
    full_row = (
        page.get_by_role("region", name="Resources", exact=True)
        .get_by_role("row")
        .filter(has=page.get_by_role("link", name="dashboard-1", exact=True))
    )
    expect(full_row).to_contain_text("12/12")
    replicas.focus()
    expect(page.locator('[data-slot="tooltip-content"]')).to_contain_text(
        "us-ca-1: 47/48"
    )
    page.keyboard.press("Escape")
    page.set_viewport_size(evidence.DESKTOP)
    totals = page.get_by_role("region", name="Totals", exact=True)
    allocated = page.get_by_role("group", name=re.compile("^Allocated:"))
    expect(allocated).to_be_visible()
    allocated.hover()
    strip = allocated.locator('[data-slot="allocation-strip"]')
    expect(strip.locator(":scope > span")).to_have_count(6)
    expect(strip.locator("[data-rest]")).to_have_count(1)
    bars = allocated.locator('[data-slot="allocation-bar"] > span')
    expect(bars).to_have_count(5)
    links = allocated.get_by_role("link")
    expect(totals.locator('[data-slot="nav-arrow"]')).to_have_count(
        totals.get_by_role("link").count()
    )
    first = links.first
    name = first.locator('[data-slot="nav-arrow"]').evaluate(
        "node => node.previousElementSibling.textContent"
    )
    first.click()
    expect(page).to_have_url(re.compile(r"/resource/[^/?]+\?env=production$"))
    expect(page.get_by_role("heading", name=name, exact=True)).to_be_visible()
    # Going back refetches the dashboard, and the page scrolls as the responses render.
    with (
        expect_rpc(page, "ListWorkspaceResources", lambda body: True),
        expect_rpc(page, "ListDeployments", lambda body: True),
        expect_rpc(page, "ListRegions", lambda body: True),
    ):
        page.go_back()
    expect(allocated).to_be_visible()
    sql(
        state,
        f"UPDATE placements SET ready_replicas=48 FROM resources WHERE placements.resource_id=resources.id AND resources.workspace_id='{workspace}' AND resources.slug='dashboard-0';",
    )
    page.reload()
    ready = page.get_by_label("us-ca-1: 48/48", exact=True)
    expect(ready).to_be_visible()
    ready.focus()
    expect(page.locator('[data-slot="tooltip-content"]')).to_have_text("us-ca-1: 48/48")
    page.keyboard.press("Escape")


def dashboard_counts(page):
    page.goto(state["ui_url"] + base + "?env=production")
    section = page.get_by_role("region", name="Resources", exact=True)
    count = section.locator("h2 + span")
    everything = (
        page.get_by_label("Filter resources by status", exact=True)
        .get_by_role("button")
        .first
    )
    expect(section.get_by_role("link", name="dashboard-0", exact=True)).to_be_visible()
    total = int(count.inner_text())
    assert total >= 7, total
    expect(everything).to_have_text(re.compile(rf"^All\s*{total}$"))
    with expect_rpc(
        page,
        "ListWorkspaceResources",
        lambda body: (
            body.get("query") == "dashboard-1"
            and body.get("environmentScoped") is True
            and body.get("includeFacets") is True
        ),
    ):
        section.get_by_role("textbox", name="Search resources", exact=True).fill(
            "dashboard-1"
        )
    expect(count).to_have_text("1")
    expect(everything).to_have_text(re.compile(r"^All\s*1$"))
    expect(section.get_by_role("link", name="dashboard-1", exact=True)).to_be_visible()


out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
with session(out) as browser:
    expired_session(browser)
    refresh_unavailable(browser)
    context, page, errors = open_page(browser, state=state, timezone_id="UTC")
    mock_telemetry(context)
    dashboard(page)
    dashboard_counts(page)
    assert not errors, errors
    context.close()
print(
    "PASS: shell session expiry, unavailable refresh and real dashboard allocation, readiness and counts",
    flush=True,
)
