import { DefaultServiceConfigSchema } from "@gen/loco/config/v1/config_pb";
import { textOf } from "@/lib/node-text";
import { create } from "@bufbuild/protobuf";
import { describe, expect, test } from "bun:test";
import {
	DeploymentStatus,
	DeploymentPlacementSchema,
	DeploymentSchema,
	DeploymentSpecSchema,
	FailurePolicySchema,
	HealthCheckConfigSchema,
	RestartPolicy,
	ObservabilityConfigSchema,
	ServiceDeploymentSpecSchema,
	RegionDeploymentTargetSchema,
	ScalersSchema,
	type Deployment,
} from "@gen/loco/deployment/v1/deployment_pb";

import { RegionTargetSchema, ServiceSpecSchema, type RegionTarget } from "@gen/loco/resource/v1/resource_pb";

import { getServiceSpec } from "@/lib/deployment-utils";
import type { HealthForm } from "@/lib/new-resource";

import type { RegionView } from "./model";
import {
	addedProblems,
	baseline,
	changedFields,
	failurePolicyFrom,
	editHealth,
	switchHealth,
	plainEnv,
	planSave,
	effectiveDraft,
	regionChanges,
	regionMapChanged,
	regionTargets,
	resolved,
	scalingDiffers,
	validateDraft,
	type Baseline,
	type SettingsDraft,
} from "./settings-draft";

const EAST = "us-va-1";
const WEST = "us-ca-1";
const IMAGE = "ghcr.io/acme/shop:1.4.0";
const SERVED = ["loco.example.com"];
const OBSERVABILITY = { injectOtel: true, traceSampling: 100 };
const OBSERVED = { injectOtel: true, traceSampling: "100" };

function deployment(id: string, regionName: string, replicas = 2): Deployment {
	return create(DeploymentSchema, {
		id,
		placements: [{ region: regionName, desiredReplicas: replicas, live: true }],
		commit: { sha: "a".repeat(40), dirty: true },
		status: DeploymentStatus.RUNNING,
		spec: create(DeploymentSpecSchema, {
			spec: {
				case: "service",
				value: create(ServiceDeploymentSpecSchema, {
					observability: OBSERVABILITY,
					build: { type: "image", image: IMAGE },
					regions: { [regionName]: { cpu: "250m", memory: "512Mi", minReplicas: replicas, maxReplicas: replicas } },
					port: 8080,
					env: { LOG_LEVEL: "info" },
					healthCheck: create(HealthCheckConfigSchema, {
						path: "/healthz",
						intervalSeconds: 10,
						timeoutSeconds: 2,
						failureThreshold: 3,
					}),
				}),
			},
		}),
	});
}

function region(name: string, current: Deployment | undefined): RegionView {
	return {
		name,
		status: undefined,
		history: current === undefined ? [] : [current],
		current,
		serving: current,
		lastGood: undefined,
	};
}

const POLICY = create(FailurePolicySchema, {
	restartPolicy: RestartPolicy.ON_FAILURE,
	maxRestarts: 2,
	deployTimeoutSeconds: 600,
});
const defaults = create(DefaultServiceConfigSchema, {
	cpuTarget: 65,
	minReplicas: 1,
	maxReplicas: 1,
	observability: OBSERVABILITY,
	failurePolicy: POLICY,
});
const scaling = (replicas: number, maxReplicas = replicas, cpuTarget = defaults.cpuTarget) => ({
	replicas,
	maxReplicas,
	cpuTarget,
});

const regions = [region(EAST, deployment("east", EAST)), region(WEST, deployment("west", WEST, 3))];
const base = baseline("shop", "shop", "", regions, [EAST, WEST], true, defaults, POLICY);
const hc = (patch: Partial<HealthForm>): SettingsDraft => ({
	health: { form: { ...base.health, ...patch }, toggled: false },
});
const ENV = { LOG_LEVEL: "info" };
const planWith = (views: RegionView[], draft: SettingsDraft, b: Baseline) =>
	planSave(views, draft, b, plainEnv(ENV, draft));
const SPARE = "in-mh-1";

function target(cpu: string, replicas: number, enabled = true): RegionTarget {
	return create(RegionTargetSchema, {
		enabled,
		cpu,
		memory: "512Mi",
		minReplicas: replicas,
		maxReplicas: replicas,
		scalers: { enabled: false },
	});
}

const stored = {
	[EAST]: target("250m", 2),
	[WEST]: target("250m", 3),
	[SPARE]: target("1", 4, false),
};

const changedCount = (draft: SettingsDraft, from: Baseline) => changedFields(draft, from).size;

function plan(draft: SettingsDraft) {
	return planWith(regions, draft, base);
}

