import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "bun:test";

import { createLoader } from "nuqs";

import { QUERY_PARSERS, toQuery } from "@/pages/observability/query";

import { toWindow, WINDOW_PARSERS } from "./obs-time";
import { DAY_MS } from "./time";
import {
	buildLogsPath,
	switchResourcePath,
	logsAtHref,
	draftSearch,
	inResourcesSection,
	newResourcePath,
	resourceBuildPath,
	resourcePath,
	switchWorkspacePath,
	withEnv,
} from "./routes";

test("newResourcePath opens the new resource flow on the resources page and keeps other params", () => {
	const url = new URL(newResourcePath("o1", "w1", { env: "staging", new: "service" }), "https://loco.test");
	expect(url.pathname).toBe("/org/o1/wks/w1/resources");
	expect(url.searchParams.get("env")).toBe("staging");
	expect(url.searchParams.getAll("new")).toEqual(["1"]);
	expect(newResourcePath("o1", "w1")).toBe("/org/o1/wks/w1/resources?new=1");
});

test("draftSearch opens a draft in place of the new resource flow and keeps other params", () => {
	expect(draftSearch(new URLSearchParams("env=staging&new=1&q=web"), "d1")).toBe("?env=staging&q=web&draft=d1");
	expect(draftSearch(new URLSearchParams("draft=d1"), "d2")).toBe("?draft=d2");
});

test("inResourcesSection covers the resources list and resource pages of that workspace", () => {
	expect(inResourcesSection("/org/o1/wks/w1/resources", "o1", "w1")).toBe(true);
	expect(inResourcesSection("/org/o1/wks/w1/resource/r1", "o1", "w1")).toBe(true);
	expect(inResourcesSection("/org/o1/wks/w1", "o1", "w1")).toBe(false);
	expect(inResourcesSection("/org/o1/wks/w1/settings", "o1", "w1")).toBe(false);
	expect(inResourcesSection("/org/o1/wks/w2/resources", "o1", "w1")).toBe(false);
});

test("buildLogsPath opens a day of logs filtered to the build", () => {
	const url = new URL(buildLogsPath("o1", "w1", "b-123"), "https://loco.test");
	expect(url.pathname).toBe("/org/o1/wks/w1/observability");
	expect(url.searchParams.get("view")).toBe("logs");
	expect(url.searchParams.get("q")).toBe("build:b-123");
	expect(toQuery(createLoader(QUERY_PARSERS)(url)).tokens).toEqual([{ neg: false, key: "build", value: "b-123" }]);
	expect(toWindow(createLoader(WINDOW_PARSERS)(url), DAY_MS)).toEqual({ kind: "relative", spanMs: DAY_MS });
});

test("resourceBuildPath opens one build in the resource's build history", () => {
	expect(resourceBuildPath("o1", "w1", "r1", "staging", "b-123")).toBe(
		"/org/o1/wks/w1/resource/r1?env=staging&hist=builds&build=b-123",
	);
});

test("resourcePath and withEnv carry the environment and keep the path's other params", () => {
	expect(resourcePath("o1", "w1", "r1")).toBe("/org/o1/wks/w1/resource/r1");
	expect(resourcePath("o1", "w1", "r1", { tab: "settings", env: "staging" })).toBe(
		"/org/o1/wks/w1/resource/r1?tab=settings&env=staging",
	);
	expect(withEnv("/org/o1/wks/w1/resources?cols=name", "prod east")).toBe(
		"/org/o1/wks/w1/resources?cols=name&env=prod+east",
	);
	expect(withEnv("/org/o1/wks/w1?env=staging", null)).toBe("/org/o1/wks/w1");
});

test("historical build links include the build interval rather than the last day", () => {
	const start = Date.now() - 3 * DAY_MS;
	const end = start + 20 * 60_000;
	const url = new URL(
		buildLogsPath("o", "w", "build-old", {
			createdAt: timestampFromMs(start),
			finishedAt: timestampFromMs(end),
		}),
		"https://loco.test",
	);
	expect(Number(url.searchParams.get("from"))).toBeLessThanOrEqual(start);
	expect(Number(url.searchParams.get("to"))).toBeGreaterThanOrEqual(end);
	expect(Number(url.searchParams.get("to"))).toBeLessThan(Date.now() - 2 * DAY_MS);
	expect(url.searchParams.get("q")).toBe("build:build-old");
	expect(url.searchParams.has("range")).toBe(false);
});

test("incident links replace stale time bounds and preserve the replica and environment", () => {
	const at = Date.now() - 6 * 60 * 60_000;
	const url = new URL(
		logsAtHref("/logs?env=production&r=web&q=replica%3Aold&range=15m&from=1&to=2", at),
		"https://loco.test",
	);
	expect(Number(url.searchParams.get("from"))).toBe(at - 5 * 60_000);
	expect(Number(url.searchParams.get("to"))).toBe(at + 5 * 60_000);
	expect(url.searchParams.get("at")).toBe(String(at));
	expect(url.searchParams.get("env")).toBe("production");
	expect(url.searchParams.get("q")).toBe("replica:old");
	expect(url.searchParams.get("r")).toBe("web");
	expect(url.searchParams.has("range")).toBe(false);
	expect(logsAtHref("/logs?range=15m", undefined)).toBe("/logs?range=15m");
});

test("running builds keep a relative window so their logs can stream", () => {
	const url = new URL(
		buildLogsPath("o", "w", "running", { createdAt: timestampFromMs(Date.now() - 600_000), finishedAt: undefined }),
		"https://loco.test",
	);
	expect(toWindow(createLoader(WINDOW_PARSERS)(url), DAY_MS)).toEqual({ kind: "relative", spanMs: DAY_MS });
});

test("switching workspace keeps the audit log and drops the old workspace's scope", () => {
	expect(switchWorkspacePath("/org/o1/audit", "?q=hi&res=r1&env=e1&event=x&before=AAAA&range=30d", "o1", "w2")).toBe(
		"/org/o1/audit?q=hi&range=30d",
	);
	expect(switchWorkspacePath("/org/o1/audit", "?q=hi", "o2", "w2")).toBe("/org/o2/wks/w2");
});

describe("switchResourcePath", () => {
	const at = (pathname: string, search: string) => ({ pathname, search, hash: "" });

	test("keeps the tab and query of the page it leaves", () => {
		expect(
			switchResourcePath(
				at("/org/o/wks/w/resource/aaa", "?env=production&tab=settings&hist=builds&build=b-1"),
				"aaa",
				"bbb",
			),
		).toBe("/org/o/wks/w/resource/bbb?env=production&tab=settings&hist=builds");
	});

	test("replaces the id only as a whole path segment", () => {
		expect(switchResourcePath(at("/org/o/wks/w/resource/ab", "?env=production"), "ab", "cd")).toBe(
			"/org/o/wks/w/resource/cd?env=production",
		);
		expect(switchResourcePath(at("/org/o/wks/w/resource/abc", "?env=production"), "ab", "cd")).toBe(
			"/org/o/wks/w/resource/abc?env=production",
		);
	});

	test("drops the run and build paging of the old resource", () => {
		expect(switchResourcePath(at("/org/o/wks/w/resource/aaa", "?env=production&run=r1&builds=t"), "aaa", "bbb")).toBe(
			"/org/o/wks/w/resource/bbb?env=production",
		);
	});
});
