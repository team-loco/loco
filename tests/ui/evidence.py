# /// script
# requires-python = ">=3.15,<3.16"
# dependencies = ["playwright==1.66.1"]
# ///
import argparse
import base64
import concurrent.futures
import contextlib
import fcntl
import hashlib
import http.client
import http.server
import importlib.metadata
import json
import os
import re
import select
import shutil
import signal
import socket
import subprocess
import sys
import tarfile
import threading
import time
import tomllib
import urllib.error
import urllib.parse
import urllib.request
import uuid
from pathlib import Path

LABEL = "loco-ui-evidence"
HOST = "127.0.0.1"
UI_BACKLOG = 128
# The checkout of this script, whose tools/testres owns every run's resources and ports.
TOOLS_ROOT = Path(__file__).resolve().parents[2]
# A run nobody has used for this long is a leak: its agent died or never ran `down`.
LEASE_S = 2 * 60 * 60
DB_USER = "evidence"
DB_PASSWORD = "evidence"
DB_NAME = "evidence"
SESSION_PREFIX = "loco_s_"
SESSION_COOKIE = "loco_session"
REFRESH_COOKIE = "loco_refresh"
THEMES = ("light", "dark")
DESKTOP = {"width": 1280, "height": 800}
NARROW = {"width": 390, "height": 844}
SCALE = 2
SESSION_TTL = "1 day"
READY_TIMEOUT_S = 120
POSTGRES_READY_TIMEOUT_S = 300
STEP_TIMEOUT_MS = 15000
# A shared browser that does not answer a connection within these is frozen.
BROWSER_CHECK_TIMEOUT_MS = 5000
BROWSER_CONNECT_TIMEOUT_MS = 15000
SETTLE_TIMEOUT_MS = 10000
APP_LOADER = '[data-slot="app-loader"], [data-slot="page-loader"]'
LOG_TAIL_LINES = 40
DISCOVERY_PATH = "/dex/.well-known/openid-configuration"
AUTHORIZATION_PATH = "/dex/auth"
# The stand-in issuer's sign-in page, where the dashboard sends a signed-out visitor.
SIGN_IN_PAGE = "<!doctype html><title>Sign in</title><h1>Sign in</h1>\n"
USER_SCOPES = ("read", "write", "admin")
SYSTEM_ENTITY_ID = "00000000-0000-0000-0000-000000000000"
RUNTIME_CONFIG_PATH = "/runtime-config.js"
# An OpenBao address every run uses in place of the shared one when set.
OPENBAO_ENV = "UI_EVIDENCE_OPENBAO"
# The build a run of HEAD uses, as `build` prints it; `mise run test:ui` sets it.
BUILD_ENV = "UI_EVIDENCE_BUILD"
# Each commit's API and UI build, which every checkout on the machine reuses.
BUILDS = (
    Path.home() / "Library" / "Caches"
    if sys.platform == "darwin"
    else Path(os.environ.get("XDG_CACHE_HOME") or Path.home() / ".cache")
) / "loco-ui-builds"
# Eviction keeps the builds of this many most recently used commits, and every build a live run uses.
BUILDS_KEPT = 8
# The files of a commit a run reads besides the build.
RUN_SOURCES = (
    "dev",
    "web/sws.toml",
    "tests/conformance/transit/compose.yaml",
    "charts/loco-control-plane/values.yaml",
    "charts/loco-control-plane/files/openbao-setup.sh",
)

RPC_CREATE_ORG = "loco.org.v1.OrgService/CreateOrg"
RPC_CREATE_WORKSPACE = "loco.workspace.v1.WorkspaceService/CreateWorkspace"
RPC_CREATE_MEMBER = "loco.workspace.v1.WorkspaceService/CreateMember"
OPENBAO_SERVICE = "openbao"
OPENBAO_SEED_SERVICE = "openbao-seed"
OPENBAO_CONTAINER_PORT = "8200"
# The files a seeded OpenBao depends on; runs whose files match share one.
OPENBAO_SOURCES = (
    "dev/compose.yaml",
    "dev/api.env",
    "dev/openbao/config.hcl",
    "tests/conformance/transit/compose.yaml",
    "charts/loco-control-plane/files/openbao-setup.sh",
)
# Every run's API holds a connection pool on the shared Postgres.
POSTGRES_MAX_CONNECTIONS = 1000


class EvidenceError(Exception):
    pass


class RPCError(EvidenceError):
    def __init__(self, path, code, message):
        super().__init__(f"{path}: {code}: {message}")
        self.code = code


def log(message):
    print(message, file=sys.stderr, flush=True)


def run(cmd, cwd=None, env=None, capture=False):
    log(f"$ {' '.join(cmd)}")
    if capture:
        result = subprocess.run(
            cmd,
            cwd=cwd,
            env=env,
            text=True,
            capture_output=True,
            stdin=subprocess.DEVNULL,
        )
    else:
        result = subprocess.run(
            cmd,
            cwd=cwd,
            env=env,
            text=True,
            stdout=sys.stderr,
            stdin=subprocess.DEVNULL,
        )
    if result.returncode != 0:
        detail = (result.stderr or result.stdout or "").strip() if capture else ""
        raise EvidenceError(
            f"command failed ({result.returncode}): {' '.join(cmd)}\n{detail}"
        )
    return result.stdout if capture else ""


def testres(*args):
    """Runs tools/testres, the registry of test leases every local harness shares."""
    return run(
        ["mise", "exec", "--", "go", "run", "./tools/testres", *map(str, args)],
        cwd=TOOLS_ROOT,
        capture=True,
    ).strip()


def session_token():
    raw = base64.urlsafe_b64encode(uuid.uuid4().bytes).rstrip(b"=").decode()
    return SESSION_PREFIX + raw


def token_hash(token):
    return hashlib.sha256(token.encode()).hexdigest()


def discovery_document(issuer):
    return {
        "issuer": issuer,
        "authorization_endpoint": f"{issuer}/auth",
        "token_endpoint": f"{issuer}/token",
        "jwks_uri": f"{issuer}/keys",
        "response_types_supported": ["code"],
        "subject_types_supported": ["public"],
        "id_token_signing_alg_values_supported": ["RS256"],
    }


def compose(source, project, env, *args, capture=False):
    files = [
        "-f",
        str(source / "dev" / "compose.yaml"),
        "-f",
        str(TOOLS_ROOT / "dev" / "compose.subnet.yaml"),
    ]
    return run(
        ["docker", "compose", *files, "-p", project, *args], env=env, capture=capture
    )


def openbao_env(source, env):
    values = source / "charts" / "loco-control-plane" / "values.yaml"
    image = run(
        ["mise", "exec", "--", "yq", ".openbao.image", str(values)], capture=True
    ).strip()
    return dict(env, OPENBAO_PORT=f"{HOST}:", OPENBAO_IMAGE=image)


def start_openbao(source, project, env):
    compose_env = openbao_env(source, env)
    image = compose_env["OPENBAO_IMAGE"]
    run(
        ["mise", "exec", "--", "go", "run", "./tools/pullimage", image],
        cwd=TOOLS_ROOT,
        env=env,
    )
    try:
        compose(
            source,
            project,
            compose_env,
            "up",
            "-d",
            "--wait",
            "--pull",
            "never",
            OPENBAO_SERVICE,
        )
        compose(
            source,
            project,
            compose_env,
            "run",
            "--rm",
            "--pull",
            "never",
            OPENBAO_SEED_SERVICE,
        )
        published = compose(
            source,
            project,
            compose_env,
            "port",
            OPENBAO_SERVICE,
            OPENBAO_CONTAINER_PORT,
            capture=True,
        )
        return f"http://{HOST}:{published.strip().rsplit(':', 1)[1]}"
    except EvidenceError:
        for arguments in (
            ("logs", "--no-color", OPENBAO_SERVICE),
            ("ps", "-a", "--format", "json"),
        ):
            try:
                log(compose(source, project, compose_env, *arguments, capture=True))
            except EvidenceError as error:
                log(str(error))
        try:
            containers = compose(
                source,
                project,
                compose_env,
                "ps",
                "-a",
                "-q",
                OPENBAO_SERVICE,
                capture=True,
            ).split()
            if containers:
                log(
                    run(
                        [
                            "docker",
                            "inspect",
                            "--format",
                            "{{json .State}} restart_count={{.RestartCount}}",
                            *containers,
                        ],
                        capture=True,
                    )
                )
        except EvidenceError as error:
            log(str(error))
        raise


def compose_postgres_image(compose_text):
    match = re.search(
        r"^  postgres:\n(?:    .*\n)*?    image: (\S+)", compose_text, re.MULTILINE
    )
    if match is None:
        raise EvidenceError("dev/compose.yaml has no postgres service image")
    return match.group(1)


def read_api_env(text):
    values = {}
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        key, value = line.split("=", 1)
        values[key] = value.strip("'\"")
    return values


def api_env(dev_env, ports, database, issuer):
    db_port, api_port, ui_port, unused = (
        ports[key] for key in ("db", "api", "ui", "unused")
    )
    env = dict(dev_env)
    env.update(
        {
            "APP_PORT": f":{api_port}",
            "DATABASE_URL": f"postgres://{DB_USER}:{DB_PASSWORD}@{HOST}:{db_port}/{database}?sslmode=disable",
            "LOCO_AGENT_HEARTBEAT_INTERVAL": f"{LEASE_S}s",
            "CORS_ALLOWED_ORIGINS": f"http://{HOST}:{ui_port}",
            "WEB_URL": f"http://{HOST}:{ui_port}",
            "PPROF_ADDR": "",
            "LOCO_IMAGE_RETENTION": "0",
            "LOCO_DEFAULT_REGION": "us-ca-1",
            "LOCO_SOURCE_BUCKET_ENDPOINT": f"http://{HOST}:{unused}",
            "LOCO_REGISTRY_URL": f"http://{HOST}:{unused}",
            "AUTH_ISSUERS": json.dumps(
                [
                    {
                        "issuer": issuer,
                        "audience": "loco",
                        "web": {"clientId": "loco", "scopes": "openid email profile"},
                    }
                ]
            ),
        }
    )
    env["DATABASE_LISTEN_URL"] = env["DATABASE_URL"]
    return env


def shot_filename(shot, side, theme, narrow):
    suffix = "-narrow" if narrow else ""
    return f"{shot}-{side}-{theme}{suffix}.png"


def parse_filename(name):
    match = re.fullmatch(r"(.+)-(before|after)-(light|dark)(-narrow)?\.png", name)
    if match is None:
        return None
    return match.group(1), match.group(2), match.group(3), match.group(4) is not None


PLACEHOLDER = re.compile(
    r"\{(org|workspace|resource|environment|now)((?:[:+-][^{}]*)?)\}"
)
NOW_OFFSET = re.compile(r"(?:([+-])(\d+)([smhd]))?(?::(s|ms))?")
UNIT_SECONDS = {"s": 1, "m": 60, "h": 3600, "d": 86400}


def placeholder_ids(state):
    return {
        "org": {name: org["id"] for name, org in state.get("orgs", {}).items()},
        "workspace": state.get("workspaces", {}),
        "resource": state.get("resources", {}),
        "environment": state.get("environments", {}),
    }