describe("planSave", () => {
	test("failure policy changes update the service without planning deployments", () => {
		expect([base.restartPolicy, base.maxRestarts, base.deployTimeout]).toEqual(["on-failure", "2", "600"]);
		expect(changedCount({ restartPolicy: "never" }, base)).toBe(1);
		expect(changedCount({ restartPolicy: "never", maxRestarts: "3" }, base)).toBe(1);
		expect(changedCount({ maxRestarts: "3", deployTimeout: "300" }, base)).toBe(2);
		expect(plan({ restartPolicy: "never", deployTimeout: "300" })).toEqual([]);
		expect(
			failurePolicyFrom(resolved({ restartPolicy: "never", maxRestarts: "3", deployTimeout: "300" }, base)),
		).toEqual(create(FailurePolicySchema, { restartPolicy: RestartPolicy.NEVER, deployTimeoutSeconds: 300 }));
		expect(failurePolicyFrom(resolved({ maxRestarts: "3" }, base))).toEqual(
			create(FailurePolicySchema, {
				restartPolicy: RestartPolicy.ON_FAILURE,
				maxRestarts: 3,
				deployTimeoutSeconds: 600,
			}),
		);
	});

	test("a policy without a budget offers the default restart limit", () => {
		const always = create(FailurePolicySchema, { restartPolicy: RestartPolicy.ALWAYS, deployTimeoutSeconds: 120 });
		const alwaysBase = baseline("shop", "shop", "", regions, [EAST, WEST], true, defaults, always);
		expect([alwaysBase.restartPolicy, alwaysBase.maxRestarts, alwaysBase.deployTimeout]).toEqual([
			"always",
			"2",
			"120",
		]);
		expect(changedCount({ restartPolicy: "on-failure" }, alwaysBase)).toBe(1);
	});

	test("a timeout in seconds that is not whole minutes stays editable", () => {
		const odd = create(FailurePolicySchema, { restartPolicy: RestartPolicy.ALWAYS, deployTimeoutSeconds: 90 });
		const oddBase = baseline("shop", "shop", "", regions, [EAST, WEST], true, defaults, odd);
		expect(oddBase.deployTimeout).toBe("90");
		expect(
			validateDraft(
				{ restartPolicy: "never" },
				oddBase,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, { restartPolicy: "never" }, oddBase).length > 0,
			).deployTimeout,
		).toBeUndefined();
		expect(failurePolicyFrom(resolved({ restartPolicy: "never" }, oddBase)).deployTimeoutSeconds).toBe(90);
	});

	test("a missing failure policy marks the section instead of throwing", () => {
		const missing = baseline("shop", "shop", "", regions, [EAST, WEST], true, defaults, undefined);
		expect(missing.failurePolicyMissing).toBe(true);
		expect(base.failurePolicyMissing).toBe(false);
		expect(changedCount({}, missing)).toBe(0);
	});

	test("failure policy fields reject values that are not whole numbers", () => {
		const errors = (draft: SettingsDraft) =>
			validateDraft(draft, base, regions, SERVED, 10, ENV, planWith(regions, draft, base).length > 0);
		expect(errors({ maxRestarts: "0" }).maxRestarts).toBe("A whole number, at least 1");
		expect(errors({ maxRestarts: "21" }).maxRestarts).toBeUndefined();
		expect(errors({ restartPolicy: "never", maxRestarts: "x" }).maxRestarts).toBeUndefined();
		expect(errors({ deployTimeout: "0" }).deployTimeout).toBe("Whole seconds, at least 1");
		expect(errors({ deployTimeout: "1.5" }).deployTimeout).toBe("Whole seconds, at least 1");
		expect(errors({ deployTimeout: "90" }).deployTimeout).toBeUndefined();
	});

	test("SDK environment configuration redeploys every running region and preserves application variables", () => {
		expect(base.observability).toEqual(OBSERVED);
		const observability = { injectOtel: false, traceSampling: "100" };
		expect(changedCount({ observability }, base)).toBe(1);
		const changed = plan({ observability });
		expect(changed.flatMap((d) => d.regions)).toEqual([EAST, WEST]);
		for (const d of changed) {
			const svc = getServiceSpec(create(DeploymentSchema, { spec: d.spec }));
			expect(svc?.observability).toEqual(create(ObservabilityConfigSchema, { injectOtel: false, traceSampling: 100 }));
			expect(svc?.env).toEqual({ LOG_LEVEL: "info" });
		}
		expect(changedCount({ observability: OBSERVED }, base)).toBe(0);
	});

	test("trace sampling is a change, a planned number and a 0 to 100 whole number", () => {
		const observability = { injectOtel: true, traceSampling: " 25 " };
		expect([...changedFields({ observability }, base)]).toEqual(["observability"]);
		for (const d of plan({ observability })) {
			const svc = getServiceSpec(create(DeploymentSchema, { spec: d.spec }));
			expect(svc?.observability).toEqual(create(ObservabilityConfigSchema, { injectOtel: true, traceSampling: 25 }));
		}
		const errors = (traceSampling: string): unknown =>
			validateDraft({ observability: { injectOtel: true, traceSampling } }, base, regions, SERVED, 10, ENV, true)
				.traceSampling;
		for (const ok of ["0", "50", "100"]) expect(errors(ok)).toBeUndefined();
		for (const bad of ["", "101", "-1", "1.5", "x"]) expect(errors(bad)).toBe("A whole number from 0 to 100");
	});

	test("an undeployed resource uses the API observability defaults", () => {
		const configured = create(DefaultServiceConfigSchema, {
			...defaults,
			observability: create(ObservabilityConfigSchema, { injectOtel: false, traceSampling: 100 }),
		});
		expect(baseline("shop", "shop", "", [], [EAST], true, configured, POLICY).observability.injectOtel).toBe(false);
	});

	test("changing one region's image clears its own source commit", () => {
		const first = deployment("one", EAST);
		const second = deployment("two", WEST);
		getServiceSpec(second)!.build!.image = "example.test/other:release";
		const mixed = [region(EAST, first), region(WEST, second)];
		const result = planWith(mixed, { image: IMAGE }, baseline("shop", "shop", "", mixed, [], true, defaults, POLICY));
		expect(result.map((d) => [d.regions, d.commit])).toEqual([[[WEST], undefined]]);
	});

	test("preserves the source commit for health changes and clears it for another image", () => {
		expect(plan(hc({ path: "/ready" }))[0]?.commit).toEqual(regions[0]?.current?.commit);
		expect(plan({ image: "example.test/another:release" })[0]?.commit).toBeUndefined();
	});

	test("variable changes redeploy every running region", () => {
		expect(plan({ env: { FEATURE_FLAGS: "beta" } }).flatMap((d) => d.regions)).toEqual([EAST, WEST]);
		expect(plan({ removedEnv: ["LOG_LEVEL"] }).flatMap((d) => d.regions)).toEqual([EAST, WEST]);
	});

	test("does nothing for an empty draft or region map edits", () => {
		expect(plan({})).toEqual([]);
		expect(plan({ cpu: "1", scaling: { [WEST]: scaling(5) }, regions: { [WEST]: false } })).toEqual([]);
	});

	test("carries every deployment change into one deployment per running region", () => {
		const result = plan({ image: "ghcr.io/acme/shop:1.5.0", port: "9090", ...hc({ path: "/ready" }) });
		expect(result.flatMap((d) => d.regions)).toEqual([EAST, WEST]);
		const svc = getServiceSpec(create(DeploymentSchema, { spec: result[0]?.spec }));
		expect(svc?.build?.image).toBe("ghcr.io/acme/shop:1.5.0");
		expect(svc?.port).toBe(9090);
		expect(svc?.regions[EAST]?.cpu).toBe("250m");
		expect(svc?.env).toEqual({ LOG_LEVEL: "info" });
		expect(svc?.healthCheck?.path).toBe("/ready");
		expect(svc?.healthCheck?.intervalSeconds).toBe(10);
	});

	test("sets and clears the command and args in every running region", () => {
		const set = plan({ command: ["/http-echo"], args: ["-text=hello world", "", "-listen=:8080"] });
		expect(set.flatMap((d) => d.regions)).toEqual([EAST, WEST]);
		for (const d of set) {
			const svc = getServiceSpec(create(DeploymentSchema, { spec: d.spec }));
			expect(svc?.command).toEqual(["/http-echo"]);
			expect(svc?.args).toEqual(["-text=hello world", "", "-listen=:8080"]);
		}
		expect(changedCount({ command: ["/http-echo"], args: ["-text=hello world"] }, base)).toBe(2);
		expect(changedCount({ args: [""] }, base)).toBe(1);
		expect(plan({ args: [] })).toEqual([]);

		const withArgs = regions.map((r) => {
			const current = deployment(r.name, r.name);
			const svc = getServiceSpec(current);
			if (svc !== undefined) svc.args = ["-text=hello"];
			return region(r.name, current);
		});
		const argsBase = baseline("shop", "shop", "", withArgs, [EAST, WEST], true, defaults, POLICY);
		expect(argsBase.args).toEqual(["-text=hello"]);
		const cleared = planWith(withArgs, { args: [] }, argsBase);
		expect(cleared.map((d) => getServiceSpec(create(DeploymentSchema, { spec: d.spec }))?.args)).toEqual([[], []]);
	});

	test("redeploys every region when the resource goes private", () => {
		expect(plan({ isPublic: false }).flatMap((d) => d.regions)).toEqual([EAST, WEST]);
	});
});

