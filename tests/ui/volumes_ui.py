import argparse
import re
from pathlib import Path

from harness import call, choose, evidence, load_state, open_page, repo, session, sql
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Create, grow, delete and restore a volume through the real API"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/volumes"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
state = load_state(
    args, "volumes", "tests/ui/fixtures/deployment-history/scenario.json"
)


def volume_rows(state):
    return sql(
        state,
        "SELECT count(*) FROM resources WHERE type = 'volume' AND name = 'pgdata'",
    ).strip()


def check_lifecycle(state, browser):
    org = state["orgs"]["acme"]["id"]
    workspace = state["workspaces"]["acme/shared"]
    evidence.seed_cluster(state, "us-ca-1", default=True)
    sql(
        state,
        "UPDATE clusters SET volumes = true, volume_largest_free_bytes = 107374182400",
    )

    context, page, errors = open_page(browser, state=state)
    resources = f"{state['ui_url']}/org/{org}/wks/{workspace}"
    environment = state["environments"]["acme/shared/production"]

    def create(name, kind, spec):
        body = {
            "workspaceId": workspace,
            "name": name,
            "environmentId": environment,
            "type": kind,
            "spec": spec,
        }
        return call(state, "loco.resource.v1.ResourceService/CreateResource", body)[
            "resourceId"
        ]

    # A volume added in a service's settings is created and attached by one save.
    target = {"enabled": True, "cpu": "250m", "memory": "512Mi"}
    service = create(
        "cache",
        "RESOURCE_TYPE_SERVICE",
        {"service": {"routing": {"port": 6379}, "regions": {"us-ca-1": target}}},
    )
    page.goto(
        f"{resources}/resource/{service}?env=production&tab=settings&group=compute"
    )
    page.get_by_role("button", name="Add volume", exact=True).click()
    page.get_by_role("textbox", name="Size", exact=True).fill("5")
    page.get_by_role("textbox", name="Folder", exact=True).fill("/data")
    page.get_by_role("button", name=re.compile("^Save")).click()
    expect(page.get_by_role("link", name="Open volume", exact=True)).to_be_visible()
    mounted = sql(
        state,
        "SELECT r.name FROM resource_environments e JOIN resources r ON r.id ="
        " (e.run->'volume'->>'volumeId')::uuid WHERE e.resource_id = '" + service + "'",
    )
    assert mounted.strip() == "cache-volume", mounted
    page.get_by_role("button", name="Detach volume", exact=True).click()
    page.get_by_role("button", name=re.compile("^Save")).click()
    expect(page.get_by_role("button", name="Add volume", exact=True)).to_be_visible()

    volume = create(
        "pgdata",
        "RESOURCE_TYPE_VOLUME",
        {"volume": {"region": "us-ca-1", "sizeGib": 10}},
    )
    page.goto(f"{resources}/resource/{volume}?env=production")
    expect(page.get_by_role("heading", name="pgdata", exact=True)).to_be_visible()
    expect(page.get_by_text("10 GiB", exact=True)).to_be_visible()
    # The stack has no telemetry store, and the page says the reading failed.
    expect(page.get_by_text("Couldn’t load how full the volume is")).to_be_visible()

    page.get_by_role("button", name="Grow", exact=True).click()
    grow = page.get_by_role("dialog", name="Grow volume", exact=True)
    grow.get_by_role("textbox", name="Size", exact=True).fill("20")
    grow.get_by_role("button", name="Grow", exact=True).click()
    expect(page.get_by_text("Size set to 20 GiB", exact=True)).to_be_visible()
    page.reload()
    expect(page.get_by_text("20 GiB", exact=True)).to_be_visible()

    org_env = state["environments"]["acme/shared/production"]
    call(
        state,
        "loco.resource.v1.ResourceService/CreateResource",
        {
            "workspaceId": workspace,
            "name": "postgres",
            "environmentId": org_env,
            "type": "RESOURCE_TYPE_SERVICE",
            "spec": {
                "service": {
                    "routing": {"port": 5432},
                    "regions": {
                        "us-ca-1": {
                            "enabled": True,
                            "cpu": "250m",
                            "memory": "512Mi",
                            "minReplicas": 1,
                            "maxReplicas": 1,
                        }
                    },
                }
            },
        },
    )
    page.reload()
    page.get_by_role("button", name="Attach to a resource", exact=True).click()
    attach = page.get_by_role("dialog", name="Attach to a resource", exact=True)
    attach.get_by_role("button", name="Resource").click()
    choose(page.get_by_role("option", name="postgres", exact=True))
    attach.get_by_role("textbox", name="Folder").fill("/var/lib/postgresql")
    attach.get_by_role("button", name="Attach", exact=True).click()
    expect(page.get_by_text("/var/lib/postgresql", exact=True)).to_be_visible()
    page.get_by_role("button", name="Detach from postgres", exact=True).click()
    detach = page.get_by_role("alertdialog")
    detach.get_by_role("button", name="Detach from postgres", exact=True).click()
    expect(page.get_by_text("Not attached", exact=True)).to_be_visible()

    def delete(action, confirm):
        danger = page.get_by_role("region", name="Danger zone", exact=True)
        danger.get_by_role("button", name=action, exact=True).click()
        prompt = page.get_by_role("alertdialog")
        prompt.get_by_role("textbox").fill("pgdata")
        prompt.get_by_role("button", name=confirm, exact=True).click()

    delete("Delete volume", "Delete volume")
    expect(page.get_by_text("This volume is being deleted")).to_be_visible()
    page.get_by_role("button", name="Restore", exact=True).click()
    expect(page.get_by_text("This volume is being deleted")).to_have_count(0)

    delete("Delete volume", "Delete volume")
    expect(page.get_by_text("This volume is being deleted")).to_be_visible()
    delete("Delete now", "Delete now")
    expect(page).to_have_url(re.compile(r"/resources"))
    assert volume_rows(state) == "0"
    assert not errors, errors
    context.close()


with session(out) as browser:
    check_lifecycle(state, browser)
print("volumes: passed")
