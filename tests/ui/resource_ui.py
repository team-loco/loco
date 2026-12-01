import argparse
import collections
import re
import uuid
from pathlib import Path

from harness import evidence, expect_rpc, load_state, open_page, repo, session
from playwright.sync_api import expect

parser = argparse.ArgumentParser(
    description="Check resource journeys through the real API"
)
parser.add_argument("--state")
parser.add_argument("--keep", action="store_true")
parser.add_argument("--out", default=str(repo / "tests/ui/out/resource"))
args = parser.parse_args()
out = Path(args.out)
out.mkdir(parents=True, exist_ok=True)
state = load_state(
    args, "resource", "tests/ui/fixtures/deployment-history/scenario.json"
)
workspace = state["workspaces"]["acme/shared"]
org = state["orgs"]["acme"]["id"]
name = "load-" + uuid.uuid4().hex[:8]
resource = evidence.seed_resources(
    state,
    [
        {
            "workspace": "acme/shared",
            "name": name,
            "deployments": [
                {
                    "environment": "production",
                    "age": "1 hour",
                    "placements": {"us-ca-1": {}},
                    "spec": {
                        "platform": "linux/amd64",
                        "observability": {"injectOtel": True},
                        "build": {
                            "type": "image",
                            "image": "registry.example.com/shop:latest",
                        },
                        "port": 8080,
                        "regions": {
                            "us-ca-1": {
                                "cpu": "500m",
                                "memory": "512Mi",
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

RPC = re.compile(r"/loco\.\w+\.v1\.\w+/(\w+)(?:\?|$)")
ONCE = (
    "GetConfig",
    "GetScopes",
    "ListUserOrgs",
    "ListOrgWorkspaces",
    "ListEnvironments",
    "GetOrg",
    "GetResource",
    "ListWorkspaceResources",
    "GetDeployment",
)
url = state["ui_url"] + f"/org/{org}/wks/{workspace}/resource/{resource}?env=production"
with session(out) as browser:
    context, page, errors = open_page(browser, state=state)
    calls = []
    methods = {}

    def record(request):
        rpc = RPC.search(request.url)
        if rpc:
            calls.append((rpc.group(1), request.post_data or ""))
            methods[rpc.group(1)] = request.method

    page.on("request", record)
    with expect_rpc(page, "GetDeployment", lambda body: True):
        page.goto(url)
    expect(page.get_by_role("region", name="Metrics", exact=True)).to_be_visible()
    page.wait_for_timeout(3000)
    counts = collections.Counter(calls)
    repeated = {call[0]: n for call, n in counts.items() if n > 1}
    assert not repeated, repeated
    assert collections.Counter(c[0] for c in calls)["WatchDeployment"] == 1, calls
    for method in ONCE:
        assert any(c[0] == method for c in calls), (method, calls)
    assert methods["GetConfig"] == "GET", methods
    assert {m for name, m in methods.items() if name != "GetConfig"} == {"POST"}, (
        methods
    )
    assert not errors, errors
    context.close()

print("PASS: production resource transport", flush=True)