test("a setting the regions disagree on is a change even at the value shown", () => {
	const west = deployment("west", WEST, 3);
	if (west.spec?.spec.case !== "service") throw new Error("Expected a service");
	west.spec.spec.value.port = 9090;
	const views = [regions[0]!, region(WEST, west)];
	const mixed = baseline("shop", "shop", "", views, [EAST, WEST], true, defaults, POLICY);
	expect([...changedFields({ port: "8080", image: IMAGE }, mixed)]).toEqual(["port"]);
	expect(planWith(views, effectiveDraft({ port: "8080" }, mixed), mixed).map((d) => d.regions)).toEqual([[WEST]]);
});

describe("regionTargets", () => {
	test("leaves the region map alone when the draft does not change it", () => {
		expect(regionTargets(stored, {}, base, defaults)).toBeUndefined();
		expect(
			regionTargets(stored, { image: IMAGE, cpu: "250m", scaling: { [EAST]: scaling(2) } }, base, defaults),
		).toBeUndefined();
	});

	test("adds a region with the first region's scaling and keeps the rest of the map", () => {
		const targets = regionTargets(
			{ [EAST]: stored[EAST], [WEST]: stored[WEST] },
			{ regions: { [SPARE]: true } },
			base,
			defaults,
		);
		expect(targets?.[SPARE]).toEqual(target("250m", 2));
		expect(targets?.[WEST]).toEqual(target("250m", 3));
	});

	test("adds a region with the scaling the draft sets for every region", () => {
		const all = { [EAST]: scaling(5), [WEST]: scaling(5) };
		const running = { [EAST]: stored[EAST], [WEST]: stored[WEST] };
		const targets = regionTargets(running, { regions: { [SPARE]: true }, scaling: all }, base, defaults);
		expect([targets?.[EAST]?.minReplicas, targets?.[WEST]?.minReplicas, targets?.[SPARE]?.minReplicas]).toEqual([
			5, 5, 5,
		]);
	});

	test("turns a region off without forgetting its sizing", () => {
		const targets = regionTargets(stored, { regions: { [WEST]: false } }, base, defaults);
		expect(targets?.[WEST]).toEqual(target("250m", 3, false));
		expect(targets?.[SPARE]).toEqual(stored[SPARE]);
	});

	test("turns a disabled region back on with its stored scaling and the current size", () => {
		expect(regionTargets(stored, { regions: { [SPARE]: true } }, base, defaults)?.[SPARE]).toEqual(target("250m", 4));
	});

	test("applies a size change in every enabled region", () => {
		const targets = regionTargets(stored, { cpu: "1" }, base, defaults);
		expect([targets?.[EAST]?.cpu, targets?.[WEST]?.cpu, targets?.[SPARE]?.cpu]).toEqual(["1", "1", "1"]);
		expect(targets?.[SPARE]?.enabled).toBe(false);
	});

	test("a scaling change keeps each region's own size", () => {
		const sized = { ...stored, [WEST]: target("2", 3) };
		const targets = regionTargets(sized, { scaling: { [WEST]: scaling(4) } }, base, defaults);
		expect([targets?.[EAST], targets?.[WEST]]).toEqual([target("250m", 2), target("2", 4)]);
		expect(regionTargets(sized, { memory: "1Gi" }, base, defaults)?.[WEST]).toMatchObject({ cpu: "2", memory: "1Gi" });
	});

	test("sends enabled, changed and disabled autoscaling per region", () => {
		for (const value of [scaling(1, 5, 60), scaling(2, 4, 80), scaling(3)]) {
			const east = regionTargets(stored, { scaling: { [EAST]: value } }, base, defaults)?.[EAST];
			expect([east?.minReplicas, east?.maxReplicas]).toEqual([value.replicas, value.maxReplicas]);
			const autoscaled = value.maxReplicas !== value.replicas;
			expect(east?.scalers?.enabled).toBe(autoscaled);
			expect(east?.scalers?.cpuTarget).toBe(autoscaled ? value.cpuTarget : undefined);
		}
	});

	test("with no region to copy, an added region takes the service defaults", () => {
		const cleared = { [EAST]: create(RegionTargetSchema, { enabled: false }) };
		const idle = baseline("shop", "shop", "", [region(EAST, undefined)], [], true, defaults, POLICY);
		expect(regionTargets(cleared, { regions: { [WEST]: true } }, idle, defaults)?.[WEST]).toEqual(
			create(RegionTargetSchema, {
				enabled: true,
				cpu: defaults.cpu,
				memory: defaults.memory,
				minReplicas: defaults.minReplicas,
				maxReplicas: defaults.maxReplicas,
				scalers: { enabled: false },
			}),
		);
	});

	test("before a deployment, an added region copies a saved region's size and scaling", () => {
		const saved = { [EAST]: target("250m", 2) };
		const idle = baseline("shop", "shop", "", [region(EAST, undefined)], [EAST], true, defaults, POLICY);
		expect(regionTargets(saved, { regions: { [EAST]: false, [WEST]: true } }, idle, defaults)).toEqual({
			[EAST]: target("250m", 2, false),
			[WEST]: target("250m", 2),
		});
	});

	test("before a deployment, a size change reaches every enabled region and keeps the rest of each", () => {
		const saved = { [EAST]: target("250m", 2), [WEST]: target("1", 3), [SPARE]: target("250m", 4, false) };
		const service = create(ServiceSpecSchema, { regions: saved });
		const views = [region(EAST, undefined), region(WEST, undefined), region(SPARE, undefined)];
		const idle = baseline("shop", "shop", "", views, [EAST, WEST], true, defaults, POLICY, service);
		expect([idle.cpu, idle.memory]).toEqual(["250m", saved[EAST].memory]);
		expect(regionTargets(saved, { memory: "1Gi" }, idle, defaults)).toEqual({
			[EAST]: create(RegionTargetSchema, { ...saved[EAST], memory: "1Gi" }),
			[WEST]: create(RegionTargetSchema, { ...saved[WEST], memory: "1Gi" }),
			[SPARE]: saved[SPARE],
		});
		expect(regionTargets(saved, { cpu: "500m" }, idle, defaults)?.[WEST]).toEqual(target("500m", 3));
	});
});

