"""Read-only check that a verify instance is worth driving: lease held, build matches HEAD, API ready, UI serving."""

import argparse
import json
import subprocess
import sys
import urllib.request
from pathlib import Path

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--state", required=True)
args = parser.parse_args()

state = json.loads(Path(args.state).read_text())
head = subprocess.run(
    ["git", "rev-parse", "HEAD"], capture_output=True, text=True, check=True
).stdout.strip()
checks = []


def check(name, ok, detail):
    checks.append(ok)
    print(f"{'ok  ' if ok else 'FAIL'} {name}: {detail}")


def status(url):
    try:
        with urllib.request.urlopen(url, timeout=3) as response:
            return response.status
    except Exception as err:
        return str(err)


check("lease", Path(state["root"]).is_dir(), state["root"])
check(
    "build", state["commit"] == head, f"instance {state['commit'][:9]}, HEAD {head[:9]}"
)
ready = status(f"{state['api_url']}/readyz")
check("api", ready == 200, f"{state['api_url']}/readyz -> {ready}")
ui = status(state["ui_url"])
check("ui", ui == 200, f"{state['ui_url']} -> {ui}")
check("users", bool(state.get("users")), ", ".join(state.get("users", {})))
sys.exit(0 if all(checks) else 1)
