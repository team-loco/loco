import { create } from "@bufbuild/protobuf";
import { DeploymentSchema, DeploymentSpecSchema } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceEnvironmentSchema } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "bun:test";

import { planBuildDeploys, specFromRun, specWithBuild } from "./deploy-source";
import type { RegionView } from "./model";

function deployment(id: string, regions: string[]) {
	return create(DeploymentSchema, {
		id,
		placements: regions.map((region) => ({ region, live: true })),
		spec: {
			spec: {
				case: "service",
				value: {
					build: { type: "image", image: "registry.example.test/web:1" },
					port: 8080,
					env: { A: "1" },
					regions: Object.fromEntries(
						regions.map((region) => [region, { cpu: "100m", memory: "128Mi", minReplicas: 1 }]),
					),
				},
			},
		},
	});
}

function view(name: string, current: ReturnType<typeof deployment>): RegionView {
	return { name, status: undefined, history: [current], current, serving: current, lastGood: current };
}

test("a spec keeps everything but its build, which becomes the build's output", () => {
	const original = deployment("d1", ["us-ca-1"]).spec!;
	const next = specWithBuild(original, "build-1");
	expect(next.spec.case === "service" && next.spec.value.build).toMatchObject({
		type: "dockerfile",
		buildId: "build-1",
	});
	expect(next.spec.case === "service" && next.spec.value.build?.image).toBe("");
	expect(next.spec.case === "service" && next.spec.value.env).toEqual({ A: "1" });
	expect(original.spec.case === "service" && original.spec.value.build?.image).toBe("registry.example.test/web:1");
});

test("regions running one deployment get one deployment of the build", () => {
	const shared = deployment("d1", ["us-ca-1", "us-va-1"]);
	const alone = deployment("d2", ["eu-1"]);
	const plan = planBuildDeploys([view("us-ca-1", shared), view("us-va-1", shared), view("eu-1", alone)], "build-9");
	expect(plan.map((p) => p.regions)).toEqual([["us-ca-1", "us-va-1"], ["eu-1"]]);
	for (const p of plan) {
		expect(p.spec.spec.case === "service" && p.spec.spec.value.build?.buildId).toBe("build-9");
	}
	const eu = plan[1]!.spec.spec;
	expect(eu.case === "service" && Object.keys(eu.value.regions)).toEqual(["eu-1"]);
});

test("a service with nothing running has nothing to deploy the build to", () => {
	expect(planBuildDeploys([], "build-1")).toEqual([]);
	const stopped = create(DeploymentSchema, {
		id: "d3",
		placements: [{ region: "us-ca-1", live: false }],
		spec: create(DeploymentSpecSchema, {}),
	});
	expect(planBuildDeploys([view("us-ca-1", stopped)], "build-1")).toEqual([]);
});

test("a job's build deploys without its schedule, limits or sizes, which its configuration holds", () => {
	const spec = create(DeploymentSpecSchema, {
		spec: {
			case: "job",
			value: {
				build: { type: "dockerfile", buildId: "build-1" },
				env: { A: "1" },
				command: ["./report"],
				schedule: "0 3 * * *",
				retries: 2,
				timeoutSeconds: 60,
				regions: { "us-ca-1": { cpu: "100m", memory: "128Mi" } },
			},
		},
	});
	const next = specWithBuild(spec, "build-2").spec;
	if (next.case !== "job") throw new Error("not a job");
	expect(next.value.build?.buildId).toBe("build-2");
	expect(next.value.env).toEqual({ A: "1" });
	expect(next.value.command).toEqual(["./report"]);
	expect(next.value.schedule).toBeUndefined();
	expect(next.value.retries).toBeUndefined();
	expect(next.value.timeoutSeconds).toBeUndefined();
	expect(next.value.regions).toEqual({});
});

test("a job that never ran a deployment deploys the build with no variables or command", () => {
	const environment = create(ResourceEnvironmentSchema, { spec: { spec: { case: "job", value: {} } } });
	expect(specFromRun(environment, "build-2").spec).toMatchObject({
		case: "job",
		value: { build: { type: "dockerfile", buildId: "build-2" }, env: {}, command: [], args: [] },
	});
});

test("a private service deploys the stored variables without a port", () => {
	const environment = create(ResourceEnvironmentSchema, {
		spec: { spec: { case: "service", value: {} } },
		run: { env: { A: "1" }, command: ["serve"] },
	});
	const { spec } = specFromRun(environment, "build-2");
	expect(spec).toMatchObject({ case: "service", value: { env: { A: "1" }, command: ["serve"] } });
	expect(spec.case === "service" && spec.value.port).toBeUndefined();
});