test("observability a service stores in part takes the rest from the defaults", () => {
	const service = create(ServiceSpecSchema, { observability: { traceSampling: 5 } });
	const idle = baseline("shop", "shop", "", [region(EAST, undefined)], [EAST], true, defaults, POLICY, service);
	expect(idle.observability).toEqual({ injectOtel: true, traceSampling: "5" });
});

test("port and observability edits need a deployment to carry them", () => {
	const idle = [region(EAST, undefined)];
	const idleBase = baseline("shop", "shop", "", idle, [EAST], true, defaults, POLICY);
	const edits = { port: "9090", observability: { injectOtel: true, traceSampling: "10" } };
	const refused = validateDraft(edits, idleBase, idle, SERVED, 10, ENV, false);
	expect(Object.keys(refused).toSorted()).toEqual(["port", "traceSampling"]);
	expect(validateDraft(edits, base, regions, SERVED, 10, ENV, true)).toEqual({});
});

test("regionChanges names the regions a region map save rolls out and stops", () => {
	expect(regionChanges({ regions: { [WEST]: false, [SPARE]: true } }, base)).toEqual({
		rolling: [SPARE],
		stopping: [WEST],
	});
	expect(regionChanges({ scaling: { [WEST]: scaling(5) } }, base).rolling).toEqual([WEST]);
	expect(regionChanges({ memory: "1Gi" }, base).rolling).toEqual([WEST, EAST]);
});