def fill_placeholders(value, ids, now):
    """Fills placeholders in every string of value; a string that is one :s or :ms time becomes a number."""
    if isinstance(value, dict):
        return {key: fill_placeholders(v, ids, now) for key, v in value.items()}
    if isinstance(value, list):
        return [fill_placeholders(v, ids, now) for v in value]
    if not isinstance(value, str):
        return value

    def resolve(match):
        kind, rest = match.groups()
        if kind != "now":
            if not rest.startswith(":") or rest[1:] not in ids[kind]:
                raise EvidenceError(
                    f"placeholder {match.group(0)} names no seeded {kind}"
                )
            return ids[kind][rest[1:]]
        offset = NOW_OFFSET.fullmatch(rest)
        if offset is None:
            raise EvidenceError(f"placeholder {match.group(0)} is malformed")
        sign, amount, unit, form = offset.groups()
        at = int(now)
        if amount is not None:
            at += (1 if sign == "+" else -1) * int(amount) * UNIT_SECONDS[unit]
        if form == "s":
            return str(at)
        if form == "ms":
            return str(at * 1000)
        return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(at))

    whole = PLACEHOLDER.fullmatch(value)
    if whole and whole.group(1) == "now" and whole.group(2).endswith((":s", ":ms")):
        return int(resolve(whole))
    return PLACEHOLDER.sub(resolve, value)


def validate_responses(owner, responses):
    if not isinstance(responses, list):
        raise EvidenceError(f"{owner}: respond must be a list")
    for response in responses:
        if (
            not isinstance(response, dict)
            or not isinstance(response.get("url"), str)
            or not response["url"].strip()
            or "json" not in response
            or not isinstance(response.get("status", 200), int)
            or not isinstance(response.get("match", {}), dict)
            or set(response) - {"url", "status", "json", "headers", "match"}
        ):
            raise EvidenceError(
                f"{owner}: each respond entry is {{url, json, status?, headers?, match?}}"
            )


def validate_spec(spec):
    """Returns the spec's shots, each with the spec-level respond entries after its own."""
    shots = spec.get("shots")
    if not isinstance(shots, list) or not shots:
        raise EvidenceError("spec needs a non-empty shots list")
    shared = spec.get("respond", [])
    validate_responses("spec", shared)
    names = set()
    for shot in shots:
        name = shot.get("name", "")
        if not re.fullmatch(r"[a-z0-9][a-z0-9-]*", name):
            raise EvidenceError(
                f"shot name {name!r} must be lowercase letters, digits and dashes"
            )
        if name in names:
            raise EvidenceError(f"shot name {name!r} is used twice")
        names.add(name)
        if not shot.get("path", "").startswith("/"):
            raise EvidenceError(f"shot {name} needs a path starting with /")
        if "user" in shot and (
            not isinstance(shot["user"], str) or not shot["user"].strip()
        ):
            raise EvidenceError(f"shot {name}: user must name a scenario user")
        selector = shot.get("ready_selector")
        if not isinstance(selector, str) or not selector.strip():
            raise EvidenceError(
                f"shot {name}: ready_selector must name an element shown once the page is ready"
            )
        for field in ("exclude_animations", "permissions"):
            if field in shot and (
                not isinstance(shot[field], list)
                or any(
                    not isinstance(value, str) or not value.strip()
                    for value in shot[field]
                )
            ):
                raise EvidenceError(
                    f"shot {name}: {field} must be a list of non-empty strings"
                )
        if "hold_requests" in shot:
            patterns = shot["hold_requests"]
            if (
                not isinstance(patterns, list)
                or not patterns
                or any(
                    not isinstance(pattern, str) or not pattern.strip()
                    for pattern in patterns
                )
            ):
                raise EvidenceError(
                    f"shot {name}: hold_requests must be a non-empty list of URL patterns"
                )
        themes = shot.get("themes", THEMES)
        if (
            not isinstance(themes, (list, tuple))
            or not themes
            or any(theme not in THEMES for theme in themes)
        ):
            raise EvidenceError(
                f"shot {name}: themes must be a non-empty list of {', '.join(THEMES)}"
            )
        for field in ("before", "signedOut"):
            if field in shot and not isinstance(shot[field], bool):
                raise EvidenceError(f"shot {name}: {field} must be true or false")
        if "color" in shot and not isinstance(shot["color"], str):
            raise EvidenceError(f"shot {name}: color must be a colour theme id")
        if "root_font" in shot and (
            not isinstance(shot["root_font"], int) or shot["root_font"] <= 0
        ):
            raise EvidenceError(f"shot {name}: root_font must be a font size in pixels")
        crop = shot.get("crop", "viewport")
        valid_crop = crop in ("viewport", "full") or (
            isinstance(crop, dict) and (("selector" in crop) != ("clip" in crop))
        )
        if not valid_crop:
            raise EvidenceError(
                f"shot {name}: crop is viewport, full, {{selector, padding}} or {{clip}}"
            )
        validate_responses(f"shot {name}", shot.get("respond", []))
        for step in shot.get("steps", []):
            if len(step) != 1 or next(iter(step)) not in (
                "click",
                "hover",
                "wait",
                "type",
                "press",
                "drag",
            ):
                raise EvidenceError(
                    f"shot {name}: each step is {{click: selector}}, {{hover: selector}}, {{wait: selector}}, "
                    "{type: {selector, text}}, {press: {selector, key}} or {drag: {selector, from, to}}"
                )
            if "type" in step:
                value = step["type"]
                if (
                    not isinstance(value, dict)
                    or set(value) != {"selector", "text"}
                    or not isinstance(value["selector"], str)
                    or not value["selector"].strip()
                    or not isinstance(value["text"], str)
                ):
                    raise EvidenceError(
                        f"shot {name}: type needs a non-empty selector and string text"
                    )
            if "press" in step:
                value = step["press"]
                if (
                    not isinstance(value, dict)
                    or set(value) != {"selector", "key"}
                    or not isinstance(value["selector"], str)
                    or not value["selector"].strip()
                    or not isinstance(value["key"], str)
                    or not value["key"]
                ):
                    raise EvidenceError(
                        f"shot {name}: press needs a non-empty selector and key"
                    )
            if "drag" in step:
                value = step["drag"]

                def point(v):
                    return (
                        isinstance(v, list)
                        and len(v) == 2
                        and all(
                            isinstance(n, (int, float)) and not isinstance(n, bool)
                            for n in v
                        )
                    )

                if (
                    not isinstance(value, dict)
                    or set(value) != {"selector", "from", "to"}
                    or not isinstance(value["selector"], str)
                    or not value["selector"].strip()
                    or not point(value["from"])
                    or not point(value["to"])
                ):
                    raise EvidenceError(
                        f"shot {name}: drag needs a selector and from/to points as [x, y] fractions of its box"
                    )
    return [{**shot, "respond": [*shot.get("respond", []), *shared]} for shot in shots]


def connect_methods(ref=None):
    """Lists the `<package>.<Service>/<Method>` path of every RPC under proto/."""
    methods = set()
    if ref is None:
        texts = (p.read_text() for p in (TOOLS_ROOT / "proto").rglob("*.proto"))
    else:
        paths = run(
            ["git", "ls-tree", "-r", "--name-only", ref, "--", "proto/"],
            cwd=TOOLS_ROOT,
            capture=True,
        ).splitlines()
        texts = (
            subprocess.check_output(
                ["git", "show", f"{ref}:{p}"], cwd=TOOLS_ROOT, text=True
            )
            for p in paths
            if p.endswith(".proto")
        )
    for text in texts:
        package = re.search(r"^package ([\w.]+);", text, re.M)
        for service, body in re.findall(
            r"^service (\w+) \{(.*?)^\}", text, re.M | re.S
        ):
            for method in re.findall(r"^\s*rpc (\w+)\(", body, re.M):
                methods.add(f"{package.group(1)}.{service}/{method}")
    return methods


def scenario_ids(scenario):
    """Maps every placeholder key a scenario seeds to a stand-in ID."""
    workspaces = [
        f"{org['name']}/{workspace}"
        for org in scenario.get("orgs", [])
        for workspace in org.get("workspaces", [])
    ]
    return {
        "org": {org["name"]: "id" for org in scenario.get("orgs", [])},
        "workspace": dict.fromkeys(workspaces, "id"),
        "resource": {
            f"{r['workspace']}/{r['name']}": "id" for r in scenario.get("resources", [])
        },
        "environment": {f"{w}/production": "id" for w in workspaces},
    }


def check_spec(spec, scenario, methods):
    """Returns the mistakes in a shot spec and its scenario that would fail or mislead a capture."""
    try:
        shots = validate_spec(spec)
    except EvidenceError as err:
        return [str(err)]
    ids, errors = scenario_ids(scenario), []
    for resource in scenario.get("resources", []):
        try:
            fill_placeholders(resource.get("deployments", []), ids, 0)
        except EvidenceError as err:
            errors.append(f"scenario resource {resource['name']}: {err}")
    for index, event in enumerate(scenario.get("events", []), 1):
        if "resource" in event and event["resource"] not in ids["resource"]:
            errors.append(
                f"scenario event {index}: resource {event['resource']!r} is not seeded"
            )
        try:
            fill_placeholders(event, ids, 0)
        except EvidenceError as err:
            errors.append(f"scenario event {index}: {err}")
    for shot in shots:
        name = shot["name"]
        if "user" in shot and shot["user"] not in scenario.get("users", {}):
            errors.append(f"shot {name}: user {shot['user']!r} is not a scenario user")
        if "user" not in shot and not shot.get("signedOut"):
            errors.append(
                f'shot {name}: user is missing; set "signedOut": true for a signed-out page'
            )
        responses = shot.get("respond", [])
        patterns = [("respond", r["url"]) for r in responses]
        patterns += [("hold_requests", p) for p in shot.get("hold_requests", [])]
        for field, pattern in patterns:
            if (
                not pattern.startswith("**/")
                or pattern[3:].removesuffix("*") not in methods
            ):
                errors.append(
                    f"shot {name}: {field} {pattern!r} matches no RPC; "
                    "write **/<package>.<Service>/<Method>"
                )
        for index, response in enumerate(responses):
            match = response.get("match", {}).items()
            for later, other in enumerate(responses[index + 1 :], index + 2):
                if (
                    other["url"] == response["url"]
                    and match <= other.get("match", {}).items()
                ):
                    errors.append(
                        f"shot {name}: respond entry {index + 1} for {response['url']} answers "
                        f"every request entry {later} matches; list the narrower entry first"
                    )
        for field in ("path", "respond"):
            try:
                fill_placeholders(shot.get(field, ""), ids, 0)
            except EvidenceError as err:
                errors.append(f"shot {name}: {field}: {err}")
    return errors


SUITE_END = re.compile(r"(\S+) (passed|failed) in \d+s")
ERROR_LINE = re.compile(r"Error|error:|assert|Traceback|FAILED")
FAILURE_TAIL = 20


def failure_section(title, lines):
    errors = [line for line in lines if ERROR_LINE.search(line)][-30:]
    tail = lines[-FAILURE_TAIL:]
    return "\n".join(
        [
            f"## {title}",
            "",
            "```",
            *errors,
            "```",
            "",
            "Last lines:",
            "",
            "```",
            *tail,
            "```",
        ]
    )


