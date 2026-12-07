import { describe, expect, test } from "bun:test";
import { type RowFilter, viewAllSearch } from "./resource-rows";
import { ALL, visibleStatusFilters } from "@/pages/resources/table";

const everything: RowFilter = { status: ALL, type: ALL, region: ALL, query: "" };

describe("viewAllSearch", () => {
	test("carries the environment and the filters the Resources page reads", () => {
		const search = viewAllSearch("staging", {
			status: "deploying",
			type: "service",
			region: "us-ca-1",
			query: " api ",
		});
		expect(Object.fromEntries(new URLSearchParams(search))).toEqual({
			env: "staging",
			q: "api",
			status: "deploying",
			type: "service",
			region: "us-ca-1",
		});
	});

	test("carries every status filter, as both pages share them", () => {
		expect(viewAllSearch("production", { ...everything, status: "healthy" })).toBe("?env=production&status=healthy");
		expect(viewAllSearch("production", { ...everything, status: "draft" })).toBe("?env=production&status=draft");
	});
});

describe("visibleStatusFilters", () => {
	test("offers only statuses some resource has, plus the selected one", () => {
		const counts = new Map([
			["healthy", 3],
			["degraded", 1],
		]);
		expect(visibleStatusFilters(counts, ALL).map((o) => o.value)).toEqual(["healthy", "degraded"]);
		expect(visibleStatusFilters(counts, "unknown").map((o) => o.value)).toEqual(["healthy", "degraded", "unknown"]);
	});
});