test("the baseline shows a configured region that does not run here as on", () => {
	const views = [region(EAST, deployment("east", EAST)), region(WEST, undefined)];
	expect(baseline("shop", "shop", "", views, [EAST, WEST], true, defaults, POLICY).regions).toEqual({
		[EAST]: true,
		[WEST]: true,
	});
	expect(baseline("shop", "shop", "", views, [EAST], true, defaults, POLICY).regions).toEqual({
		[EAST]: true,
		[WEST]: false,
	});
});

describe("changedFields", () => {
	test("a domain choice left behind by turning Public on and off is no change", () => {
		const draft = { isPublic: base.isPublic, subdomain: "web", appDomain: "apps.example.test" };
		expect(changedFields(draft, base).size).toBe(0);
	});

	test("a domain choice counts while Public is turned on", () => {
		const draft = { isPublic: !base.isPublic, subdomain: "web", appDomain: "apps.example.test" };
		expect([...changedFields(draft, base)].toSorted()).toEqual(["appDomain", "isPublic", "subdomain"]);
	});

	test("counts fields that differ from what runs", () => {
		expect(changedCount({ cpu: "250m" }, base)).toBe(0);
		expect(changedCount({ cpu: "1", scaling: { [EAST]: scaling(4) }, env: { API_KEY: "x" } }, base)).toBe(3);
	});

	test("counts changed and removed plain variables", () => {
		expect(changedCount({ env: { MODE: "debug" }, removedEnv: ["LOG_LEVEL"] }, base)).toBe(2);
	});
});

describe("plainEnv", () => {
	test("applies changed, added and removed plain variables to what runs", () => {
		const current = { LOG_LEVEL: "info", MODE: "fast", OLD: "x" };
		const draft = { env: { MODE: "", NEW: "1" }, removedEnv: ["OLD"] };
		expect(plainEnv(current, draft)).toEqual({ LOG_LEVEL: "info", MODE: "", NEW: "1" });
	});

	test("removes every plain variable", () => {
		expect(plainEnv({ LOG_LEVEL: "info" }, { removedEnv: ["LOG_LEVEL"] })).toEqual({});
	});
});

describe("addedProblems", () => {
	test("refuses an invalid or taken name and accepts any other", () => {
		const added = [
			{ id: "a", key: "featureFlags", value: "1" },
			{ id: "b", key: "LOG_LEVEL", value: "debug" },
			{ id: "c", key: "1X", value: "1" },
		];
		expect(
			new Map([...addedProblems({ added }, { LOG_LEVEL: "info" })].map(([id, message]) => [id, textOf(message)])),
		).toEqual(
			new Map([
				["b", "LOG_LEVEL is already a variable."],
				["c", "Use letters, digits and underscores, not starting with a digit."],
			]),
		);
	});
});