def failure_summary(suites_log, shots_log):
    """Builds failure.md: each failing suite or shot spec with its error lines and log tail."""
    sections, chunk = [], []
    for line in (suites_log or "").splitlines():
        end = SUITE_END.fullmatch(line)
        if end is None:
            if not line.startswith("::"):
                chunk.append(line)
            continue
        if end.group(2) == "failed":
            sections.append(failure_section(f"Suite {end.group(1)}", chunk))
        chunk = []
    if shots_log and ERROR_LINE.search(shots_log):
        sections.append(failure_section("Screenshots", shots_log.splitlines()))
    if not sections and (suites_log or shots_log):
        sections.append(failure_section("Run", (suites_log or shots_log).splitlines()))
    return "# Evidence failures\n\n" + "\n\n".join(sections) + "\n"


def cmd_failure_summary(args):
    logs = [Path(args.dir) / name for name in ("suites.log", "shots.log")]
    texts = [
        path.read_text(errors="replace") if path.exists() else None for path in logs
    ]
    (Path(args.dir) / "failure.md").write_text(failure_summary(*texts))


def cmd_check(args):
    scenario_path = args.scenario or (
        TOOLS_ROOT / ".agents/skills/ui-evidence/scenario.example.json"
    )
    errors = check_spec(
        json.loads(Path(args.spec).read_text()),
        json.loads(Path(scenario_path).read_text()),
        connect_methods() | connect_methods(args.base),
    )
    for error in errors:
        log(error)
    if errors:
        raise SystemExit(1)


def markdown_table(out, files):
    grouped = {}
    for name in sorted(files):
        parsed = parse_filename(name)
        if parsed is None:
            continue
        shot, side, theme, narrow = parsed
        grouped.setdefault((shot, narrow), {})[(side, theme)] = f"{out}/{name}"
    if not grouped:
        raise EvidenceError("no evidence files to tabulate")
    sections = []
    for (shot, narrow), cells in sorted(grouped.items()):
        title = f"{shot} (narrow)" if narrow else shot
        themes = [t for t in THEMES if t in {theme for _, theme in cells}]
        rows = [
            f"#### {title}",
            "",
            "| | " + " | ".join(t.capitalize() for t in themes) + " |",
            "| --- |" + " --- |" * len(themes),
        ]
        for side in ("before", "after"):
            if not any((side, theme) in cells for theme in themes):
                continue
            row = [side.capitalize()]
            for theme in themes:
                path = cells.get((side, theme))
                row.append(f"![{title}, {side}, {theme}]({path})" if path else "")
            rows.append("| " + " | ".join(row) + " |")
        sections.append("\n".join(rows))
    return "\n\n".join(sections) + "\n"


def write_json(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, indent=2) + "\n")


def load_state(path):
    return json.loads(Path(path).read_text())


def spawn(cmd, cwd, env, log_path):
    with open(log_path, "ab") as out:
        proc = subprocess.Popen(
            cmd,
            cwd=cwd,
            env=env,
            stdout=out,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )
    return proc.pid


def log_tail(path):
    lines = Path(path).read_text(errors="replace").splitlines()
    return "\n".join(lines[-LOG_TAIL_LINES:])


def wait_http(url, log_path):
    deadline = time.monotonic() + READY_TIMEOUT_S
    while time.monotonic() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=2) as response:
                if response.status == 200:
                    return
        except urllib.error.URLError, ConnectionError, TimeoutError:
            pass
        time.sleep(0.5)
    raise EvidenceError(
        f"{url} did not answer within {READY_TIMEOUT_S}s; log tail:\n{log_tail(log_path)}"
    )


def wait_postgres(container):
    deadline = time.monotonic() + POSTGRES_READY_TIMEOUT_S
    while True:
        logs = subprocess.run(
            ["docker", "logs", container], capture_output=True, text=True
        )
        initialized = "PostgreSQL init process complete" in logs.stdout + logs.stderr
        if initialized and (
            subprocess.run(
                [
                    "docker",
                    "exec",
                    container,
                    "psql",
                    "-q",
                    "-h",
                    HOST,
                    "-U",
                    DB_USER,
                    "-d",
                    DB_NAME,
                    "-c",
                    "select 1",
                ],
                capture_output=True,
            ).returncode
            == 0
        ):
            return
        if time.monotonic() > deadline:
            tail = "\n".join((logs.stdout + logs.stderr).splitlines()[-LOG_TAIL_LINES:])
            raise EvidenceError(
                f"postgres did not become ready within {POSTGRES_READY_TIMEOUT_S}s; {tail}"
            )
        time.sleep(0.5)


def postgres_network(port, image):
    """The `docker run` arguments, from the image on, that serve Postgres on HOST:port."""
    if sys.platform != "linux":
        return ["-p", f"{HOST}:{port}:5432", image]
    # A bridged container adds a host interface, and Chromium aborts every open request when one appears.
    return [
        "--network",
        "host",
        "-e",
        f"PGPORT={port}",
        image,
        "-c",
        f"listen_addresses={HOST}",
    ]


def psql(state, sql):
    """Runs SQL in the run's database, or in the server's own one for a state without a database."""
    cmd = [
        "docker",
        "exec",
        "-i",
        state["container"],
        "psql",
        "-q",
        "-v",
        "ON_ERROR_STOP=1",
        "-U",
        DB_USER,
        "-d",
        state.get("database", DB_NAME),
        "-tA",
    ]
    result = subprocess.run(cmd, input=sql, text=True, capture_output=True)
    if result.returncode != 0:
        raise EvidenceError(
            f"$ {' '.join(cmd)} <<SQL\n"
            f"psql exited {result.returncode}: {result.stderr.strip()} {result.stdout.strip()}"
        )
    return result.stdout.strip()


def user_audit_sql(
    audit_id, user_id, credential="session", action="deployment.requested"
):
    """Returns SQL inserting the audit record `audit_id` with the user's name and email as its principal."""
    q = sql_literal
    return (
        "INSERT INTO audit_log(id,action,principal_type,principal_id,principal_name,principal_email,credential_type) "
        f"SELECT {q(audit_id)},{q(action)},'user',u.id,COALESCE(u.name,''),u.email,{q(credential)} "
        f"FROM users u WHERE u.id={q(user_id)};"
    )


def token_audit_sql(audit_id, token, workspace_id, action="deployment.requested"):
    """Returns SQL inserting the audit record `audit_id` with the workspace API token `token` as its principal."""
    q = sql_literal
    return (
        "INSERT INTO audit_log(id,action,principal_type,principal_id,principal_name,credential_type,"
        "credential_name,token_owner_type,token_owner_id) "
        f"VALUES({q(audit_id)},{q(action)},'api_token',gen_random_uuid(),{q(token)},'api_token',{q(token)},"
        f"'workspace',{q(workspace_id)});"
    )


def sql_literal(value):
    return "'" + str(value).replace("'", "''") + "'"


