"""Renames a seeded service from its settings tab and proves the stored name, the reloaded page and the CLI agree."""

import argparse
import os
import subprocess
from pathlib import Path

from harness import expect_rpc, load_state, open_page, session, sql
from playwright.sync_api import expect
from settings_fixture import seed_settings_resource

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--state", required=True)
parser.add_argument("--out", required=True)
args = parser.parse_args()
state = load_state(args, "after", None)
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)

slug, resource, base = seed_settings_resource(state, "verify")
label = f"Verified {slug}"

with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    page.goto(base + "?env=production&tab=settings&group=general")
    name_input = page.locator("#set-general").get_by_role(
        "textbox", name="Name", exact=True
    )
    expect(name_input).to_have_value(slug)
    page.screenshot(path=out / "resource-settings-before.png")

    name_input.fill(label)
    with expect_rpc(
        page, "UpdateResource", lambda body: body.get("name") == label
    ) as saved:
        page.get_by_role("button", name="Save", exact=True).click()
    assert saved.value.ok, saved.value.text()
    expect(page.get_by_text(f"Saved {label}", exact=True)).to_be_visible()
    expect(page.get_by_text("1 unsaved change")).to_be_hidden()
    page.locator("#set-general").scroll_into_view_if_needed()
    page.screenshot(path=out / "resource-settings-saved.png")

    page.reload()
    expect(page.get_by_role("heading", level=1)).to_have_text(label)
    page.screenshot(path=out / "resource-settings-reloaded.png")
    assert not errors, errors
    context.close()

stored = sql(state, f"SELECT name FROM resources WHERE id='{resource}';")
assert stored == label, stored

cli = subprocess.run(
    [
        "mise",
        "exec",
        "--",
        "go",
        "run",
        "./loco",
        "resource",
        "status",
        slug,
        "--output",
        "json",
    ],
    cwd="cmd",
    capture_output=True,
    text=True,
    env={
        **os.environ,
        "LOCO_HOST": state["api_url"],
        "LOCO_TOKEN": state["users"]["owner"]["token"],
        "LOCO_ORG": state["orgs"]["acme"]["id"],
        "LOCO_WORKSPACE": state["workspaces"]["acme/shared"],
    },
)
(out / "resource-settings-cli.txt").write_text(
    f"$ loco resource status {slug} --output json\nexit {cli.returncode}\n{cli.stdout}{cli.stderr}"
)
assert cli.returncode == 0 and label in cli.stdout, cli.stdout + cli.stderr
print(f"resource {resource}: stored name {stored!r}; evidence in {out}")
