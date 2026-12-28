import json
import subprocess
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CHARTS = ("loco-worker", "loco-control-plane")
IMAGES = ("agent", "controller", "builder", "obs-proxy", "api", "ui")


def run(*args):
    return subprocess.check_output(args, cwd=ROOT, text=True).strip()


FIXTURE_VERSION = "1.2.3"
FIXTURE_COMMIT = "a" * 40
FIXTURE_DIGEST = "sha256:" + "b" * 64


def documents(data):
    process = subprocess.run(
        ["yq", "-o=json", "-I=0", ".", "-"],
        input=data,
        text=True,
        capture_output=True,
        check=True,
    )
    return [
        json.loads(line)
        for line in process.stdout.splitlines()
        if line and line != "null"
    ]


def main():
    names = (
        *CHARTS,
        "loco-gateway-crd",
        "cert-manager-chart",
        "cloudnative-pg-chart",
        "gateway-chart",
    )
    refs = {
        name: "ghcr.io/example/platform/" + name + "@" + FIXTURE_DIGEST
        for name in names
    }
    images = {
        name: "ghcr.io/example/platform-" + name + "@" + FIXTURE_DIGEST
        for name in IMAGES
    }
    with tempfile.TemporaryDirectory(prefix="loco-render-") as directory:
        temp = Path(directory)
        manifest = temp / "input-release.json"
        manifest.write_text(
            json.dumps(
                {
                    "version": FIXTURE_VERSION,
                    "coreCommit": FIXTURE_COMMIT,
                    "artifacts": refs,
                    "images": images,
                }
            )
        )
        run(
            "go",
            "run",
            "./tools/platform-release",
            "render",
            "--manifest",
            str(manifest),
            "--output",
            directory,
        )
        name = "loco-worker"
        values = {
            "certManager": {
                "issuer": {
                    "email": "release-test@example.invalid",
                    "solvers": [{"dns01": {"route53": {"region": "us-east-1"}}}],
                }
            },
            "global": {
                "region": "release-test-region",
                "domain": {"apps": ["apps.release-test.example.invalid"]},
                "exporter": {"endpoint": "https://ingest.release-test.example.invalid"},
            },
        }
        path = temp / (name + "-values.json")
        path.write_text(json.dumps(values))
        rendered = run(
            "helm",
            "template",
            name,
            str(temp / (name + ".tgz")),
            "--namespace",
            "loco-system",
            "--include-crds",
            "--values",
            str(path),
        )
        resources = documents(rendered)
        crds = {
            item["metadata"]["name"]
            for item in resources
            if item.get("kind") == "CustomResourceDefinition"
        }
        if crds != {"placements.infra.loco.io", "builds.infra.loco.io"}:
            raise RuntimeError(f"{name} renders the CRDs {sorted(crds)}")
        tag = f"sha-{FIXTURE_COMMIT}@{FIXTURE_DIGEST}"
        repository = {name: image.split("@")[0] for name, image in images.items()}
        for reference in (
            f"{repository['agent']}:{tag}",
            f"{repository['controller']}:{tag}",
            f'\\"repository\\":\\"{repository["builder"]}\\",\\"tag\\":\\"{tag}\\"',
        ):
            if reference not in rendered:
                raise RuntimeError(f"worker chart does not render {reference}")
        if "ghcr.io/team-loco/" in rendered:
            raise RuntimeError(
                "worker chart renders a Loco image the release does not pin"
            )
        cp_values = {
            "platformTelemetry": {"region": "release-test-region"},
            "controlPlaneHostname": "api.example.test",
            "ui": {"hostname": "app.example.test"},
            "certManager": {
                "issuer": {
                    "email": "ops@example.test",
                    "solvers": [{"dns01": {"route53": {"region": "us-east-1"}}}],
                }
            },
            "openbao": {
                "seal": {"static": {"existingSecret": {"name": "openbao-seal"}}},
                "snapshots": {
                    "s3": {
                        "endpoint": "https://s3.example.test",
                        "bucket": "backups",
                        "existingSecret": {"name": "snapshot-s3"},
                    }
                },
            },
            "api": {
                "existingSecret": "regional-api-env",
                "clickhouse": {"existingSecret": {"name": "reader"}},
            },
            "obsProxy": {
                "ingest": {
                    "clickhouse": {
                        "existingSecret": {"name": "ingest"},
                        "migratorExistingSecret": {"name": "migrator"},
                    }
                }
            },
        }
        cp_path = temp / "control-plane-values.json"
        cp_path.write_text(json.dumps(cp_values))
        cp_resources = documents(
            run(
                "helm",
                "template",
                "regional",
                str(temp / "loco-control-plane.tgz"),
                "--namespace",
                "loco-system",
                "--values",
                str(cp_path),
            )
        )
        cp_images = {
            container["image"]
            for item in cp_resources
            if item.get("kind") == "Deployment"
            for container in item["spec"]["template"]["spec"]["containers"]
        }
        expected_cp_images = {
            f"{images[name].split('@')[0]}:sha-{FIXTURE_COMMIT}@{FIXTURE_DIGEST}"
            for name in ("api", "obs-proxy", "ui")
        } | {
            run(
                "yq",
                ".gateway.tracing.collector.image",
                "charts/loco-control-plane/values.yaml",
            )
        }
        if cp_images != expected_cp_images:
            raise RuntimeError(
                "control-plane chart does not render the pinned API and observability proxy images"
            )
        cp_path.write_text(
            json.dumps(
                {
                    **cp_values,
                    "api": {**cp_values["api"], "registry": {"auth": "token"}},
                    "postgres": {"enabled": True},
                    "registry": {"enabled": True, "hostname": "registry.example.test"},
                }
            )
        )
        postgres_resources = documents(
            run(
                "helm",
                "template",
                "regional",
                str(temp / "loco-control-plane.tgz"),
                "--namespace",
                "loco-system",
                "--values",
                str(cp_path),
            )
        )
        if not any(item.get("kind") == "Cluster" for item in postgres_resources):
            raise RuntimeError(
                "control-plane chart renders no CloudNativePG Cluster with postgres.enabled"
            )
        api = next(
            item
            for item in postgres_resources
            if item.get("kind") == "Deployment"
            and item["metadata"]["name"] == "regional-api"
        )
        database_url = next(
            env
            for env in api["spec"]["template"]["spec"]["containers"][0]["env"]
            if env["name"] == "DATABASE_URL"
        )
        if database_url["valueFrom"]["secretKeyRef"] != {
            "name": "regional-postgres-app",
            "key": "uri",
        }:
            raise RuntimeError(
                "the API does not read DATABASE_URL from the CloudNativePG app Secret"
            )
        for name in CHARTS:
            metadata = documents(
                run("helm", "show", "chart", str(temp / (name + ".tgz")))
            )[0]
            if (metadata["version"], metadata["appVersion"]) != (FIXTURE_VERSION,) * 2:
                raise RuntimeError(
                    f"packaged {name} does not carry the release version"
                )
    print("Chart packages, image digests and worker CRDs verified")


if __name__ == "__main__":
    main()