def rpc(api_url, token, path, body):
    request = urllib.request.Request(
        f"{api_url}/{path}",
        data=json.dumps(body).encode(),
        headers={
            "Content-Type": "application/json",
            "Authorization": f"Bearer {token}",
        },
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            return json.loads(response.read() or b"{}")
    except urllib.error.HTTPError as err:
        payload = err.read()
        try:
            detail = json.loads(payload)
        except json.JSONDecodeError:
            detail = {
                "code": f"http_{err.code}",
                "message": payload.decode(errors="replace"),
            }
        raise RPCError(
            path, detail.get("code", f"http_{err.code}"), detail.get("message", "")
        ) from None


def seed(state, scenario):
    api_url = state["api_url"]
    notes = []
    users = {}
    for key, user in scenario["users"].items():
        user_id = psql(
            state,
            f"INSERT INTO users (email, name) VALUES ({sql_literal(user['email'])}, "
            f"{sql_literal(user.get('name', key))}) RETURNING id;",
        )
        scope_rows = ", ".join(
            f"({sql_literal(user_id)}, '{s}', 'user', {sql_literal(user_id)})"
            for s in USER_SCOPES
        )
        psql(
            state,
            f"INSERT INTO user_scopes (user_id, scope, entity_type, entity_id) VALUES {scope_rows};",
        )
        if "system" in user:
            psql(
                state,
                "INSERT INTO user_scopes (user_id, scope, entity_type, entity_id) VALUES "
                f"({sql_literal(user_id)}, {sql_literal(user['system'])}, 'system', '{SYSTEM_ENTITY_ID}');",
            )
        token = session_token()
        psql(
            state,
            "INSERT INTO identities (user_id, issuer, subject, email, email_verified) "
            f"VALUES ({sql_literal(user_id)}, {sql_literal(state['issuer'])}, "
            f"{sql_literal('evidence-' + key)}, {sql_literal(user['email'])}, true);",
        )
        psql(
            state,
            "INSERT INTO session_tokens (id, access_token_hash, refresh_token_hash, user_id, "
            "access_expires_at, refresh_expires_at, kind) VALUES "
            f"({sql_literal(uuid.uuid4())}, {sql_literal(token_hash(token))}, "
            f"{sql_literal(token_hash('refresh-' + token))}, {sql_literal(user_id)}, "
            f"NOW() + INTERVAL '{SESSION_TTL}', NOW() + INTERVAL '{SESSION_TTL}', 'web');",
        )
        users[key] = {"id": user_id, "email": user["email"], "token": token}

    workspaces = {}
    orgs = {}
    for org in scenario.get("orgs", []):
        owner = users[org["owner"]]["token"]
        created = rpc(api_url, owner, RPC_CREATE_ORG, {"name": org["name"]})
        org_id = created["orgId"]
        orgs[org["name"]] = {"id": org_id, "owner": org["owner"]}
        for workspace in org.get("workspaces", []):
            ws = rpc(
                api_url,
                owner,
                RPC_CREATE_WORKSPACE,
                {"orgId": org_id, "name": workspace},
            )
            workspaces[f"{org['name']}/{workspace}"] = ws["workspaceId"]
        member_rows = ", ".join(
            f"({sql_literal(users[member]['id'])}, 'member', 'organization', {sql_literal(org_id)})"
            for member in org.get("members", [])
        )
        if member_rows:
            psql(
                state,
                f"INSERT INTO user_scopes (user_id, scope, entity_type, entity_id) VALUES {member_rows};",
            )

    notes.append(
        "users, sessions and org memberships are inserted with SQL: no API creates a user without an identity "
        "provider, and org membership comes only from an accepted invitation"
    )
    state.update({"users": users, "workspaces": workspaces, "orgs": orgs})
    state["environments"] = {
        f"{key}/{slug}": environment_id
        for key, workspace_id in workspaces.items()
        for slug, environment_id in json.loads(
            psql(
                state,
                "SELECT COALESCE(json_object_agg(slug, id), '{}') FROM environments "
                f"WHERE workspace_id={sql_literal(workspace_id)};",
            )
        ).items()
    }

    for grant in scenario.get("grants", []):
        org_name = grant["workspace"].split("/", 1)[0]
        body = {
            "workspaceId": workspaces[grant["workspace"]],
            "userId": users[grant["user"]]["id"],
            "scopes": grant["scopes"],
        }
        rpc(api_url, users[orgs[org_name]["owner"]]["token"], RPC_CREATE_MEMBER, body)
    seed_fleet(state, scenario.get("clusters", []))
    seed_system_roles(
        state, users, scenario.get("system_roles", []), scenario.get("unclaimed", [])
    )
    state["resources"] = seed_resources(state, scenario.get("resources", []))
    seed_events(state, scenario.get("events", []))
    if state["resources"]:
        notes.append(
            "synthetic clusters, deployments and placements are inserted with SQL; no worker runs these resources"
        )
    state["notes"] = notes


def seed_system_roles(state, users, holders, unclaimed):
    """Records each holder's configured and granted role, and the configured emails nobody has claimed."""
    q = sql_literal
    for holder in holders:
        user = users[holder["user"]]
        if "configured" in holder:
            psql(
                state,
                "INSERT INTO system_role_claims(email,role,user_id,claimed_at) "
                f"VALUES({q(user['email'])},{q(holder['configured'])},{q(user['id'])},NOW());",
            )
        if "granted" in holder:
            psql(
                state,
                f"INSERT INTO system_role_grants(user_id,role) VALUES({q(user['id'])},{q(holder['granted'])});",
            )
    for entry in unclaimed:
        psql(
            state,
            f"INSERT INTO system_role_claims(email,role) VALUES({q(entry['email'])},{q(entry['role'])});",
        )


def seed_fleet(state, clusters):
    """Inserts the scenario's clusters; `heartbeat_ago` is seconds since the last heartbeat, absent for a cluster that never reported, and `silent` marks the cluster silent."""
    q = sql_literal
    for cluster in clusters:
        cluster_id = str(uuid.uuid4())
        removed = "NOW()" if cluster.get("removed") else "NULL"
        key = "decode(repeat('ab', 32), 'hex')" if cluster.get("enrolled") else "NULL"
        version = q(cluster["agent_version"]) if "agent_version" in cluster else "NULL"
        domains = (
            "ARRAY[" + ",".join(q(d) for d in cluster.get("domains", [])) + "]::text[]"
        )
        statements = [
            region_row(cluster["region"]),
            "INSERT INTO clusters(id,name,region,provider,platforms,domains,is_active,is_default,"
            "removed_at,agent_version,agent_public_key,role) "
            f"VALUES({q(cluster_id)},{q(cluster['name'])},{q(cluster['region'])},'fixture',"
            f"ARRAY['linux/amd64'],{domains},{str(cluster.get('active', True)).lower()},false,"
            f"{removed},{version},{key},{q(cluster.get('role', 'all'))});",
        ]
        if "heartbeat_ago" in cluster:
            beat = f"NOW() - make_interval(secs => {int(cluster['heartbeat_ago'])})"
            silent = beat if cluster.get("silent") else "NULL"
            statements.append(
                "INSERT INTO cluster_heartbeats(cluster_id,last_heartbeat,health_status,silent_since) "
                f"VALUES({q(cluster_id)},{beat},{q(cluster.get('health', 'healthy'))},{silent});"
            )
        capacity = cluster.get("capacity")
        if capacity is not None:
            age = int(capacity.get("reported_ago", cluster.get("heartbeat_ago", 0)))
            statements.append(
                "UPDATE cluster_heartbeats SET "
                f"capacity_reported_at=NOW()-make_interval(secs => {age}),"
                f"reported_cpu_millicores={int(capacity['cpu_allocatable'])},"
                f"requested_cpu_millicores={int(capacity['cpu_requested'])},"
                f"reported_memory_bytes={int(capacity['memory_allocatable'])},"
                f"requested_memory_bytes={int(capacity['memory_requested'])},"
                f"capacity_pods={int(capacity['pods_allocatable'])},"
                f"assigned_pods={int(capacity['pods_assigned'])},"
                f"running_pods={int(capacity['pods_running'])},"
                f"health_message={q(cluster.get('health_message', ''))} "
                f"WHERE cluster_id={q(cluster_id)};"
            )
        psql(state, "".join(statements))


# The free room a seeded cluster reports: one node with room for every replica a suite deploys.
ROOMY_NODES = json.dumps(
    [
        {
            "name": "roomy",
            "platform": "linux/amd64",
            "cpuMillicores": 64000,
            "memoryBytes": 256 << 30,
            "pods": 1000,
        }
    ]
)


def seed_cluster(
    state, region, *, name=None, domains=(), health="healthy", default=False
):
    cluster_id = str(uuid.uuid4())
    psql(
        state,
        cluster_row(
            cluster_id,
            region,
            name=name,
            domains=domains,
            health=health,
            default=default,
        ),
    )
    return cluster_id


def region_row(region):
    return f"INSERT INTO regions(code) VALUES({sql_literal(region)}) ON CONFLICT DO NOTHING;"


def cluster_row(
    cluster_id, region, *, name=None, domains=(), health="healthy", default=False
):
    q = sql_literal
    domain_array = "ARRAY[" + ",".join(q(domain) for domain in domains) + "]::text[]"
    return (
        region_row(region)
        + "INSERT INTO clusters(id,name,region,provider,platforms,domains,is_active,is_default) "
        f"VALUES({q(cluster_id)},{q(name or 'evidence-' + cluster_id)},{q(region)},'fixture',ARRAY['linux/amd64'],"
        f"{domain_array},true,{str(default).lower()});"
        "INSERT INTO cluster_heartbeats(cluster_id,last_heartbeat,health_status,capacity_reported_at,capacity_nodes) "
        f"VALUES({q(cluster_id)},NOW(),{q(health)},NOW(),{q(ROOMY_NODES)});"
    )


def seed_resources(state, resources):
    seeded = {}
    for resource in resources:
        org = resource["workspace"].split("/", 1)[0]
        user = state["orgs"][org]["owner"]
        deployments = resource.get("deployments", [])
        environments = {deployment["environment"] for deployment in deployments}
        environments.update(
            domain["environment"] for domain in resource.get("domains", [])
        )
        initial_environment = resource.get("environment", "production")
        environments.add(initial_environment)
        configurations = {}
        for environment in environments:
            runtime = [
                entry["spec"]
                for entry in deployments
                if entry["environment"] == environment
            ]
            service = resource.get("service")
            if runtime:
                first = runtime[0]
                service = {
                    "regions": {
                        region: {"enabled": True, **target}
                        for spec in runtime
                        for region, target in spec["regions"].items()
                    },
                    **{
                        key: first[key]
                        for key in ("healthCheck", "observability")
                        if key in first
                    },
                }
                if "port" in first:
                    service["routing"] = {
                        "port": first["port"],
                        **first.get("routing", {}),
                    }
                if environment == initial_environment and "service" in resource:
                    service = resource["service"]
            if service is None:
                continue
            configurations[environment] = service
        if initial_environment not in configurations:
            initial_environment = deployments[0]["environment"]
        service = configurations[initial_environment]
        environment_id = psql(
            state,
            "SELECT id FROM environments "
            f"WHERE workspace_id={sql_literal(state['workspaces'][resource['workspace']])} "
            f"AND slug={sql_literal(initial_environment)};",
        )
        resource_id = rpc(
            state["api_url"],
            state["users"][user]["token"],
            "loco.resource.v1.ResourceService/CreateResource",
            {
                "workspaceId": state["workspaces"][resource["workspace"]],
                "environmentId": environment_id,
                "name": resource["name"],
                "type": "RESOURCE_TYPE_SERVICE",
                "spec": {"service": service},
            },
        )["resourceId"]
        seeded[f"{resource['workspace']}/{resource['name']}"] = resource_id
        q = sql_literal
        for environment, config in configurations.items():
            if environment == initial_environment:
                continue
            psql(
                state,
                "INSERT INTO resource_environments(resource_id,environment_id,workspace_id,spec,spec_version) "
                f"SELECT r.id,e.id,r.workspace_id,{q(json.dumps(config))},1 "
                "FROM resources r JOIN environments e ON e.workspace_id=r.workspace_id "
                f"WHERE r.id={q(resource_id)} AND e.slug={q(environment)};",
            )
        seed_deployments(state, resource_id, deployments, user)
        seed_domains(state, resource_id, resource.get("domains", []))
    return seeded


# Each operational event type with the producer that records it.
OPERATIONAL_EVENT_PRODUCERS = {
    "build.created": "api",
    "build.started": "api",
    "build.succeeded": "builder",
    "build.failed": "builder",
    "build.canceled": "api",
    "deployment.created": "api",
    "deployment.ready": "agent",
    "deployment.failed": "agent",
    "deployment.canceled": "api",
    "resource.degraded": "agent",
    "resource.recovered": "agent",
    "resource.partial_transferred": "api",
    "resource.deleted": "api",
    "cluster.silent": "scheduler",
    "cluster.recovered": "agent",
    "cluster.health_changed": "agent",
    "job.run.failed": "agent",
    "job.run.missed": "agent",
    "alert.firing": "api",
    "alert.resolved": "api",
}


def seed_events(state, events):
    """Inserts operational events into `events` and every other type into `audit_log`; `at` takes time placeholders.

    An entry names a `workspace` or `resource` (`org/workspace[/name]`), or an `org` alone for an
    organization record; with none of them it belongs to the installation. `actor` (a scenario user)
    makes that user an audit record's session principal and `operator` marks the change as a Loco
    operator's; an audit record without an `actor` is a system action. An event's producer is its
    `actor_type` (`agent`, `builder`, `scheduler` or `api`), the API with an `actor`, or else the one
    that records its type; its data's `reason` and `message` fill their columns.
    """
    q = sql_literal
    rows = []
    for event in fill_placeholders(events, placeholder_ids(state), time.time()):
        workspace = event.get("workspace") or (
            event["resource"].rsplit("/", 1)[0] if "resource" in event else None
        )
        org_name = event.get("org") or (
            workspace.split("/", 1)[0] if workspace else None
        )
        org = state["orgs"][org_name]["id"] if org_name else None
        resource = (
            state["resources"][event["resource"]] if "resource" in event else None
        )
        environment = (
            state["environments"][f"{workspace}/{event['environment']}"]
            if "environment" in event
            else None
        )
        actor = state["users"][event["actor"]]["id"] if "actor" in event else None
        scope = (
            f"{q(org) if org else 'NULL'},{q(state['workspaces'][workspace]) if workspace else 'NULL'},"
            f"{q(resource) if resource else 'NULL'},{q(environment) if environment else 'NULL'}"
        )
        operator = "true" if event.get("operator") else "false"
        data = q(json.dumps(event.get("data", {})))
        at = q(event["at"]) if "at" in event else "NOW()"
        if event["type"] in OPERATIONAL_EVENT_PRODUCERS:
            producer = (
                "api"
                if actor
                else event.get("actor_type", OPERATIONAL_EVENT_PRODUCERS[event["type"]])
            )
            fields = dict(event.get("data", {}))
            reason, message = fields.pop("reason", ""), fields.pop("message", "")
            rows.append(
                "INSERT INTO events(type,org_id,workspace_id,resource_id,environment_id,deployment_id,producer_type,reason,message,data,occurred_at) "
                f"VALUES({q(event['type'])},{scope},{q(event['deployment_id']) if 'deployment_id' in event else 'NULL'},"
                f"{q(producer)},{q(reason)},{q(message)},{q(json.dumps(fields))},{at});"
            )
        elif actor:
            rows.append(
                "INSERT INTO audit_log(action,org_id,workspace_id,resource_id,environment_id,principal_type,principal_id,"
                "principal_name,principal_email,credential_type,acted_as_operator,data,occurred_at) "
                f"SELECT {q(event['type'])},{scope},'user',u.id,u.name,u.email,'session',{operator},{data},{at} "
                f"FROM users u WHERE u.id={q(actor)};"
            )
        else:
            rows.append(
                "INSERT INTO audit_log(action,org_id,workspace_id,resource_id,environment_id,principal_type,"
                "credential_type,acted_as_operator,data,occurred_at) "
                f"VALUES({q(event['type'])},{scope},'system','none',{operator},{data},{at});"
            )
    if rows:
        psql(state, "BEGIN;\n" + "\n".join(rows) + "\nCOMMIT;")


def seed_domains(state, resource_id, domains):
    """Inserts each app domain, at most one per environment; a domain makes the resource public there."""
    q = sql_literal
    rows = []
    for entry in domains:
        label, app_domain = entry["domain"].split(".", 1)
        rows.append(
            "INSERT INTO resource_domains(resource_id,environment_id,domain,domain_source,subdomain_label,"
            "app_domain) SELECT r.id,e.id,"
            f"{q(entry['domain'])},'app',{q(label)},{q(app_domain)} "
            f"FROM resources r JOIN environments e ON e.workspace_id=r.workspace_id "
            f"WHERE r.id={q(resource_id)} AND e.slug={q(entry['environment'])};"
        )
    if rows:
        psql(state, "BEGIN;\n" + "\n".join(rows) + "\nCOMMIT;")


def seed_deployments(state, resource_id, deployments, user="owner", then=()):
    """Inserts each deployment, the build its `build` describes, and a placement per spec region;
    a `live` one (the default) runs in them.

    One transaction holds every row, then the `then` statements.
    """
    q = sql_literal
    target = json.loads(
        psql(
            state,
            "SELECT json_build_object('org', w.org_id, 'workspace', w.id, 'slug', r.slug, 'environments', "
            "(SELECT json_object_agg(e.slug, e.id) FROM environments e WHERE e.workspace_id=w.id)) "
            f"FROM resources r JOIN workspaces w ON w.id=r.workspace_id WHERE r.id={q(resource_id)};",
        )
    )
    actor = state["users"][user]["id"]
    ids, rows = [], []
    placeholders, now = placeholder_ids(state), time.time()
    default_policy = rpc(
        state["api_url"], None, "loco.config.v1.ConfigService/GetConfig", {}
    )["serviceDefaults"]["failurePolicy"]

    for deployment in deployments:
        deployment_id = deployment.get("id") or str(uuid.uuid4())
        ids.append(deployment_id)
        environment = target["environments"][deployment["environment"]]
        runtime = {"failurePolicy": default_policy, **deployment["spec"]}
        configuration = {
            "regions": {
                region: {"enabled": True, **sizing}
                for region, sizing in runtime["regions"].items()
            },
            **{
                key: runtime[key]
                for key in ("healthCheck", "observability")
                if key in runtime
            },
        }
        if "port" in runtime:
            configuration["routing"] = {
                "port": runtime["port"],
                **runtime.get("routing", {}),
            }
        rows.append(
            "INSERT INTO resource_environments(resource_id,environment_id,workspace_id,spec,spec_version) "
            f"VALUES({q(resource_id)},{q(environment)},{q(target['workspace'])},{q(json.dumps(configuration))},1) "
            "ON CONFLICT (resource_id,environment_id) DO NOTHING;"
        )
        status = deployment.get("status", "running")
        live = deployment.get("live", True)
        audit_id = str(uuid.uuid4())
        credential = "cli_session" if deployment.get("method") == "cli" else "session"
        if "token" in deployment:
            rows.append(
                token_audit_sql(audit_id, deployment["token"], target["workspace"])
            )
        else:
            rows.append(user_audit_sql(audit_id, actor, credential))
        canceled_by = "NULL"
        if "canceled_by" in deployment:
            cancel_id = str(uuid.uuid4())
            canceler = state["users"][deployment["canceled_by"]]["id"]
            rows.append(
                user_audit_sql(
                    cancel_id, canceler, action="deployment.cancel_requested"
                )
            )
            canceled_by = q(cancel_id)
        created = f"NOW()-{q(deployment.get('age', '0 seconds'))}::interval"
        started = created if deployment.get("started", True) else "NULL"
        build_id = runtime["build"].get("buildId")
        repository, _, digest = runtime["build"]["image"].partition("@")
        tag = ""
        if repository.rfind(":") > repository.rfind("/"):
            repository, tag = repository.rsplit(":", 1)
        if "build" in deployment:
            build_id = build_id or str(uuid.uuid4())
            runtime = {**runtime, "build": {**runtime["build"], "buildId": build_id}}
            # The scenario's build fields are builds columns and override these.
            columns = {
                "id": q(build_id),
                "resource_id": q(resource_id),
                "origin_environment_id": q(environment),
                "source_type": "'upload'",
                "source_key": q(build_id),
                "source_size": "0",
                "dockerfile_path": "'Dockerfile'",
                "image_repository": q(repository),
                **({"image_digest": q(digest)} if digest else {}),
                "requested_by_audit_id": q(audit_id),
                "platform": "'linux/amd64'",
                "created_at": created,
                **{
                    column: q(value)
                    for column, value in fill_placeholders(
                        deployment["build"], placeholders, now
                    ).items()
                },
            }
            rows.append(
                f"INSERT INTO builds({','.join(columns)}) VALUES({','.join(columns.values())});"
            )
        rows.append(
            "INSERT INTO deployment_requests(id,resource_id,environment_id,spec,spec_version,trigger,"
            "requested_by_audit_id,canceled_by_audit_id,created_at,started_at,build_id,image_repository,image_digest,image_tag) "
            f"VALUES({q(deployment_id)},{q(resource_id)},{q(environment)},{q(json.dumps(runtime))},"
            f"1,{q(deployment.get('trigger', 'deploy'))},{q(audit_id)},{canceled_by},"
            f"{created},{started},{q(build_id) if build_id else 'NULL'},{q(repository)},{q(digest)},{q(tag)});"
        )
        if "finished_age" in deployment:
            finished = f"NOW()-{q(deployment['finished_age'])}::interval"
            then = [
                *then,
                f"UPDATE deployment_requests SET updated_at={finished},completed_at={finished} WHERE id={q(deployment_id)};",
            ]
        for region, sizing in runtime["regions"].items():
            placement = deployment.get("placements", {}).get(region, {})
            cluster = placement.get("cluster")
            if cluster is None:
                cluster = str(uuid.uuid4())
                rows.append(cluster_row(cluster, region))
            placement_status = placement.get(
                "status", "pending" if status == "building" else status
            )
            placement_id = str(uuid.uuid4())
            snapshot = {}
            if "replicas" in placement or "problem" in placement:
                snapshot = {
                    "replicas": [
                        {
                            "uid": replica["name"],
                            "deployment_id": deployment_id,
                            "placement_revision": 1,
                            **replica,
                        }
                        for replica in placement.get("replicas", [])
                    ]
                }
                if "problem" in placement:
                    snapshot["problem"] = placement["problem"]
                if live:
                    snapshot["placementId"] = placement_id
            snapshot_sql = q(json.dumps(fill_placeholders(snapshot, placeholders, now)))
            if not live:
                rows.append(
                    "INSERT INTO deployment_region_results(deployment_id,cluster_id,region,outcome,deployed,started_at,placed_at,completed_at,revision,snapshot) "
                    f"VALUES({q(deployment_id)},{q(cluster)},{q(region)},{q(placement_status)},false,{started},{created},"
                    f"{'NOW()' if placement_status in ('failed', 'canceled', 'superseded') else 'NULL'},1,{snapshot_sql});"
                )
                continue
            if placement_status == "pending":
                rows.append(
                    "INSERT INTO placements(id,resource_id,cluster_id,region,environment_id,pending_deployment_id,desired_revision) "
                    f"VALUES({q(placement_id)},{q(resource_id)},{q(cluster)},{q(region)},{q(environment)},{q(deployment_id)},0);"
                )
                continue
            app = {
                "type": "SERVICE",
                "resourceId": resource_id,
                "slug": target["slug"],
                "workspaceId": target["workspace"],
                "organizationId": target["org"],
                "environmentId": environment,
                "environmentName": deployment["environment"],
                "deploymentId": deployment_id,
                "region": region,
                "serviceSpec": {
                    "deployment": {
                        "image": runtime["build"]["image"],
                        "observability": runtime.get("observability", {}),
                        **({"port": runtime["port"]} if "port" in runtime else {}),
                    },
                    "resources": {
                        "cpu": sizing["cpu"],
                        "memory": sizing["memory"],
                        "replicas": {
                            "min": sizing["minReplicas"],
                            "max": sizing["maxReplicas"],
                        },
                    },
                },
            }
            rows.append(
                "INSERT INTO placements(id,resource_id,cluster_id,region,deployment_id,environment_id,desired_spec,"
                "applied_revision,observed_revision,ready_replicas,status_updated_at,status,deployed,started_at,placed_at,completed_at,reported_deployment_id,rollout) "
                f"VALUES({q(placement_id)},{q(resource_id)},{q(cluster)},{q(region)},{q(deployment_id)},{q(environment)},"
                f"{q(json.dumps({'app_spec': app}))},1,1,{placement.get('ready_replicas', sizing['minReplicas'])},NOW(),"
                f"{q(placement_status)},false,{started},{created},{'NOW()' if placement_status in ('failed', 'canceled', 'superseded') else 'NULL'},"
                f"{q(deployment_id)},{snapshot_sql});"
            )
    if deployments:
        rows.append(stored_run_sql(resource_id))
    rows += then
    if rows:
        psql(state, "BEGIN;\n" + "\n".join(rows) + "\nCOMMIT;")
    return ids


def stored_run_sql(resource_id):
    """Stores what the resource's newest deployment in each environment runs as its run settings,
    as the deploy that created it would have."""
    return f"""
WITH latest AS (
    SELECT DISTINCT ON (environment_id) environment_id, spec, build_id,
        image_repository || CASE WHEN image_tag <> '' THEN ':' || image_tag ELSE '' END
            || CASE WHEN image_digest <> '' THEN '@' || image_digest ELSE '' END AS image
    FROM deployment_requests WHERE resource_id = {sql_literal(resource_id)}
    ORDER BY environment_id, created_at DESC, id DESC
)
UPDATE resource_environments re
SET run = jsonb_strip_nulls(jsonb_build_object(
        'build', jsonb_strip_nulls(jsonb_build_object(
            'type', latest.spec -> 'build' -> 'type',
            'image', NULLIF(latest.image, ''),
            'buildId', latest.build_id::text)),
        'env', latest.spec -> 'env',
        'command', latest.spec -> 'command',
        'args', latest.spec -> 'args')),
    run_revision = re.run_revision + 1
FROM latest
WHERE re.resource_id = {sql_literal(resource_id)} AND re.environment_id = latest.environment_id;"""


def repo_root():
    return Path(run(["git", "rev-parse", "--show-toplevel"], capture=True).strip())


def cmd_build(args):
    repo = repo_root()
    if dirty(repo):
        build(repo, dict(os.environ))
        print(repo)
    else:
        print(cached_build(repo, git_commit(repo, "HEAD")))


def cmd_openbao(args):
    root = Path(
        testres("lease", "-name", f"{LABEL}-shared-openbao", "-ttl", f"{LEASE_S}s")
    )
    state = {"id": root.name, "root": str(root)}
    try:
        state = openbao_starter(repo_root())(root)
        write_json(root / "state.json", state)
    except BaseException:
        stop_state(state)
        raise
    print(state["address"])


def cmd_stop_openbao(args):
    for state in states():
        if state.get("address") == args.address:
            stop_state(state)


def git_commit(repo, ref):
    return run(
        ["git", "rev-parse", f"{ref}^{{commit}}"], cwd=repo, capture=True
    ).strip()


def dirty(repo):
    return run(
        ["git", "status", "--porcelain", "--untracked-files=all"],
        cwd=repo,
        capture=True,
    ).strip()


@contextlib.contextmanager
def flocked(path):
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(path, "a") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        yield


def cached_build(repo, commit):
    """Returns the cached build of a commit, building it in a clean worktree when missing."""
    entry = BUILDS / commit
    with flocked(BUILDS / f"{commit}.lock"):
        if not entry.is_dir():
            build_commit(repo, commit, entry)
        os.utime(entry)
    return entry


def build_commit(repo, commit, entry):
    lease = Path(testres("lease", "-name", f"{LABEL}-build", "-pid", os.getpid()))
    try:
        worktree = lease / "src"
        testres("add", lease, "worktree", worktree)
        run(
            [
                "git",
                "-C",
                str(repo),
                "worktree",
                "add",
                "--detach",
                str(worktree),
                commit,
            ]
        )
        build(worktree, dict(os.environ))
        partial = BUILDS / f"{commit}.partial"
        shutil.rmtree(partial, ignore_errors=True)
        sources = lease / "sources.tar"
        run(
            [
                "git",
                "-C",
                str(repo),
                "archive",
                "-o",
                str(sources),
                commit,
                *RUN_SOURCES,
            ]
        )
        with tarfile.open(sources) as tar:
            tar.extractall(partial, filter="data")
        (partial / "api" / "bin").mkdir(parents=True)
        shutil.copy2(worktree / "api" / "bin" / "loco-api", partial / "api" / "bin")
        shutil.copytree(worktree / "web" / "dist", partial / "web" / "dist")
        partial.rename(entry)
    finally:
        testres("release", lease)
    log(f"cached the build of {commit} in {entry}")
    evict_builds()


def evict_builds():
    with flocked(BUILDS / "evict.lock"):
        in_use = {state.get("build") for state in states()}
        entries = sorted(
            (path for path in BUILDS.iterdir() if path.is_dir()),
            key=lambda path: path.stat().st_mtime,
            reverse=True,
        )
        for entry in entries[BUILDS_KEPT:]:
            if str(entry) not in in_use:
                shutil.rmtree(entry)
                log(f"evicted the cached build {entry}")


def states():
    """Yields the state of every run and shared OpenBao on this machine."""
    for lease in testres("list").splitlines():
        try:
            yield load_state(Path(lease) / "state.json")
        except OSError, ValueError:
            continue


def renew(state):
    """Extends the lease of a run and of the shared OpenBao it uses."""
    address = state.get("openbao")
    shared = [s["root"] for s in states() if address and s.get("address") == address]
    testres("renew", state["root"], *shared)


def reap():
    """Stops runs whose lease expired, and every other harness's leftovers whose owner is gone."""
    try:
        testres("reap")
    except EvidenceError as err:
        log(f"skipped leftovers that could not be stopped: {err}")


def digest(*parts):
    return hashlib.sha256("\0".join(parts).encode()).hexdigest()[:12]


def shared(user, kind, key, start, healthy):
    """Returns the state of the machine-wide `kind` server for `key`, held by `user`'s lease.

    The first caller starts it with `start(lease_dir)`, and a caller that finds it not `healthy`
    starts it again; the server stops when no lease holds it.
    """
    root = Path(testres("share", f"{LABEL}-{kind}-{key}", user))
    with flocked(root / "start.lock"):
        path = root / "state.json"
        if path.exists():
            if healthy(state := load_state(path)):
                return state
            log(f"restarting {root.name}: it stopped answering")
        state = start(root)
        write_json(path, state)
        return state


def openbao_healthy(state):
    try:
        with urllib.request.urlopen(f"{state['address']}/v1/sys/health", timeout=2):
            return True
    except urllib.error.URLError, ConnectionError, TimeoutError:
        return False


def postgres_healthy(state):
    ready = [
        "docker",
        "exec",
        state["container"],
        "pg_isready",
        "-h",
        HOST,
        "-U",
        DB_USER,
    ]
    return subprocess.run(ready, capture_output=True).returncode == 0


def openbao_starter(source):
    def start(root):
        testres("add", root, "compose", root.name)
        # Clear what is left of an earlier server before starting.
        compose(source, root.name, openbao_env(source, dict(os.environ)), "down", "-v")
        address = start_openbao(source, root.name, dict(os.environ))
        return {"id": root.name, "root": str(root), "address": address}

    return start


def postgres_starter(image):
    def start(root):
        container = root.name
        port = int(testres("ports", root, 1))
        run(
            ["mise", "exec", "--", "go", "run", "./tools/pullimage", image],
            cwd=TOOLS_ROOT,
        )
        testres("add", root, "container", container)
        # Clear what is left of an earlier server or failed start before starting.
        run(["docker", "rm", "-f", container], capture=True)
        run(
            [
                "docker",
                "run",
                "--pull",
                "never",
                "-d",
                "--name",
                container,
                "-e",
                f"POSTGRES_USER={DB_USER}",
                "-e",
                f"POSTGRES_PASSWORD={DB_PASSWORD}",
                "-e",
                f"POSTGRES_DB={DB_NAME}",
                *postgres_network(port, image),
                "-c",
                f"max_connections={POSTGRES_MAX_CONNECTIONS}",
            ],
            capture=True,
        )
        wait_postgres(container)
        return {
            "id": root.name,
            "root": str(root),
            "container": container,
            "port": port,
        }

    return start


def browser_starter(options):
    def start(root):
        run(
            [sys.executable, "-m", "playwright", "install", "chromium"],
            env={**os.environ, "PLAYWRIGHT_SKIP_BROWSER_GC": "1"},
            capture=True,
        )
        # Clear what is left of an earlier server before starting.
        if (root / "state.json").exists():
            stop_browser(root, load_state(root / "state.json")["pid"])
        port = int(testres("ports", root, 1))
        config = root / "launch.json"
        write_json(config, {**options, "host": HOST, "port": port, "headless": True})
        log_path = root / "browser.log"
        log_path.unlink(missing_ok=True)
        cmd = [sys.executable, "-m", "playwright", "launch-server", "--browser"]
        pid = spawn([*cmd, "chromium", "--config", str(config)], root, None, log_path)
        testres("add", root, "process", pid)
        deadline = time.monotonic() + READY_TIMEOUT_S
        while not (endpoint := re.search(r"ws://\S+", log_path.read_text())):
            if time.monotonic() > deadline:
                raise EvidenceError(
                    f"Chromium did not start; log tail:\n{log_tail(log_path)}"
                )
            time.sleep(0.2)
        return {
            "id": root.name,
            "root": str(root),
            "pid": pid,
            "port": port,
            "endpoint": endpoint.group(),
        }

    return start


def stop_browser(root, pid):
    command = subprocess.run(
        ["ps", "-o", "command=", "-p", str(pid)], capture_output=True
    )
    if str(root / "launch.json").encode() not in command.stdout:
        return
    # Chromium leads its own process group, so kill every descendant; SIGKILL also ends a stopped process.
    table = subprocess.run(["ps", "-axo", "pid=,ppid="], capture_output=True, text=True)
    children = {}
    for line in table.stdout.splitlines():
        child, parent = map(int, line.split())
        children.setdefault(parent, []).append(child)
    tree, pending = [], [pid]
    while pending:
        tree.append(current := pending.pop())
        pending += children.get(current, [])
    with contextlib.suppress(ProcessLookupError):
        os.killpg(pid, signal.SIGKILL)
    for member in tree:
        with contextlib.suppress(ProcessLookupError):
            os.kill(member, signal.SIGKILL)


def browser_healthy(playwright):
    from playwright.sync_api import Error as PlaywrightError

    def healthy(state):
        try:
            browser = playwright.chromium.connect(
                state["endpoint"], timeout=BROWSER_CHECK_TIMEOUT_MS
            )
        except PlaywrightError:
            return False
        try:
            return bool(browser.version)
        finally:
            with contextlib.suppress(PlaywrightError):
                browser.close()

    return healthy


@contextlib.contextmanager
def shared_browser(playwright, **options):
    """Connects to the machine's headless Chromium for this Playwright version and launch
    options, held while in use."""
    user = Path(testres("lease", "-name", f"{LABEL}-browser-user", "-pid", os.getpid()))
    try:
        # launch-server reads launchServer's camelCase options.
        options = {
            re.sub(r"_(\w)", lambda m: m.group(1).upper(), key): value
            for key, value in options.items()
        }
        key = digest(
            importlib.metadata.version("playwright"),
            json.dumps(options, sort_keys=True),
        )
        server = shared(
            user, "chromium", key, browser_starter(options), browser_healthy(playwright)
        )
        browser = playwright.chromium.connect(
            server["endpoint"], timeout=BROWSER_CONNECT_TIMEOUT_MS
        )
        try:
            yield browser
        finally:
            browser.close()
    finally:
        testres("release", user)


def create_database(state):
    """Creates the run's database, after dropping those of runs whose lease is gone."""
    server = {"container": state["container"]}
    live = {Path(lease).name for lease in testres("list").splitlines()}
    for name in psql(
        server, f"SELECT datname FROM pg_database WHERE datname LIKE '{LABEL}-%';"
    ).split():
        if name not in live:
            psql(server, f'DROP DATABASE IF EXISTS "{name}" WITH (FORCE);')
    psql(server, f'CREATE DATABASE "{state["database"]}";')


def start_state(*, ref, name, scenario, issuer=None):
    repo = repo_root()
    openbao = os.environ.get(OPENBAO_ENV)
    commit = git_commit(repo, ref)
    head = commit == git_commit(repo, "HEAD")
    local = os.environ.get(BUILD_ENV) if head else None
    if head and not local and (changes := dirty(repo)):
        raise EvidenceError(
            f"ref {ref} excludes uncommitted files; commit them before capture:\n{changes}"
        )
    scenario_path = str(Path(scenario).resolve())
    scenario = json.loads(Path(scenario).read_text())
    root = Path(testres("lease", "-name", f"{LABEL}-{name}", "-ttl", f"{LEASE_S}s"))
    run_id = root.name
    state_path = root / "state.json"
    state = {
        "id": run_id,
        "name": name,
        "ref": ref,
        "scenario": scenario_path,
        "root": str(root),
        "commit": commit,
    }
    if openbao:
        state["openbao"] = openbao
    try:
        renew(state)
        source = Path(local) if local else cached_build(repo, commit)
        state["build"] = str(source)
        write_json(state_path, state)
        names = ("api", "ui", "unused")
        reserved = map(int, testres("ports", root, len(names)).split())
        ports = dict(zip(names, reserved, strict=True))
        api_port, ui_port = ports["api"], ports["ui"]
        state.update(
            {
                "ports": ports,
                "api_url": f"http://{HOST}:{api_port}",
                "ui_url": f"http://{HOST}:{ui_port}",
                "issuer": issuer or f"http://{HOST}:{ui_port}/dex",
            }
        )
        write_json(state_path, state)

        env = dict(os.environ)
        image = compose_postgres_image((source / "dev" / "compose.yaml").read_text())
        with concurrent.futures.ThreadPoolExecutor() as pool:
            postgres = pool.submit(
                shared,
                root,
                "postgres",
                digest(image),
                postgres_starter(image),
                postgres_healthy,
            )
            if not openbao:
                files = [(source / path).read_text() for path in OPENBAO_SOURCES]
                key = digest(openbao_env(source, env)["OPENBAO_IMAGE"], *files)
                bao = shared(
                    root, "openbao", key, openbao_starter(source), openbao_healthy
                )
                state["openbao"] = openbao = bao["address"]
            server = postgres.result()
        dist = source / "web" / "dist"
        ports["db"] = server["port"]
        state.update(container=server["container"], database=run_id)
        write_json(state_path, state)
        create_database(state)

        dev_env = read_api_env((source / "dev" / "api.env").read_text())
        dev_env["LOCO_SECRETS_TRANSIT_ADDR"] = openbao
        api_log = root / "api.log"
        api_cmd = [str(source / "api" / "bin" / "loco-api")]
        testres(
            "add",
            root,
            "process",
            spawn(
                api_cmd,
                source,
                dict(env, **api_env(dev_env, ports, run_id, state["issuer"])),
                api_log,
            ),
        )
        ui_log = root / "ui.log"
        ui_cmd = [
            sys.executable,
            str(Path(__file__).resolve()),
            "serve-ui",
            "--root",
            str(dist),
            "--port",
            str(ui_port),
            "--api-url",
            state["api_url"],
        ]
        testres("add", root, "process", spawn(ui_cmd, source, env, ui_log))
        write_json(state_path, state)
        wait_http(f"{state['api_url']}/readyz", api_log)
        wait_http(state["ui_url"] + "/", ui_log)

        seed(state, scenario)
        write_json(state_path, state)
    except BaseException:
        for name in ("api.log", "ui.log"):
            if (root / name).exists():
                log(f"{name}:\n{log_tail(root / name)}")
        stop_state(state)
        raise
    for note in state["notes"]:
        log(f"scenario note: {note}")
    return state_path


def cmd_up(args):
    repo = repo_root()
    commit = git_commit(repo, args.ref)
    if commit == git_commit(repo, "HEAD"):
        print(start_state(ref=args.ref, name=args.name, scenario=args.scenario))
        return
    # An earlier ref is started by its own copy of this script.
    lease = Path(testres("lease", "-name", f"{LABEL}-script", "-pid", os.getpid()))
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(128 + signal.SIGTERM))
    try:
        checkout = lease / "src"
        testres("add", lease, "worktree", checkout)
        run(
            [
                "git",
                "-C",
                str(repo),
                "worktree",
                "add",
                "--detach",
                str(checkout),
                commit,
            ]
        )
        child = subprocess.Popen(
            [
                sys.executable,
                str(checkout / "tests" / "ui" / "evidence.py"),
                "up",
                "--ref",
                commit,
                "--name",
                args.name,
                "--scenario",
                str(Path(args.scenario).resolve()),
            ],
            cwd=checkout,
            env={k: v for k, v in os.environ.items() if k != BUILD_ENV},
            process_group=0,
        )
        try:
            child.wait()
        except BaseException:
            # The child stops its own run before the checkout goes.
            child.send_signal(signal.SIGINT)
            child.wait()
            raise
        if child.returncode != 0:
            raise EvidenceError(f"up of {args.ref} failed ({child.returncode})")
    finally:
        testres("release", lease)


