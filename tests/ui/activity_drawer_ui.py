import argparse
import re
from pathlib import Path

from harness import evidence, expect_rpc, load_state, open_page, repo, session, sql
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Test the Activity drawer: paging through deployments, degraded and recovered events, and deploy toasts"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/activity-drawer"))
args = parser.parse_args()
state = load_state(
    args, "activity_drawer_ui", "tests/ui/fixtures/activity-drawer/scenario.json"
)
org = state["orgs"]["acme"]["id"]
workspace = state["workspaces"]["acme/shared"]
resource = state["resources"]["acme/shared/svc-1"]
other = state["resources"]["acme/shared/svc-2"]
old = state["resources"]["acme/shared/svc-3"]
environment = sql(
    state,
    f"SELECT id FROM environments WHERE workspace_id='{workspace}' AND slug='production'",
)
sql(
    state,
    f"""INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,subject_type,request_id,reason,data,occurred_at)
SELECT kind,'{org}','{workspace}','{resource}','{environment}','agent','resource','req-activity-drawer','out_of_memory',
jsonb_build_object('region','us-ca-1','environmentId','{environment}'),NOW()-n*INTERVAL '1 minute'
FROM (VALUES(1,'resource.recovered'),(2,'resource.degraded')) AS records(n,kind);""",
)
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    # Popups tell of events saved after the page's first read of them.
    with expect_rpc(
        page, "ListEvents", lambda body: bool(body.get("includeFollowCursor"))
    ):
        page.goto(
            f"{state['ui_url']}/org/{org}/wks/{workspace}/resources?env=production"
        )
    activity = page.get_by_role("button", name=re.compile(r"^Workspace activity, "))
    expect(page.get_by_role("link", name="svc-1", exact=True).first).to_be_visible()
    # A deployment event while the drawer is closed toasts what changed, with a link to the resource.
    sql(
        state,
        f"""UPDATE deployment_requests SET created_at=NOW(),updated_at=NOW() WHERE id=(SELECT id FROM deployments WHERE resource_id='{resource}' ORDER BY created_at DESC LIMIT 1);
INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,subject_type,request_id,data,occurred_at)
VALUES('deployment.ready','{org}','{workspace}','{resource}','{environment}','agent','deployment','req-activity-toast',
jsonb_build_object('environmentId','{environment}'),NOW());""",
    )
    toast = page.locator("[data-sonner-toast]").filter(
        has_text="svc-1 is live on fixture"
    )
    expect(toast).to_be_visible(timeout=15000)
    toast.get_by_role("button", name="View", exact=True).click()
    expect(page).to_have_url(re.compile(rf"/resource/{resource}"))
    expect(toast).to_have_count(0)
    activity.click()
    drawer = page.get_by_role("dialog", name="Workspace activity", exact=True)
    expect(drawer.get_by_text("Degraded in us-ca-1", exact=True)).to_be_visible()
    expect(drawer.get_by_text("Recovered in us-ca-1", exact=True)).to_be_visible()
    page.get_by_role("button", name="Close workspace activity", exact=True).click()
    # A deploy that started before the page loaded and fails after it still toasts, until dismissed.
    sql(
        state,
        f"""UPDATE placements SET status='failed',completed_at=NOW() WHERE resource_id='{other}'; UPDATE deployment_requests SET updated_at=NOW() WHERE resource_id='{other}';
INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,producer_type,subject_type,request_id,data,occurred_at)
VALUES('deployment.failed','{org}','{workspace}','{other}','{environment}','agent','deployment','req-activity-failed',
jsonb_build_object('environmentId','{environment}'),NOW());""",
    )
    failed = page.locator("[data-sonner-toast]").filter(has_text="svc-2 deploy failed")
    expect(failed).to_be_visible(timeout=15000)
    # A deployment created an hour before the page loaded that runs out of memory toasts from its degraded event.
    sql(
        state,
        f"""UPDATE deployment_requests SET created_at=NOW()-INTERVAL '1 hour',updated_at=NOW()-INTERVAL '1 hour' WHERE resource_id='{old}';
INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,deployment_id,producer_type,subject_type,request_id,reason,message,data,occurred_at)
SELECT 'resource.degraded','{org}','{workspace}','{old}','{environment}',id,'agent','resource','req-activity-degraded','out_of_memory','The service ran out of memory.',
jsonb_build_object('region','us-ca-1','environmentId','{environment}'),NOW()
FROM deployments WHERE resource_id='{old}' ORDER BY created_at DESC LIMIT 1;""",
    )
    degraded = page.locator("[data-sonner-toast]").filter(
        has_text="svc-3: out of memory"
    )
    expect(degraded).to_contain_text("The service ran out of memory.", timeout=15000)
    assert not errors, errors
    context.close()

# The stored region status time must reach the alert through the real API.
REGION = "us-ca-1"
with session(out) as browser:
    cluster = evidence.seed_cluster(state, REGION)
    resource = evidence.seed_resources(
        state,
        [
            {
                "workspace": "acme/shared",
                "name": "alerts-ui",
                "deployments": [
                    {
                        "environment": "production",
                        "placements": {
                            REGION: {"cluster": cluster, "ready_replicas": 1}
                        },
                        "spec": {
                            "platform": "linux/amd64",
                            "observability": {"injectOtel": True, "traceSampling": 100},
                            "build": {
                                "type": "image",
                                "image": "registry.example.test/alerts:v1",
                            },
                            "port": 8080,
                            "regions": {
                                REGION: {
                                    "cpu": "500m",
                                    "memory": "256Mi",
                                    "minReplicas": 2,
                                    "maxReplicas": 2,
                                }
                            },
                        },
                    }
                ],
            }
        ],
    )["acme/shared/alerts-ui"]
    sql(
        state,
        "UPDATE placements SET region_transition_to='RESOURCE_STATUS_DEGRADED', "
        f"region_transition_at=NOW()-INTERVAL '3 hours', status_updated_at=NOW() WHERE resource_id='{resource}';",
    )
    context, page, errors = open_page(browser, state=state)
    page.goto(f"{state['ui_url']}/org/{org}/wks/{workspace}?env=production")
    page.get_by_role("button", name=re.compile(r"^Workspace activity, ")).click()
    drawer = page.get_by_role("dialog", name="Workspace activity", exact=True)
    card = (
        drawer.get_by_role("listitem")
        .filter(has_text="alerts-ui")
        .filter(has_text="started 3h ago")
    )
    expect(card.get_by_text("Degraded", exact=True)).to_be_visible()
    expect(card.get_by_text("started 3h ago", exact=True)).to_be_visible()
    expect(card.get_by_text(REGION, exact=True)).to_be_visible()
    assert not errors, errors
    context.close()
print("PASS: activity drawer and stored alert timestamp")