describe("validateDraft", () => {
	test("limits the name to 63 characters, counting an emoji as one", () => {
		expect(
			validateDraft({ name: "  " }, base, regions, SERVED, 10, ENV, planWith(regions, { name: "  " }, base).length > 0)
				.name,
		).toBe("Enter a name");
		expect(
			validateDraft(
				{ name: "🚀".repeat(63) },
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, { name: "🚀".repeat(63) }, base).length > 0,
			).name,
		).toBeUndefined();
		expect(
			validateDraft(
				{ name: "a".repeat(64) },
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, { name: "a".repeat(64) }, base).length > 0,
			).name,
		).toBe("Use at most 63 characters");
	});
	test("reports only the fields the draft touched", () => {
		expect(validateDraft({}, base, regions, SERVED, 10, ENV, planWith(regions, {}, base).length > 0)).toEqual({});
		expect(
			validateDraft(
				{ port: "http", ...hc({ path: "ready" }) },
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, { port: "http", ...hc({ path: "ready" }) }, base).length > 0,
			),
		).toEqual({
			port: "Use a port from 1 to 65535",
			healthPath: "Start the path with /",
		});
	});

	test("keeps the health timeout below the interval", () => {
		expect(
			validateDraft(
				hc({ timeout: "9" }),
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, hc({ timeout: "9" }), base).length > 0,
			).healthTimeout,
		).toBeUndefined();
		expect(
			validateDraft(
				hc({ timeout: "10" }),
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, hc({ timeout: "10" }), base).length > 0,
			).healthTimeout,
		).toBe("Must be below the interval");
		expect(
			validateDraft(
				hc({ interval: "5", timeout: "5" }),
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, hc({ interval: "5", timeout: "5" }), base).length > 0,
			).healthTimeout,
		).toBe("Must be below the interval");
		expect(
			validateDraft(
				hc({ interval: "0", timeout: "0" }),
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, hc({ interval: "0", timeout: "0" }), base).length > 0,
			),
		).toEqual({
			healthInterval: "Whole seconds, at least 5",
			healthTimeout: "Whole seconds, 1 to 60",
		});
		expect(
			validateDraft(
				hc({ interval: "4" }),
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, hc({ interval: "4" }), base).length > 0,
			).healthInterval,
		).toBe("Whole seconds, at least 5");
		expect(
			validateDraft(
				hc({ interval: "5", timeout: "2" }),
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, hc({ interval: "5", timeout: "2" }), base).length > 0,
			),
		).toEqual({});
		expect(
			validateDraft(
				hc({ interval: "90", timeout: "61" }),
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, hc({ interval: "90", timeout: "61" }), base).length > 0,
			).healthTimeout,
		).toBe("Whole seconds, 1 to 60");
	});

	test("asks for a port when the field is cleared", () => {
		expect(
			validateDraft({ port: "" }, base, regions, SERVED, 10, ENV, planWith(regions, { port: "" }, base).length > 0)
				.port,
		).toBe("Enter a port number");
	});

	test("keeps the port within 1 through 65535", () => {
		for (const port of ["0", "70000", "65536"])
			expect(
				validateDraft({ port }, base, regions, SERVED, 10, ENV, planWith(regions, { port }, base).length > 0).port,
			).toBe("Use a port from 1 to 65535");
		for (const port of ["1", "65535"])
			expect(
				validateDraft({ port }, base, regions, SERVED, 10, ENV, planWith(regions, { port }, base).length > 0).port,
			).toBeUndefined();
	});

	test("keeps at least one region", () => {
		expect(
			validateDraft(
				{ regions: { [EAST]: false, [WEST]: false } },
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, { regions: { [EAST]: false, [WEST]: false } }, base).length > 0,
			).regions,
		).toBe("Keep at least one region");
	});

	test("saves region map changes apart from deployment changes", () => {
		expect(
			validateDraft(
				{ cpu: "1", image: "ghcr.io/acme/shop:1.5.0" },
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, { cpu: "1", image: "ghcr.io/acme/shop:1.5.0" }, base).length > 0,
			).regions,
		).toBe(
			"Save region, size and scaling changes separately from image, port, health, observability and domain changes",
		);
		expect(
			validateDraft(
				{ cpu: "1", scaling: { [EAST]: scaling(4) } },
				base,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, { cpu: "1", scaling: { [EAST]: scaling(4) } }, base).length > 0,
			),
		).toEqual({});
	});

	test("needs a served app domain and a valid subdomain to go public", () => {
		const privateBase = baseline("shop", "shop", "", regions, [], false, defaults, POLICY);
		expect(
			validateDraft(
				{ isPublic: true, subdomain: "Shop!", appDomain: "other.dev" },
				privateBase,
				regions,
				SERVED,
				10,
				ENV,
				planWith(regions, { isPublic: true, subdomain: "Shop!", appDomain: "other.dev" }, privateBase).length > 0,
			),
		).toEqual({
			appDomain: "No app domain is served in every region",
			subdomain: "Use lowercase letters, digits and hyphens",
		});
	});

	test("rejects scaling outside the replica limit and CPU target range", () => {
		for (const value of [scaling(0), scaling(3, 2), scaling(1, 11), scaling(1, 3, 0), scaling(1, 3, 101)]) {
			expect(
				validateDraft(
					{ scaling: { [EAST]: value } },
					base,
					regions,
					SERVED,
					10,
					ENV,
					planWith(regions, { scaling: { [EAST]: value } }, base).length > 0,
				)[`scaling.${EAST}`],
			).toBeDefined();
		}
	});
});

test("returning to fixed bounds discards an inactive CPU target edit", () => {
	const draft = { scaling: { [EAST]: scaling(2, 2, defaults.cpuTarget + 1) } };
	expect(changedCount(draft, base)).toBe(0);
	expect(regionTargets(stored, draft, base, defaults)).toBeUndefined();
});

test("settings baseline follows configured bounds while the HPA changes the live replica count", () => {
	const current = deployment("scaled", EAST, 4);
	const svc = getServiceSpec(current);
	if (svc === undefined) throw new Error("missing service");
	const size = svc.regions[EAST];
	if (size === undefined) throw new Error("missing region");
	size.minReplicas = 1;
	size.maxReplicas = 5;
	size.scalers = create(ScalersSchema, { enabled: true, cpuTarget: 80 });
	const initial = baseline("shop", "shop", "", [region(EAST, current)], [EAST], true, defaults, POLICY);
	expect(initial.scaling[EAST]).toEqual(scaling(1, 5, 80));
	expect(changedCount({}, initial)).toBe(0);
});

describe("scalingDiffers", () => {
	test("is true when the running regions scale differently", () => {
		expect(scalingDiffers(base)).toBe(true);
		const same = baseline(
			"shop",
			"shop",
			"",
			[region(EAST, deployment("east", EAST))],
			[EAST],
			true,
			defaults,
			POLICY,
			undefined,
		);
		expect(scalingDiffers(same)).toBe(false);
	});
});