def build(checkout, env):
    run(["mise", "trust", "--quiet", str(checkout / "mise.toml")])
    run(
        ["mise", "exec", "--", "bun", "install", "--frozen-lockfile"],
        cwd=checkout,
        env=env,
    )
    run(
        ["mise", "exec", "--", "go", "build", "-o", "./bin/loco-api", "."],
        cwd=checkout / "api",
        env=env,
    )
    # The API address reaches the UI through runtime-config.js, as the chart
    # serves it in production, so one build serves every API.
    run(["mise", "exec", "--", "bun", "run", "build"], cwd=checkout / "web", env=env)


def runtime_config(api_url):
    return f"window.locoConfig = {json.dumps({'apiURL': api_url})};\n"


class UIHandler(http.server.SimpleHTTPRequestHandler):
    """Serve the production UI with the chart's same-origin /api forwarding."""

    def __init__(self, *args, api_url, csp="", **kwargs):
        self.api_url = api_url
        self.csp = csp
        super().__init__(*args, **kwargs)

    def do_GET(self):
        path = self.path.split("?", 1)[0]
        if path.startswith("/api/"):
            return self.proxy_api()
        if path == DISCOVERY_PATH:
            host, port = self.server.server_address[:2]
            return self.send_body(
                "application/json",
                json.dumps(discovery_document(f"http://{host}:{port}/dex")),
            )
        if path == RUNTIME_CONFIG_PATH:
            return self.send_body("text/javascript", runtime_config("/api"))
        if path == AUTHORIZATION_PATH:
            return self.send_body("text/html", SIGN_IN_PAGE)
        return super().do_GET()

    def do_POST(self):
        if self.path.startswith("/api/"):
            return self.proxy_api()
        self.send_error(501, "Unsupported method")

    def end_headers(self):
        if self.csp and not self.path.startswith("/api/"):
            self.send_header("Content-Security-Policy", self.csp)
        super().end_headers()

    def proxy_api(self):
        upstream = urllib.parse.urlsplit(self.api_url)
        connection = http.client.HTTPConnection(upstream.hostname, upstream.port)
        body = (
            self.rfile.read(int(self.headers.get("Content-Length", "0")))
            if self.command == "POST"
            else None
        )
        headers = {
            key: value
            for key, value in self.headers.items()
            if key.lower() not in ("host", "connection")
        }
        try:
            connection.connect()
        except OSError:
            self.send_error(502, "API unavailable")
            return
        # A stream the API sends nothing on never fails a write to the page, so the
        # upstream closes when the page's socket does. The watcher starts before the
        # response, which takes the socket over.
        left = threading.Event()
        done = threading.Event()
        watcher = threading.Thread(
            target=self.close_upstream_on_disconnect,
            args=(connection.sock, left, done),
        )
        watcher.start()
        try:
            try:
                connection.request(
                    self.command,
                    self.path.removeprefix("/api"),
                    body,
                    headers | {"Connection": "close"},
                )
                response = connection.getresponse()
            except OSError, http.client.HTTPException:
                if not left.is_set():
                    self.send_error(502, "API unavailable")
                return
            try:
                self.send_response(response.status)
                for key, value in response.headers.items():
                    if key.lower() not in ("connection", "transfer-encoding"):
                        self.send_header(key, value)
                self.end_headers()
                while chunk := self.read_upstream(response, left):
                    self.wfile.write(chunk)
                    self.wfile.flush()
            except OSError:
                pass  # The page left while a stream was being forwarded.
        finally:
            done.set()
            watcher.join()
            connection.close()

    def read_upstream(self, response, left):
        try:
            return response.read1(64 * 1024)
        except (OSError, http.client.HTTPException) as err:
            if not left.is_set():
                log(f"{id(self):x} upstream read of {self.path} failed: {err!r}")
            return b""

    def close_upstream_on_disconnect(self, upstream, left, done):
        while not done.wait(0.1):
            readable, _, _ = select.select([self.connection], [], [], 0)
            if readable:
                try:
                    gone = not self.connection.recv(1, socket.MSG_PEEK)
                except ConnectionError:
                    gone = True
                if gone:
                    left.set()
                    with contextlib.suppress(OSError):
                        upstream.shutdown(socket.SHUT_RDWR)
                    return

    def send_body(self, content_type, text):
        body = text.encode()
        self.send_response(200)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
        self.log_message("wrote body")

    def copyfile(self, source, outputfile):
        super().copyfile(source, outputfile)
        self.log_message("wrote body")

    def send_head(self):
        path = self.path.split("?", 1)[0]
        target = Path(self.directory) / path.lstrip("/")
        if path == "/" or not target.is_file():
            self.path = "/index.html"
        return super().send_head()

    def parse_request(self):
        parsed = super().parse_request()
        self.log_message("start %s", self.requestline)
        return parsed

    def finish(self):
        self.log_message("finish")
        super().finish()

    def log_message(self, format, *args):
        log(
            f"{time.time():.3f} {id(self):x} port {self.client_address[1]} {format % args}"
        )


