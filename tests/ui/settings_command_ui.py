import argparse
import json
from pathlib import Path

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
    description="Set, show and clear a service's start command and arguments in Settings"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/settings-command"))
args = parser.parse_args()
state = load_state(
    args, "settings-command", "tests/ui/fixtures/deployment-history/scenario.json"
)
workspace = state["workspaces"]["acme/shared"]
org = state["orgs"]["acme"]["id"]
config = call(state, "loco.config.v1.ConfigService/GetConfig", {})
defaults = config["serviceDefaults"]
cron_defaults = config["cronDefaults"]
region = "us-ca-1"
cluster = evidence.seed_cluster(state, region)
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
name = "command-echo"
resource = evidence.seed_resources(
    state,
    [
        {
            "workspace": "acme/shared",
            "name": name,
            "deployments": [
                {
                    "environment": "production",
                    "placements": {region: {"cluster": cluster}},
                    "spec": {
                        "platform": "linux/amd64",
                        "build": {
                            "type": "image",
                            "image": "registry.example.com/echo:1",
                            "entrypoint": ["/stored/start"],
                            "cmd": ["--name=hello world", "--port=8080"],
                        },
                        "regions": {
                            region: {
                                "cpu": "100m",
                                "memory": "128Mi",
                                "minReplicas": 1,
                                "maxReplicas": 1,
                            }
                        },
                        "port": 8080,
                        "args": ["-text=old"],
                        "observability": defaults["observability"],
                    },
                }
            ],
        }
    ],
)[f"acme/shared/{name}"]

environment = sql(
    state,
    f"SELECT environment_id FROM resource_environments WHERE resource_id='{resource}';",
)
cron = call(
    state,
    "loco.resource.v1.ResourceService/CreateResource",
    {
        "workspaceId": workspace,
        "environmentId": environment,
        "name": "command-cron",
        "type": "RESOURCE_TYPE_CRON",
        "spec": {
            "cron": {
                "schedule": "0 3 * * *",
                "timeoutSeconds": cron_defaults["timeoutSeconds"],
                "retries": cron_defaults.get("retries", 0),
                "observability": cron_defaults["observability"],
                "regions": {
                    region: {"enabled": True, "cpu": "100m", "memory": "128Mi"}
                },
            }
        },
    },
)["resourceId"]
cron_spec = evidence.sql_literal(
    json.dumps(
        {
            "build": {
                "type": "image",
                "image": "registry.example.com/backup:1",
                "entrypoint": ["/stored/start"],
                "cmd": ["--name=hello world", "--port=8080"],
            },
            "platform": "linux/amd64",
            "schedule": "0 3 * * *",
            "timeoutSeconds": cron_defaults["timeoutSeconds"],
            "retries": cron_defaults.get("retries", 0),
            "observability": cron_defaults["observability"],
            "regions": {region: {"cpu": "100m", "memory": "128Mi"}},
        }
    )
)
sql(
    state,
    f"INSERT INTO deployments(resource_id,environment_id,status,spec,spec_version,trigger,requested_by_audit_id) "
    f"SELECT '{cron}',environment_id,'running',{cron_spec},1,'deploy',requested_by_audit_id FROM deployments WHERE resource_id='{resource}' LIMIT 1;",
)


def stored_spec():
    return json.loads(
        sql(
            state,
            f"SELECT spec FROM deployments WHERE id IN (SELECT deployment_id FROM live_deployment_placements WHERE resource_id='{resource}');",
        )
    )


digest = "sha256:" + "a" * 64