describe("health check switch", () => {
	const checked = create(DefaultServiceConfigSchema, {
		...defaults,
		healthCheck: create(HealthCheckConfigSchema, {
			path: "/healthz",
			initialDelaySeconds: 17,
			intervalSeconds: 10,
			timeoutSeconds: 2,
			failureThreshold: 3,
		}),
	});
	const withDelay = (id: string, name: string, initialDelaySeconds: number | undefined) => {
		const d = deployment(id, name);
		const svc = getServiceSpec(d)!;
		if (initialDelaySeconds === undefined) svc.healthCheck = undefined;
		else svc.healthCheck!.initialDelaySeconds = initialDelaySeconds;
		return region(name, d);
	};
	const health = (d: { spec: Deployment["spec"] }) =>
		getServiceSpec(create(DeploymentSchema, { spec: d.spec }))?.healthCheck;
	const planned = (views: RegionView[], draft: SettingsDraft, b: typeof base) =>
		planWith(views, draft, b).map((d) => [d.regions, health(d)?.path, health(d)?.initialDelaySeconds]);
	const allOff = [withDelay("east", EAST, undefined), withDelay("west", WEST, undefined)];
	const allOffBase = baseline("shop", "shop", "", allOff, [EAST, WEST], true, checked, POLICY);
	const mixed = [withDelay("east", EAST, undefined), withDelay("west", WEST, 0)];
	const mixedBase = baseline("shop", "shop", "", mixed, [EAST, WEST], true, checked, POLICY);

	const worker = (id: string, name: string) => {
		const d = deployment(id, name);
		getServiceSpec(d)!.port = undefined;
		getServiceSpec(d)!.healthCheck = undefined;
		return region(name, d);
	};

	test("turning the switch back undoes the pending edit, and only that", () => {
		const on = switchHealth(undefined, allOffBase, true);
		expect(on).toMatchObject({ form: { enabled: true }, toggled: true });
		expect(switchHealth(on, allOffBase, false)).toBeUndefined();
		const off = switchHealth(undefined, mixedBase, false);
		expect(off).toMatchObject({ form: { enabled: false }, toggled: true });
		expect(switchHealth(off, mixedBase, true)).toBeUndefined();
		const edited = editHealth(undefined, mixedBase, { path: "/ready" });
		expect(switchHealth(edited, mixedBase, false)).toMatchObject({ form: { enabled: false, path: "/ready" } });
	});

	test("a field typed back to its value keeps the edit pending", () => {
		const edited = editHealth(editHealth(undefined, base, { timeout: "5" }), base, { timeout: base.health.timeout });
		expect(edited).toEqual({ form: base.health, toggled: false });
		expect([...changedFields({ health: edited }, base)]).toEqual(["health"]);
	});

	test("turning it on adds the default check, with its startup delay, where none runs", () => {
		const draft = { health: switchHealth(undefined, allOffBase, true) };
		expect([...changedFields(draft, allOffBase)]).toEqual(["health"]);
		expect(planned(allOff, draft, allOffBase)).toEqual([
			[[EAST], "/healthz", 17],
			[[WEST], "/healthz", 17],
		]);
	});

	test("with a check in one region the switch is on, and turning it off removes that check only", () => {
		expect(mixedBase.health).toMatchObject({ enabled: true, path: "/healthz" });
		const draft = { health: switchHealth(undefined, mixedBase, false) };
		expect([...changedFields(draft, mixedBase)]).toEqual(["health"]);
		expect(planned(mixed, draft, mixedBase)).toEqual([[[WEST], undefined, undefined]]);
		expect(planWith(mixed, { port: "9090" }, mixedBase).map((d) => health(d)?.path)).toEqual([undefined, "/healthz"]);
	});

	test("turning it off removes a check only the resource stores", () => {
		const storedCheck = create(HealthCheckConfigSchema, {
			path: "/stored",
			intervalSeconds: 9,
			timeoutSeconds: 1,
			failureThreshold: 2,
		});
		const b = baseline(
			"shop",
			"shop",
			"",
			allOff,
			[EAST, WEST],
			true,
			checked,
			POLICY,
			create(ServiceSpecSchema, { healthCheck: storedCheck }),
		);
		expect(b.health).toMatchObject({ enabled: true, path: "/stored" });
		const draft = { health: switchHealth(undefined, b, false) };
		expect(planned(allOff, draft, b)).toEqual([
			[[EAST], undefined, undefined],
			[[WEST], undefined, undefined],
		]);
	});

	test("turned on, every deployment with a port gets the form and keeps its own startup delay", () => {
		const draft = { health: switchHealth(undefined, allOffBase, true) };
		const refreshed = [withDelay("east", EAST, 60), withDelay("west", WEST, undefined)];
		getServiceSpec(refreshed[0]!.current!)!.healthCheck!.path = "/other";
		expect(planned(refreshed, draft, allOffBase)).toEqual([
			[[EAST], "/healthz", 60],
			[[WEST], "/healthz", 17],
		]);
	});

	test("an edit gives every deployment the form, each keeping its own startup delay", () => {
		const views = [withDelay("east", EAST, 60), withDelay("west", WEST, undefined)];
		const b = baseline("shop", "shop", "", views, [EAST, WEST], true, checked, POLICY);
		const draft = { health: editHealth(undefined, b, { path: "/ready" }) };
		expect(planned(views, draft, b)).toEqual([
			[[EAST], "/ready", 60],
			[[WEST], "/ready", 17],
		]);
	});

	test("turning it off ignores its fields", () => {
		const draft = { health: { form: { ...base.health, enabled: false, path: "nope" }, toggled: true } };
		expect([...changedFields(draft, base)]).toEqual(["health"]);
		expect(
			validateDraft(draft, base, regions, SERVED, 10, ENV, planWith(regions, draft, base).length > 0).healthPath,
		).toBeUndefined();
	});

	test("turning a check on sends it to the deployment with a port and nothing to the worker", () => {
		const views = [withDelay("east", EAST, undefined), worker("worker", WEST)];
		const b = baseline("shop", "shop", "", views, [EAST, WEST], true, checked, POLICY);
		const edit = switchHealth(undefined, b, true);
		expect(planned(views, { health: edit }, b)).toEqual([[[EAST], "/healthz", 17]]);
	});

	test("editing a running check sends it to the deployment with a port and nothing to the worker", () => {
		const views = [withDelay("east", EAST, 60), worker("worker", WEST)];
		const b = baseline("shop", "shop", "", views, [EAST, WEST], true, checked, POLICY);
		expect(b.health.enabled).toBe(true);
		const edit = editHealth(undefined, b, { path: "/ready" });
		expect(planned(views, { health: edit }, b)).toEqual([[[EAST], "/ready", 60]]);
	});

	test("the switch reads any deployment's check, in either region order", () => {
		const service = deployment("service", WEST);
		for (const views of [
			[worker("worker", EAST), region(WEST, service)],
			[region(WEST, service), worker("worker", EAST)],
		])
			expect(baseline("shop", "shop", "", views, [EAST, WEST], true, checked, POLICY).health.enabled).toBe(true);
	});

	test("a pending edit needs a running deployment with a port", () => {
		for (const views of [[worker("worker", EAST)], [region(EAST, undefined)]]) {
			const b = baseline("shop", "shop", "", views, [EAST], true, checked, POLICY);
			const draft = { health: switchHealth(undefined, b, true) };
			expect(
				validateDraft(draft, b, views, SERVED, 10, ENV, planWith(views, draft, b).length > 0).health,
			).toBeDefined();
		}
	});

	test("a numerically equal edit plans nothing", () => {
		const draft = { health: editHealth(undefined, base, { interval: "010" }) };
		expect(validateDraft(draft, base, regions, SERVED, 10, ENV, planWith(regions, draft, base).length > 0)).toEqual({});
		expect(plan(draft)).toEqual([]);
	});

	test("an undeployed service shows its stored check", () => {
		const idle = [region(EAST, undefined)];
		expect(baseline("shop", "shop", "", idle, [EAST], true, checked, POLICY).health.enabled).toBe(false);
		const storedCheck = create(HealthCheckConfigSchema, {
			path: "/ready",
			intervalSeconds: 9,
			timeoutSeconds: 1,
			failureThreshold: 2,
		});
		const idleBase = baseline(
			"shop",
			"shop",
			"",
			idle,
			[EAST],
			true,
			checked,
			POLICY,
			create(ServiceSpecSchema, { healthCheck: storedCheck }),
		);
		expect(idleBase.health).toEqual({ enabled: true, path: "/ready", interval: "9", timeout: "1", failAfter: "2" });
	});
});