class UIServer(http.server.ThreadingHTTPServer):
    request_queue_size = UI_BACKLOG


def cmd_serve_ui(args):
    config = tomllib.loads((Path(args.root).parent / "sws.toml").read_text())
    csp = next(
        header["headers"]["Content-Security-Policy"]
        for header in config["advanced"]["headers"]
        if header["source"] == "**"
    )

    def handler(*a, **kw):
        return UIHandler(*a, directory=args.root, api_url=args.api_url, csp=csp, **kw)

    with UIServer((HOST, args.port), handler) as server:
        server.serve_forever()


SETTLE_SCRIPT = """async ({timeout, excluded}) => {
  const finite = () => document.getAnimations().filter((a) => {
    const end = a.effect && a.effect.getComputedTiming().endTime;
    return a.playState !== "finished" && Number.isFinite(end)
      && !excluded.some((selector) => a.effect?.target?.matches(selector));
  });
  const deadline = performance.now() + timeout;
  while (finite().length > 0) {
    if (performance.now() > deadline) return false;
    await Promise.race([Promise.all(finite().map((a) => a.finished.catch(() => null))),
      new Promise((r) => setTimeout(r, 100))]);
  }
  await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
  return true;
}"""


def settle(page, *, exclude_animations=()):
    """Waits for the page to stop navigating, the loading screen to leave and animations to finish."""
    from playwright.sync_api import (
        Error as PlaywrightError,
        TimeoutError as PlaywrightTimeout,
    )

    deadline = time.monotonic() + SETTLE_TIMEOUT_MS / 1000
    while True:
        url = page.url
        try:
            page.wait_for_load_state("load", timeout=STEP_TIMEOUT_MS)
            page.locator(APP_LOADER).wait_for(state="detached", timeout=STEP_TIMEOUT_MS)
            settled = page.evaluate(
                SETTLE_SCRIPT,
                {"timeout": SETTLE_TIMEOUT_MS, "excluded": exclude_animations},
            )
        except PlaywrightTimeout:
            raise EvidenceError("the loading screen did not leave") from None
        except PlaywrightError as err:
            if "Execution context was destroyed" not in str(err):
                raise EvidenceError(f"settling the page failed: {err}") from None
            settled = None
        if settled is not None and page.url == url:
            break
        if time.monotonic() > deadline:
            raise EvidenceError(f"the page kept navigating, last to {page.url}")
    if not settled:
        raise EvidenceError("animations did not finish")


