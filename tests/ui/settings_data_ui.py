import argparse
import json
import re
import uuid
from pathlib import Path

from harness import (
    call,
    copied_text,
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
    description="Check real environment secrets and resource variable outputs"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/settings-data"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
state = load_state(
    args, "settings-data", "tests/ui/fixtures/deployment-history/scenario.json"
)
workspace = state["workspaces"]["acme/shared"]
org = state["orgs"]["acme"]["id"]
production = next(
    env["id"]
    for env in call(
        state,
        "loco.environment.v1.EnvironmentService/ListEnvironments",
        {"workspaceId": workspace},
    )["environments"]
    if env["name"] == "production"
)
name = "api-" + uuid.uuid4().hex[:6]
resource = evidence.seed_resources(
    state,
    [
        {
            "workspace": "acme/shared",
            "name": name,
            "deployments": [
                {
                    "environment": "production",
                    "status": "running",
                    "placements": {"us-ca-1": {"ready_replicas": 1}},
                    "spec": {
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
    ],
)[f"acme/shared/{name}"]
secrets_service = "loco.secret.v1.SecretService/"


def stored(secret):
    """The ciphertext row of a secret, which never holds the value."""
    return sql(
        state,
        f"SELECT encode(ciphertext, 'escape') FROM secrets WHERE environment_id='{production}' AND name='{secret}';",
    )


with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    page.goto(state["ui_url"] + f"/org/{org}/wks/{workspace}?env=production")
    page.get_by_role("link", name="Secrets", exact=True).click()
    expect(page).to_have_url(re.compile(r"/secrets\?env=production$"))
    page.get_by_role("button", name="New secret", exact=True).first.click()
    dialog = page.get_by_role("dialog", name="New secret in production")
    name_input = dialog.get_by_role("textbox", name="Name", exact=True)
    value = dialog.get_by_label("Value", exact=True)
    name_input.fill("DATABASE_URL")
    create = dialog.get_by_role("button", name="Create secret", exact=True)
    value.fill("postgres://app:hunter2@db/app")
    with expect_rpc(
        page, "SetSecrets", lambda body: body.get("environmentId") == production
    ) as saved:
        create.click()
    assert saved.value.ok, saved.value.text()
    assert "resourceId" not in saved.value.request.post_data_json
    expect(dialog).to_have_count(0)
    row = page.get_by_role("row").filter(has_text="DATABASE_URL")
    expect(row).to_contain_text("Not used")
    expect(row).to_contain_text("v1")
    expect(row).to_contain_text("today")
    assert "hunter2" not in stored("DATABASE_URL")
    sql(
        state,
        f"""UPDATE deployments SET secret_env={evidence.sql_literal(json.dumps({"DATABASE_URL": "${{ secrets.DATABASE_URL }}"}))}::jsonb
WHERE resource_id='{resource}';""",
    )
    page.reload()
    expect(row.get_by_role("link", name=name, exact=True)).to_have_attribute(
        "href",
        re.compile(rf"/resource/{resource}\?env=production&tab=settings#set-env$"),
    )

    row.get_by_role("button", name="Actions for DATABASE_URL", exact=True).click()
    page.get_by_role("menuitem", name="Update value", exact=True).click()
    dialog = page.get_by_role("dialog", name="Update DATABASE_URL")
    dialog.get_by_label("Value", exact=True).fill("postgres://app:rotated@db/app")
    with expect_rpc(page, "SetSecrets", lambda body: "DATABASE_URL" in body["values"]):
        dialog.get_by_role("button", name="Update", exact=True).click()
    expect(row).to_contain_text("v2")

    page.get_by_role("button", name="Import .env", exact=True).click()
    dialog = page.get_by_role("dialog", name="Import .env into production")
    text = dialog.get_by_role("textbox", name=".env contents")
    text.fill("# billing\nSTRIPE_KEY=sk_test\nDATABASE_URL=postgres://app:third@db/app")
    with expect_rpc(
        page,
        "SetSecrets",
        lambda body: sorted(body["values"]) == ["DATABASE_URL", "STRIPE_KEY"],
    ):
        dialog.get_by_role("button", name="Import 2", exact=True).click()
    expect(row).to_contain_text("v3")
    expect(page.get_by_role("row").filter(has_text="STRIPE_KEY")).to_contain_text("v1")

    row.get_by_role("button", name="Actions for DATABASE_URL", exact=True).click()
    blocked = page.get_by_role("menuitem", name=re.compile(r"^Delete"))
    expect(blocked).to_be_disabled()
    expect(blocked).to_contain_text(
        f"Read by {name}. Remove the reference and redeploy first."
    )
    call(
        state,
        secrets_service + "SetSecrets",
        {"environmentId": production, "values": {"STRIPE_KEY": "sk_rotated"}},
    )
    with expect_rpc(
        page, "ListSecrets", lambda body: body.get("environmentId") == production
    ):
        page.evaluate(
            "document.dispatchEvent(new Event('visibilitychange', { bubbles: true }))"
        )
    expect(page.get_by_role("row").filter(has_text="STRIPE_KEY")).to_contain_text("v2")
    expect(blocked).to_be_visible()
    page.keyboard.press("Escape")
    sql(
        state,
        f"UPDATE deployments SET secret_env='{{}}'::jsonb WHERE resource_id='{resource}';",
    )
    page.reload()
    row.get_by_role("button", name="Actions for DATABASE_URL", exact=True).click()
    page.get_by_role("menuitem", name="Delete", exact=True).click()
    confirm = page.get_by_role("alertdialog", name="Delete DATABASE_URL?")
    with expect_rpc(
        page, "DeleteSecrets", lambda body: body.get("names") == ["DATABASE_URL"]
    ):
        confirm.get_by_role("button", name="Delete", exact=True).click()
    expect(row).to_have_count(0)
    listed = call(state, secrets_service + "ListSecrets", {"environmentId": production})
    assert [s["name"] for s in listed["secrets"]] == ["STRIPE_KEY"], listed

    assert not errors, errors
    context.close()
print("PASS: secrets")

# Restore the scenario before seeding the variable-output journey.
call(
    state,
    secrets_service + "DeleteSecrets",
    {"environmentId": production, "names": ["STRIPE_KEY"]},
)
call(state, "loco.resource.v1.ResourceService/DeleteResource", {"resourceId": resource})

name = "vars-" + uuid.uuid4().hex[:8]
resource = evidence.seed_resources(
    state,
    [
        {
            "workspace": "acme/shared",
            "name": name,
            "deployments": [
                {
                    "environment": "production",
                    "status": "running",
                    "placements": {"us-ca-1": {"ready_replicas": 1}},
                    "spec": {
                        "observability": {"injectOtel": True},
                        "build": {
                            "type": "image",
                            "image": "registry.example.com/app:1",
                        },
                        "port": 8080,
                        "env": {
                            "LOG_LEVEL": "info",
                            "SESSION_KEY": "${{ secrets.SESSION_KEY }}",
                        },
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
    ],
)[f"acme/shared/{name}"]


call(
    state,
    "loco.secret.v1.SecretService/SetSecrets",
    {"environmentId": production, "values": {"SESSION_KEY": "fixture-session"}},
)


def regional(region, mode):
    return {
        "environment": "production",
        "status": "running",
        "spec": {
            "observability": {"injectOtel": True},
            "build": {"type": "image", "image": "registry.example.com/app:1"},
            "port": 8080,
            "env": {"MODE": mode},
            "regions": {
                region: {
                    "cpu": "100m",
                    "memory": "128Mi",
                    "minReplicas": 1,
                    "maxReplicas": 1,
                }
            },
        },
    }


split_name = "split-" + uuid.uuid4().hex[:8]
split = evidence.seed_resources(
    state,
    [
        {
            "workspace": "acme/shared",
            "name": split_name,
            "deployments": [
                regional("us-ca-1", "east"),
                regional("us-va-1", "west"),
            ],
        }
    ],
)[f"acme/shared/{split_name}"]
base = state["ui_url"] + f"/org/{org}/wks/{workspace}/resource/{resource}"

with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    page.goto(base + "?env=production&tab=settings")
    variables = page.locator("#set-env")
    expect(
        variables.get_by_text(
            f"Other resources in this environment can use these to reach {name}.",
            exact=True,
        )
    ).to_be_visible()
    copy_url = variables.get_by_role(
        "button", name=f"Copy ${{{{ {name}.PRIVATE_URL }}}}", exact=True
    )
    expect(copy_url).to_be_visible()
    copy_url.click()
    assert copied_text(page) == f"${{{{ {name}.PRIVATE_URL }}}}"
    variables.get_by_role(
        "button", name="Use PRIVATE_URL in another resource", exact=True
    ).click()
    use_in = page.get_by_role("menu")
    expect(use_in.get_by_role("menuitem", name=split_name, exact=True)).to_be_visible()
    page.keyboard.press("Escape")
    expect(use_in).to_have_count(0)

    variables.get_by_role("button", name="Add", exact=True).click()
    variables.get_by_role("button", name="Add reference", exact=True).last.click()
    picker = page.get_by_role("dialog", name="Add a reference")
    picker.get_by_placeholder("Search secrets and resources").fill(
        f"{split_name}.private_url"
    )
    picker.get_by_role(
        "option", name=re.compile(rf"^{split_name}\.PRIVATE_URL")
    ).click()
    expect(
        variables.get_by_text(f"→ http://{split_name}:8080", exact=True)
    ).to_be_visible()
    page.goto(
        state["ui_url"]
        + f"/org/{org}/wks/{workspace}/resource/{split}?env=production&tab=settings"
    )
    expect(
        page.locator("#set-env").get_by_text(
            "us-ca-1 and us-va-1 run different variables. This list shows one of them; "
            "saving applies it to every region.",
            exact=True,
        )
    ).to_be_visible()
    page.goto(base + "?env=production&tab=settings")
    expect(variables.get_by_label("Value of LOG_LEVEL", exact=True)).to_have_value(
        "info"
    )
    expect(variables.get_by_text("run different variables", exact=False)).to_have_count(
        0
    )
    assert not errors, errors
    context.close()
print("PASS: variables")
