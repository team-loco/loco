# /// script
# requires-python = ">=3.15,<3.16"
# dependencies = ["playwright==1.65.0"]
# ///
"""Shoots a running `mise run ui:staging` preview with a shots spec, light and dark, into OUT as <shot>-<label>-<theme>.png."""

import argparse
import json
import re
from pathlib import Path

from playwright.sync_api import sync_playwright

WORKSPACE = re.compile(r"/org/[^/]+/wks/[^/?#]+")


def fulfill(body, status):
    return lambda route: route.fulfill(
        status=status, content_type="application/json", body=body
    )


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument(
        "--base", required=True, help="URL that mise run ui:staging printed"
    )
    parser.add_argument("--label", required=True, choices=["before", "after"])
    parser.add_argument("--spec", required=True)
    parser.add_argument("--out", required=True)
    args = parser.parse_args()
    shots = json.loads(Path(args.spec).read_text())["shots"]
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    base = args.base.rstrip("/")
    with sync_playwright() as p:
        browser = p.chromium.launch()
        for shot in shots:
            for theme in shot.get("themes", ["light", "dark"]):
                ctx = browser.new_context(
                    viewport={"width": 1440, "height": 900}, color_scheme=theme
                )
                page = ctx.new_page()
                for r in shot.get("respond", []):
                    page.route(
                        r["url"], fulfill(json.dumps(r["json"]), r.get("status", 200))
                    )
                page.goto(base + "/")
                page.wait_for_url(WORKSPACE, timeout=30_000)
                workspace = WORKSPACE.search(page.url).group(0)
                page.goto(base + shot["path"].replace("{workspace}", workspace))
                page.locator(shot["ready_selector"]).first.wait_for(timeout=30_000)
                page.wait_for_timeout(1_000)
                path = out / f"{shot['name']}-{args.label}-{theme}.png"
                page.screenshot(
                    path=path,
                    full_page=shot.get("crop") == "full",
                    animations="disabled",
                )
                print(path)
                ctx.close()
        browser.close()


if __name__ == "__main__":
    main()