def authenticate(context, state, token):
    context.add_cookies(
        [
            {
                "name": SESSION_COOKIE,
                "value": token,
                "url": state["ui_url"],
                "httpOnly": True,
                "secure": False,
                "sameSite": "Lax",
            }
        ]
    )


def run_steps(page, shot):
    from playwright.sync_api import TimeoutError as PlaywrightTimeout

    exclude_animations = shot.get("exclude_animations", [])
    steps = [*shot.get("steps", []), {"wait": shot["ready_selector"]}]
    for step in steps:
        action, value = next(iter(step.items()))
        selector = value["selector"] if isinstance(value, dict) else value
        locator = page.locator(selector)
        try:
            locator.first.wait_for(state="visible", timeout=STEP_TIMEOUT_MS)
        except PlaywrightTimeout:
            raise EvidenceError(
                f"{shot['name']}: selector {selector!r} never became visible"
            ) from None
        if action == "click":
            locator.first.click()
        elif action == "type":
            locator.first.fill(value["text"])
        elif action == "hover":
            locator.first.hover()
        elif action == "press":
            locator.first.press(value["key"])
        elif action == "drag":
            locator.first.hover(timeout=STEP_TIMEOUT_MS)
            box = locator.first.bounding_box()

            def at(f, box=box):
                return (
                    box["x"] + f[0] * box["width"],
                    box["y"] + f[1] * box["height"],
                )

            page.mouse.move(*at(value["from"]))
            page.mouse.down()
            page.mouse.move(*at(value["to"]), steps=8)
            page.mouse.up()
        settle(page, exclude_animations=exclude_animations)


