import argparse
import re
from pathlib import Path

from harness import call, expect_rpc, load_state, open_page, repo, session
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check the organization settings workspace list and limits"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/settings-org"))
args = parser.parse_args()
state = load_state(
    args, "workspace-settings", "tests/ui/fixtures/settings-labels/scenario.json"
)
out = Path(args.out)
org_id = state["orgs"]["acme"]["id"]
shared = state["workspaces"]["acme/shared"]
sibling = state["workspaces"]["acme/sibling"]
base = f"{state['ui_url']}/org/{org_id}/wks"

path = f"{state['ui_url']}/org/{org_id}/wks/{shared}/settings?scope=workspace"
install = "365 days"


def stored():
    return call(
        state,
        "loco.workspace.v1.WorkspaceService/GetWorkspace",
        {"workspaceId": shared},
    )["workspace"].get("retention", {})


def row(section, signal):
    return section.get_by_role("row").filter(
        has=section.page.get_by_role("cell", name=signal, exact=True)
    )


def expect_row(section, signal, kept, source):
    cells = row(section, signal).get_by_role("cell")
    for index, value in enumerate([signal, kept + source, install]):
        expect(cells.nth(index)).to_have_text(value)


call(
    state,
    "loco.workspace.v1.WorkspaceService/UpdateWorkspace",
    {
        "workspaceId": shared,
        "logRetentionDays": 0,
        "traceRetentionDays": 0,
        "metricRetentionDays": 0,
    },
)


with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    page.goto(f"{base}/{shared}/settings?scope=org")
    limits = page.get_by_role("region", name="Limits", exact=True)

    def in_use(label):
        return (
            limits.get_by_role("row")
            .filter(has=page.get_by_role("cell", name=label, exact=True))
            .get_by_role("cell")
            .nth(2)
        )

    expect(in_use("Resources")).to_have_text("0 in shared")
    expect(in_use("Environments")).to_have_text("1 in shared")
    expect(in_use("Webhooks")).to_have_text("0 in shared")
    history = [
        "Deployments",
        "Builds",
        "Job runs",
        "Build images",
        "Events and webhook deliveries",
        "Logs",
        "Traces",
        "Metrics",
        "Expired API tokens",
    ]
    labels = limits.get_by_role("row").locator("td:first-child").all_inner_texts()
    assert labels[-len(history) :] == history, labels

    workspaces = page.get_by_role("region", name="Workspaces", exact=True)
    with expect_rpc(page, "ListOrgWorkspaces", lambda body: body.get("query") == "SIB"):
        workspaces.get_by_placeholder("Search workspaces", exact=True).fill("SIB")
    expect(workspaces.get_by_role("row").filter(has_text="shared")).to_have_count(0)
    expect(workspaces.get_by_text("1–1 of 1", exact=True)).to_be_visible()
    workspace_row = workspaces.get_by_role("row").filter(has_text="sibling")
    expect(workspace_row.get_by_role("cell").nth(3)).to_have_text(
        re.compile(r"^[A-Z][a-z]{2} \d{1,2}, \d{4}$")
    )

    page.evaluate(
        "window.scrollTo({top: document.body.scrollHeight, behavior: 'instant'})"
    )
    assert page.evaluate("window.scrollY") > 0
    workspace_row.get_by_role("link", name="sibling", exact=True).click()
    page.wait_for_url(re.compile(rf"/wks/{sibling}/settings\?scope=workspace(&|$)"))
    expect(page.get_by_role("textbox", name="Name", exact=True)).to_have_value(
        "sibling"
    )
    assert page.evaluate("window.scrollY") == 0
    assert not errors, errors
    context.close()

    context, page, errors = open_page(browser, state=state)
    page.goto(path)
    section = page.get_by_role("region", name="Data retention", exact=True)
    for signal in ("Logs", "Traces", "Metrics"):
        expect_row(section, signal, install, "organization limit")

    edit = section.get_by_role("button", name="Edit retention")
    edit.click()
    section.get_by_role("textbox", name="Logs retention in days").fill("7")
    section.get_by_role("button", name="Save", exact=True).click()
    expect(section.get_by_role("button", name="Save", exact=True)).to_have_count(0)
    expect_row(section, "Logs", "7 days", "set for this workspace")
    expect_row(section, "Traces", install, "organization limit")
    assert stored() == {"logDays": 7}, stored()

    section.get_by_role("button", name="Edit retention").click()
    row(section, "Logs").get_by_role("button", name="Use limit").click()
    section.get_by_role("button", name="Save", exact=True).click()
    expect(section.get_by_role("button", name="Edit retention")).to_be_visible()
    expect_row(section, "Logs", install, "organization limit")
    assert stored() == {}, stored()
    assert not errors, errors
    context.close()

    context, page, errors = open_page(browser, "member", state=state)
    page.goto(path)
    section = page.get_by_role("region", name="Data retention", exact=True)
    expect_row(section, "Logs", install, "organization limit")
    expect(section.get_by_role("button", name="Edit retention")).to_be_disabled()
    assert not errors, errors
    context.close()
print("Workspace settings usage, search, navigation and retention storage passed")
