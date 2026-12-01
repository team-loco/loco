import argparse
import re
from pathlib import Path

from harness import evidence, load_state, open_page, repo, session
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check tables stay inside the page at narrow widths and their row actions stay reachable"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/responsive"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
state = load_state(
    args, "responsive", "tests/ui/fixtures/deployment-history/scenario.json"
)
workspace = state["workspaces"]["acme/shared"]
org = state["orgs"]["acme"]["id"]
NAME = "responsive-resource-with-a-deliberately-long-name"
OTHER = "responsive-second-resource"


def seed(name):
    return {
        "workspace": "acme/shared",
        "name": name,
        "deployments": [
            {
                "environment": "production",
                "status": "running",
                "age": "1 hour",
                "placements": {"us-ca-1": {"ready_replicas": 1}},
                "spec": {
                    "observability": {"injectOtel": True},
                    "build": {
                        "type": "image",
                        "image": "registry.example.com/app:1",
                    },
                    "port": 8080,
                    "regions": {
                        "us-ca-1": {
                            "cpu": "100m",
                            "memory": "128Mi",
                            "minReplicas": 1,
                            "maxReplicas": 1,
                        }
                    },
                },
            }
        ],
    }


resource = evidence.seed_resources(state, [seed(NAME), seed(OTHER)])[
    f"acme/shared/{NAME}"
]
base = state["ui_url"] + f"/org/{org}/wks/{workspace}"

TABLES_JS = """() => [...document.querySelectorAll('[data-slot=data-table]')].map(c => ({
  scrolls: c.scrollWidth > c.clientWidth + 1,
  scroll: c.getAttribute('data-scroll'),
  endReachable: (() => {
    const last = c.querySelector('th:last-child, [data-slot=table-header] > :last-child');
    c.scrollLeft = c.scrollWidth;
    const reachable = !last || last.getBoundingClientRect().right <= c.getBoundingClientRect().right + 1;
    c.scrollLeft = 0;
    return reachable;
  })(),
}))"""
PAGES = {
    "dashboard": base + "?env=production",
    "resources": base + "/resources?env=production",
    "resource": base + f"/resource/{resource}?env=production",
    "audit": f"{state['ui_url']}/org/{org}/audit",
}
VIEWPORTS = {"360": (360, 800), "390": (390, 844), "zoom150": (853, 533)}


def open_at(browser, width, height):
    return open_page(browser, state=state, viewport={"width": width, "height": height})


def tables_stay_inside(page, label):
    assert page.evaluate("document.documentElement.scrollWidth") <= page.evaluate(
        "window.innerWidth"
    ), f"{label}: page scrolls sideways"
    for table in page.evaluate(TABLES_JS):
        if table["scrolls"]:
            assert table["scroll"] == "start", (label, table)
            assert table["endReachable"], (label, table)


with session(out) as browser:
    for label, (width, height) in VIEWPORTS.items():
        for name, url in PAGES.items():
            context, page, errors = open_at(browser, width, height)
            page.goto(url)
            page.locator("main, [role=main]").first.wait_for()
            if name == "audit":
                expect(page.get_by_role("table", name="Audit events")).to_be_visible()
            expect(page.locator("[data-slot=data-table]").first).to_be_visible()
            tables_stay_inside(page, f"{label} {name}")
            if label == "390" and name in ("dashboard", "resource", "audit"):
                table = page.locator("[data-slot=data-table]").first
                table.scroll_into_view_if_needed()
                table.evaluate(
                    "el => el.scrollTo((el.scrollWidth - el.clientWidth) / 2, 0)"
                )
                expect(table).to_have_attribute("data-scroll", "middle")
                table.evaluate("el => el.scrollTo(el.scrollWidth, 0)")
                expect(table).to_have_attribute("data-scroll", "end")
            context.close()

    # At phone width a row's action sits past the table's right edge; scrolling there reaches it and it acts on its own row.
    context, page, errors = open_at(browser, 390, 844)
    page.goto(PAGES["dashboard"])
    table = page.get_by_role("table", name="Resources")
    scroller = table.locator("xpath=ancestor::*[@data-slot='data-table'][1]")
    scroller.hover()
    page.mouse.wheel(2000, 0)
    expect(scroller).to_have_attribute("data-scroll", "end")
    # The last row's action, so a menu opened for the first row would fail.
    action = table.get_by_role("button", name=re.compile("^Actions for ")).last
    target = action.get_attribute("aria-label").removeprefix("Actions for ")
    action.click()
    menu = page.get_by_role("menu")
    expect(menu.get_by_text(target, exact=True)).to_be_visible()
    menu.get_by_role("menuitem", name="View events", exact=True).click()
    expect(page).to_have_url(re.compile(rf"[?&]activity={target}(&|$)"))
    expect(
        page.get_by_role("dialog", name=f"{target} activity", exact=True)
    ).to_be_visible()
    context.close()

    context, page, errors = open_at(browser, 390, 844)
    page.goto(PAGES["resources"])
    cell = page.locator("[data-slot=data-table]").get_by_text(NAME, exact=True).first
    cell.hover()
    expect(page.locator("[data-slot=tooltip-content]")).to_have_text(NAME)
    context.close()
print("PASS: responsive")