def capture(browser, state, shot, theme, narrow, target):
    from playwright.sync_api import (
        Error as PlaywrightError,
        TimeoutError as PlaywrightTimeout,
    )

    ids, now = placeholder_ids(state), time.time()
    shot = {
        **shot,
        "path": fill_placeholders(shot["path"], ids, now),
        "respond": fill_placeholders(shot.get("respond", []), ids, now),
    }
    user = state["users"].get(shot["user"]) if "user" in shot else None
    if "user" in shot and user is None:
        raise EvidenceError(f"state has no user {shot['user']!r}")
    viewport = dict(NARROW if narrow else DESKTOP)
    context = browser.new_context(
        viewport=viewport, device_scale_factor=SCALE, color_scheme=theme
    )
    context.clock.install(time=now)
    if "permissions" in shot:
        context.grant_permissions(shot["permissions"], origin=state["ui_url"])
    script = ""
    if user is not None:
        authenticate(context, state, user["token"])
    if "color" in shot:
        # Signed-out pages, and UI builds without the preferences API, read the colour from the browser.
        script += f"localStorage.setItem('loco:color:v1', {json.dumps(shot['color'])});"
        color = "COLOR_THEME_" + shot["color"].upper().replace("-", "_")

        def with_color(route):
            response = route.fetch()
            body = response.json()
            body["account"]["colorTheme"] = color
            route.fulfill(response=response, json=body)

        context.route("**/loco.user.v1.UserService/GetPreferences", with_color)
    if "root_font" in shot:
        script += f"document.addEventListener('DOMContentLoaded', () => {{ document.documentElement.style.fontSize = '{shot['root_font']}px'; }});"
    context.add_init_script(script)

    def responder(response):
        def respond(route):
            body = (route.request.post_data_json or {}) if response.get("match") else {}
            if any(
                body.get(key) != value
                for key, value in response.get("match", {}).items()
            ):
                route.fallback()
                return
            route.fulfill(
                status=response.get("status", 200),
                headers=response.get("headers"),
                json=response["json"],
            )

        return respond

    # Playwright tries the newest route first, so the first listed entry wins.
    for response in reversed(shot["respond"]):
        context.route(response["url"], responder(response))
    for pattern in shot.get("hold_requests", []):
        context.route(pattern, lambda route: None)
    problems = []
    page = context.new_page()
    page.on(
        "console",
        lambda m: (
            problems.append(f"console {m.type}: {m.text}")
            if m.type == "error"
            else None
        ),
    )
    page.on(
        "requestfailed",
        lambda r: problems.append(f"request failed: {r.url} {r.failure}"),
    )
    exclude_animations = shot.get("exclude_animations", [])
    try:
        page.goto(
            state["ui_url"] + shot["path"],
            wait_until="domcontentloaded",
        )
        settle(page, exclude_animations=exclude_animations)
        run_steps(page, shot)
        applied = f"""() => {{
          const root = document.documentElement;
          const scheme = getComputedStyle(root).colorScheme;
          return scheme === "normal"
            ? root.classList.contains("dark") === {json.dumps(theme == "dark")}
            : scheme === {json.dumps(theme)};
        }}"""
        try:
            page.wait_for_function(applied, timeout=STEP_TIMEOUT_MS)
        except PlaywrightTimeout:
            raise EvidenceError(
                f"{shot['name']}: the page did not apply the {theme} theme"
            ) from None
        settle(page, exclude_animations=exclude_animations)
        crop = shot.get("crop", "viewport")
        if crop == "full" or isinstance(crop, dict) and "selector" in crop:
            viewport["height"] = max(
                viewport["height"],
                page.evaluate("document.documentElement.scrollHeight"),
            )
            page.set_viewport_size(viewport)
            page.evaluate("window.scrollTo(0, 0)")
            settle(page, exclude_animations=exclude_animations)
        tmp = target.with_suffix(".partial.png")
        if crop in ("full", "viewport"):
            page.screenshot(path=tmp)
        elif "clip" in crop:
            x, y, width, height = crop["clip"]
            page.screenshot(
                path=tmp, clip={"x": x, "y": y, "width": width, "height": height}
            )
        else:
            locator = page.locator(crop["selector"])
            if locator.count() == 0:
                raise EvidenceError(
                    f"{shot['name']}: crop selector {crop['selector']!r} matches nothing"
                )
            box = locator.first.bounding_box()
            pad = crop.get("padding", 0)
            x, y = max(box["x"] - pad, 0), max(box["y"] - pad, 0)
            width = min(box["x"] + box["width"] + pad, viewport["width"]) - x
            height = min(box["y"] + box["height"] + pad, viewport["height"]) - y
            page.screenshot(
                path=tmp, clip={"x": x, "y": y, "width": width, "height": height}
            )
        tmp.rename(target)
    except (EvidenceError, PlaywrightError) as err:
        failed = target.parent / "failed" / target.name
        failed.parent.mkdir(exist_ok=True)
        try:
            page.screenshot(path=failed, timeout=STEP_TIMEOUT_MS)
        except PlaywrightError as shot_err:
            failed = f"not taken: {shot_err.message}"
        detail = "; ".join(problems[-5:]) or "no console errors or failed requests"
        raise EvidenceError(
            f"{err} (page at {page.url}; {detail}; screenshot {failed})"
        ) from None
    finally:
        context.close()


def cmd_shoot(args):
    from playwright.sync_api import sync_playwright

    reap()
    state = load_state(args.state)
    renew(state)
    shots = validate_spec(json.loads(Path(args.spec).read_text()))
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    manifest_path = out / ".scenarios.json"
    manifest = json.loads(manifest_path.read_text()) if manifest_path.exists() else {}
    written, failures = [], []
    with sync_playwright() as playwright, shared_browser(playwright) as browser:
        for shot in shots:
            renew(state)
            if state["name"] == "before" and shot.get("before") is False:
                continue
            for theme in shot.get("themes", THEMES):
                for narrow in (False, True) if shot.get("narrow") else (False,):
                    target = out / shot_filename(
                        shot["name"], state["name"], theme, narrow
                    )
                    owner = manifest.get(target.name, state["scenario"])
                    if target.exists() and owner != state["scenario"]:
                        failures.append(
                            f"{target.name}: written by scenario {owner}; "
                            "shoot this run into another --out"
                        )
                        continue
                    target.unlink(missing_ok=True)
                    try:
                        capture(browser, state, shot, theme, narrow, target)
                        written.append(target)
                        manifest[target.name] = state["scenario"]
                    except EvidenceError as err:
                        failures.append(f"{target.name}: {err}")
    write_json(manifest_path, manifest)
    for path in written:
        print(f"{path}\t{path.stat().st_size} bytes")
    for failure in failures:
        log(f"FAILED {failure}")
    if failures:
        raise SystemExit(1)


def cmd_table(args):
    files = [p.name for p in Path(args.out).glob("*.png")]
    sys.stdout.write(markdown_table(args.out.rstrip("/"), files))


def stop_state(state):
    if "database" in state:
        try:
            psql(
                {"container": state["container"]},
                f'DROP DATABASE IF EXISTS "{state["database"]}" WITH (FORCE);',
            )
        except EvidenceError as err:
            log(f"left database {state['database']} to the next run's cleanup: {err}")
    testres("release", state["root"])
    log(f"stopped {state['id']}")


def cmd_down(args):
    reap()
    if args.all:
        if not sys.stdin.isatty():
            raise EvidenceError(
                "down --all stops every session's runs and only runs from a terminal; use down --state"
            )
        for lease in testres("list").splitlines():
            if Path(lease).name.startswith(LABEL + "-"):
                testres("release", lease)
                log(f"stopped {Path(lease).name}")
        run(["git", "worktree", "prune"])
    elif Path(args.state).exists():
        stop_state(load_state(args.state))


def main():
    parser = argparse.ArgumentParser(
        description="Collect before and after screenshots of the web UI"
    )
    sub = parser.add_subparsers(dest="command", required=True)
    up = sub.add_parser(
        "up", help="build a ref and start a throwaway API, database and UI"
    )
    up.add_argument("--ref", required=True)
    up.add_argument("--name", required=True, choices=("before", "after"))
    up.add_argument("--scenario", required=True)
    up.set_defaults(func=cmd_up)
    shoot = sub.add_parser(
        "shoot", help="capture every shot of a spec in light and dark"
    )
    shoot.add_argument("--state", required=True)
    shoot.add_argument("--spec", required=True)
    shoot.add_argument("--out", required=True)
    shoot.set_defaults(func=cmd_shoot)
    table = sub.add_parser(
        "table", help="print the before and after markdown for a PR body"
    )
    table.add_argument("--out", required=True)
    table.set_defaults(func=cmd_table)
    check = sub.add_parser(
        "check", help="check a shot spec and its scenario without starting anything"
    )
    check.add_argument("--spec", required=True)
    check.add_argument("--scenario")
    check.add_argument("--base", default="origin/main")
    check.set_defaults(func=cmd_check)
    summary = sub.add_parser(
        "failure-summary",
        help="write failure.md from the suite and shot logs in a directory",
    )
    summary.add_argument("--dir", required=True)
    summary.set_defaults(func=cmd_failure_summary)
    down = sub.add_parser("down", help="stop a run, or every run with --all")
    target = down.add_mutually_exclusive_group(required=True)
    target.add_argument("--state")
    target.add_argument("--all", action="store_true")
    down.set_defaults(func=cmd_down)
    serve = sub.add_parser("serve-ui")
    serve.add_argument("--root", required=True)
    serve.add_argument("--port", required=True, type=int)
    serve.add_argument("--api-url", required=True)
    serve.set_defaults(func=cmd_serve_ui)
    prebuild = sub.add_parser(
        "build",
        help="build this checkout's API and UI, or reuse its commit's cached build, and print its path",
    )
    prebuild.set_defaults(func=cmd_build)
    bao = sub.add_parser(
        "openbao",
        help=f"start one seeded OpenBao for ${OPENBAO_ENV} and print its address",
    )
    bao.set_defaults(func=cmd_openbao)
    stop_bao = sub.add_parser(
        "stop-openbao",
        help="remove the seeded OpenBao at an address and its volumes and network",
    )
    stop_bao.add_argument("--address", required=True)
    stop_bao.set_defaults(func=cmd_stop_openbao)
    args = parser.parse_args()
    try:
        args.func(args)
    except EvidenceError as err:
        log(f"error: {err}")
        raise SystemExit(1) from None


if __name__ == "__main__":
    main()