with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    sent = []
    cron_sent = []
    image_checks = []

    # Registry metadata is replayed; these assertions cover rendering and submitted overrides.
    def resolve_image(route):
        body = route.request.post_data_json
        image_checks.append(body)
        image = body["image"].split("@")[0]
        result = {"image": image + "@" + digest}
        if not image.endswith(":3"):
            result.update(
                entrypoint=["/edited/start"], cmd=["--name=hello world", "--port=8080"]
            )
        route.fulfill(json=result)

    context.route("**/loco.deployment.v1.DeploymentService/ResolveImage", resolve_image)

    def create_deployment(route):
        body = route.request.post_data_json
        if "cron" in body["spec"]:
            cron_sent.append(body["spec"]["cron"])
            deployment = sql(
                state, f"SELECT id FROM deployments WHERE resource_id='{cron}' LIMIT 1;"
            )
            route.fulfill(json={"deploymentId": deployment})
            return
        sent.append(body["spec"]["service"])
        build = body["spec"]["service"]["build"]
        if "@" not in build["image"]:
            build["image"] += "@" + digest
        if "entrypoint" not in build:
            build["entrypoint"] = ["/edited/start"]
            build["cmd"] = ["--name=hello world", "--port=8080"]
        # Stores the requested spec as the active snapshot; the fixture image has no registry.
        runtime = evidence.sql_literal(json.dumps(body["spec"]["service"]))
        deployment = sql(
            state,
            f"UPDATE deployments SET spec={runtime},status='deploying',completed_at=NULL,updated_at=NOW() WHERE id IN (SELECT deployment_id FROM live_deployment_placements WHERE resource_id='{resource}') RETURNING id;",
        )
        sql(
            state,
            f"UPDATE deployment_placements SET status='deploying',completed_at=NULL WHERE deployment_id='{deployment}';",
        )
        route.fulfill(json={"deploymentId": deployment})

    context.route(
        "**/loco.deployment.v1.DeploymentService/CreateDeployment", create_deployment
    )
    settings = (
        state["ui_url"]
        + f"/org/{org}/wks/{workspace}/resource/{resource}?env=production&tab=settings"
    )
    page.goto(settings)
    section = page.locator("#set-command")
    command = section.get_by_role("textbox", name="Command", exact=True)
    arguments = section.get_by_role("textbox", name="Arguments", exact=True)
    expect(command).to_have_value("")
    expect(command).to_have_attribute("placeholder", "/stored/start")
    expect(arguments).to_have_value("-text=old")
    expect(arguments).to_have_attribute(
        "placeholder", "--name=hello world\n--port=8080"
    )
    expect(page.get_by_role("button", name="Discard", exact=True)).to_have_count(0)
    assert not image_checks, image_checks

    def save():
        with expect_rpc(
            page, "CreateDeployment", lambda body: body.get("resourceId") == resource
        ) as completed:
            page.get_by_role("button", name="Save & redeploy", exact=True).click()
        assert completed.value.ok, completed.value.text()
        expect(page.get_by_role("button", name="Discard", exact=True)).to_have_count(0)
        # The new deployment shows on the overview, as the design's deploy card does.
        page.get_by_role("button", name="Overview", exact=True).click()
        expect(page.get_by_role("region", name="Deploying", exact=True)).to_be_visible()
        page.get_by_role("button", name="Resource settings", exact=True).click()
        expect(section).to_be_visible()
        sql(
            state,
            f"UPDATE deployment_placements SET status='running' WHERE deployment_id IN "
            f"(SELECT deployment_id FROM live_deployment_placements WHERE resource_id='{resource}'); "
            f"UPDATE deployments SET status='running' WHERE id IN (SELECT deployment_id FROM live_deployment_placements WHERE resource_id='{resource}');",
        )

    command.fill("/http-echo")
    expect(arguments).to_have_attribute("placeholder", "No arguments")
    expect(section).not_to_contain_text("Replaces the image CMD")
    arguments.fill("-listen=:8080\n\n-text=hello, world\n")
    expect(page.get_by_text("2 unsaved changes", exact=True)).to_be_visible()
    save()
    assert sent[-1]["command"] == ["/http-echo"], sent[-1]
    assert sent[-1]["args"] == ["-listen=:8080", "-text=hello, world"], sent[-1]

    page.reload()
    expect(command).to_have_value("/http-echo")
    expect(arguments).to_have_value("-listen=:8080\n-text=hello, world")

    arguments.fill("\n")
    expect(page.get_by_text("1 unsaved change", exact=True)).to_be_visible()
    arguments.fill("-listen=:8080\n-text=hello, world")
    expect(page.get_by_role("button", name="Discard", exact=True)).to_have_count(0)

    page.goto(
        state["ui_url"]
        + f"/org/{org}/wks/{workspace}/resource/{resource}?env=production"
    )
    page.get_by_role("button", name="More actions", exact=True).click()
    page.get_by_role("menuitem", name="View spec", exact=True).click()
    dialog = page.get_by_role("dialog")
    expect(dialog).to_contain_text("- /http-echo")
    expect(dialog).to_contain_text('- "-listen=:8080"')
    expect(dialog).to_contain_text('- "-text=hello, world"')
    page.keyboard.press("Escape")

    page.goto(settings)
    command.fill("")
    arguments.fill("")
    save()
    assert "command" not in sent[-1] and "args" not in sent[-1], sent[-1]
    spec = stored_spec()
    assert "command" not in spec and "args" not in spec, spec
    page.reload()
    expect(command).to_have_value("")
    expect(arguments).to_have_value("")

    image = page.locator("#set-image")
    tag = image.get_by_role("textbox", name="Tag or digest", exact=True)
    expect(tag).to_have_value("1")
    expect(image).to_contain_text(f"Pinned to {digest}")
    tag.fill("2")
    expect(image).not_to_contain_text("Pinned to")
    save()
    assert sent[-1]["build"]["image"] == f"registry.example.com/echo:2@{digest}", sent
    page.reload()
    expect(tag).to_have_value("2")
    expect(image).to_contain_text(f"Pinned to {digest}")
    expect(command).to_have_attribute("placeholder", "/edited/start")
    tag.fill("3")
    expect(command).to_have_attribute("placeholder", "Uses the image's ENTRYPOINT")
    expect(arguments).to_have_attribute("placeholder", "Uses the image's CMD")
    page.get_by_role("button", name="Discard", exact=True).click()
    expect(command).to_have_attribute("placeholder", "/edited/start")

    page.goto(
        state["ui_url"]
        + f"/org/{org}/wks/{workspace}/resource/{cron}?env=production&tab=settings"
    )
    cron_command = page.get_by_role("textbox", name="Command", exact=True)
    cron_args = page.get_by_role("textbox", name="Arguments", exact=True)
    expect(cron_command).to_have_attribute("placeholder", "/stored/start")
    expect(cron_args).to_have_attribute(
        "placeholder", "--name=hello world\n--port=8080"
    )
    expect(cron_command).to_have_value("")
    expect(cron_args).to_have_value("")
    expect(page.get_by_role("button", name="Discard", exact=True)).to_have_count(0)
    before_edit_checks = len(image_checks)
    cron_command.fill("/custom")
    expect(cron_command).to_have_value("/custom")
    expect(cron_args).to_have_attribute("placeholder", "No arguments")
    page.get_by_role("button", name="Discard", exact=True).click()
    expect(cron_command).to_have_value("")
    assert len(image_checks) == before_edit_checks, image_checks
    edited_image = "registry.example.com/backup:2"
    with expect_rpc(
        page, "ResolveImage", lambda body: body.get("image") == edited_image
    ):
        page.locator("#set-image").get_by_role(
            "textbox", name="Tag or digest", exact=True
        ).fill("2")
    with expect_rpc(
        page, "CreateDeployment", lambda body: body.get("resourceId") == cron
    ):
        page.get_by_role("button", name="Save", exact=True).click()
    expect(page.get_by_role("button", name="Discard", exact=True)).to_have_count(0)
    checks = [check for check in image_checks if check["image"] == edited_image]
    assert len(checks) == 1 and checks[0]["workspaceId"] == workspace, checks
    assert cron_sent[-1]["build"]["image"] == edited_image + "@" + digest, cron_sent
    assert "command" not in cron_sent[-1] and "args" not in cron_sent[-1], cron_sent
    assert not errors, errors
    context.close()
print("Settings command suite passed")