test("saving plans one deployment per running deployment, to the regions it serves", () => {
	const shared = deployment("shared", EAST);
	shared.placements.push(create(DeploymentPlacementSchema, { region: WEST, desiredReplicas: 2, live: true }));
	const svc = getServiceSpec(shared)!;
	svc.regions[WEST] = create(RegionDeploymentTargetSchema, {
		cpu: "250m",
		memory: "512Mi",
		minReplicas: 2,
		maxReplicas: 2,
	});
	const views = [region(EAST, shared), region(WEST, shared), region(SPARE, deployment("spare", SPARE))];
	const viewsBase = baseline("shop", "shop", "", views, [EAST, WEST, SPARE], true, defaults, POLICY);
	const result = planWith(views, { port: "9090" }, viewsBase);
	expect(
		result.map((d) => [d.regions, Object.keys(getServiceSpec(create(DeploymentSchema, { spec: d.spec }))!.regions)]),
	).toEqual([
		[
			[EAST, WEST],
			[EAST, WEST],
		],
		[[SPARE], [SPARE]],
	]);
	expect(result.map((d) => getServiceSpec(create(DeploymentSchema, { spec: d.spec }))?.port)).toEqual([9090, 9090]);
});

describe("the save plan", () => {
	test("the region-map rule blocks a save exactly when the plan sends deployments", () => {
		for (const draft of [
			{ port: "9090" },
			{ port: "9090", regions: { [WEST]: false } },
			{ regions: { [WEST]: false } },
		]) {
			const planned = planWith(regions, draft, base).length > 0;
			const blocked =
				validateDraft(draft, base, regions, SERVED, 10, ENV, planWith(regions, draft, base).length > 0).regions !==
				undefined;
			expect(blocked).toBe(regionMapChanged(draft, base) && planned);
		}
	});
});

test("a field typed back to what runs is not a change to validate, plan or save", () => {
	const draft = effectiveDraft({ description: "new", port: "8080" }, base);
	expect(draft).toEqual({ description: "new" });
	expect(plan(draft)).toEqual([]);
});

describe("variables", () => {
	test("a variable removed and added again runs with its new value", () => {
		const draft = { removedEnv: ["LOG_LEVEL"], added: [{ id: "a", key: "LOG_LEVEL", value: "debug" }] };
		expect(addedProblems(draft, ENV).size).toBe(0);
		expect(plan(draft).map((d) => getServiceSpec(create(DeploymentSchema, { spec: d.spec }))?.env)).toEqual([
			{ LOG_LEVEL: "debug" },
			{ LOG_LEVEL: "debug" },
		]);
	});
});
