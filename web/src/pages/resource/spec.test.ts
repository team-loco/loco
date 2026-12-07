import { create } from "@bufbuild/protobuf";
import { describe, expect, test } from "bun:test";
import {
	DeploymentSchema,
	DeploymentSpecSchema,
	ServiceDeploymentSpecSchema,
	type Deployment,
} from "@gen/loco/deployment/v1/deployment_pb";

import { changedOnly, diffLines, sideBySide, specRows, toYaml } from "./spec";

function deployment(image: string, replicas: number, env: Record<string, string>): Deployment {
	return create(DeploymentSchema, {
		placements: [{ region: "us-va-1", desiredReplicas: replicas }],
		spec: create(DeploymentSpecSchema, {
			spec: {
				case: "service",
				value: create(ServiceDeploymentSpecSchema, {
					build: { type: "image", image },
					regions: { "us-va-1": { cpu: "250m" } },
					port: 8080,
					env,
				}),
			},
		}),
	});
}

describe("sideBySide", () => {
	test("pairs removed and added lines and numbers each side", () => {
		const rows = sideBySide(diffLines("a\nb\nc", "a\nB\nc\nd").lines);
		expect(rows).toEqual([
			{ left: { n: 1, text: "a", changed: false }, right: { n: 1, text: "a", changed: false } },
			{ left: { n: 2, text: "b", changed: true }, right: { n: 2, text: "B", changed: true } },
			{ left: { n: 3, text: "c", changed: false }, right: { n: 3, text: "c", changed: false } },
			{ left: null, right: { n: 4, text: "d", changed: true } },
		]);
	});
});

describe("changedOnly", () => {
	test("keeps changed rows and the keys they sit under, and counts what it leaves out", () => {
		const from = ["a:", "  x: 1", "  y: 2", "b:", "  c:", "    z: 3", "    w: 4", "d: 5"].join("\n");
		const to = from.replace("w: 4", "w: 9");
		const rows = changedOnly(sideBySide(diffLines(from, to).lines));
		expect(rows.map((r) => ("skipped" in r ? r.skipped : (r.left?.text ?? r.right?.text)))).toEqual([
			3,
			"b:",
			"  c:",
			1,
			"    w: 4",
			1,
		]);
	});
});

describe("specRows", () => {
	test("keeps the settings that match beside the ones that differ", () => {
		const from = deployment("ghcr.io/acme/shop:1.4.0", 2, { LOG_LEVEL: "info" });
		const to = deployment("ghcr.io/acme/shop:1.4.0", 3, { LOG_LEVEL: "info" });
		const rows = specRows(from, to);
		expect(rows.filter((r) => !r.same).map((r) => r.label)).toEqual(["replicas"]);
		expect(rows.find((r) => r.label === "env.LOG_LEVEL")).toEqual({
			label: "env.LOG_LEVEL",
			from: "info",
			to: "info",
			same: true,
		});
	});
});

describe("toYaml", () => {
	test("writes nested maps and lists in block style and quotes ambiguous strings", () => {
		const yaml = toYaml({
			build: { image: "ghcr.io/acme/shop:1.5.0" },
			cpu: "250m",
			port: 8080,
			regions: ["us-va-1", "us-ca-1"],
			env: { DEBUG: "true", GREETING: "hello world", EMPTY: "", RETRIES: "3" },
			routes: [{ path: "/", port: 80 }],
			labels: {},
		});
		expect(yaml).toBe(
			[
				"build:",
				"  image: ghcr.io/acme/shop:1.5.0",
				"cpu: 250m",
				"port: 8080",
				"regions:",
				"  - us-va-1",
				"  - us-ca-1",
				"env:",
				'  DEBUG: "true"',
				'  GREETING: "hello world"',
				'  EMPTY: ""',
				'  RETRIES: "3"',
				"routes:",
				"  - path: /",
				"    port: 80",
				"labels: {}",
			].join("\n"),
		);
	});
});
