import { describe, expect, test } from "bun:test";
import { Code, ConnectError } from "@connectrpc/connect";
import { create } from "@bufbuild/protobuf";
import { BadRequestSchema } from "@gen/google/rpc/error_details_pb";
import { auditFilterViolations, auditLink } from "./link";

describe("audit links", () => {
	test("an organization's log drops the System filters", () => {
		const result = auditLink("?org=o1&installation=true&q=hi", undefined, undefined);
		expect(result.search).toBe("q=hi");
		expect(result.dropped.map((f) => f.label)).toEqual(["Organization", "Installation only"]);
	});
	test("the System log keeps an organization and drops installation only beside it", () => {
		const both = auditLink("?org=o1&installation=true", undefined, undefined, "", true);
		expect(both.search).toBe("org=o1");
		expect(both.dropped.map((f) => f.label)).toEqual(["Installation only"]);
		expect(auditLink("?installation=true", undefined, undefined, "", true).dropped).toEqual([]);
	});
	test("keeps usable event types, page tokens, search and page size", () => {
		const result = auditLink(
			"?range=forever&types=resource.created,unknown,secret.set&before=AAAA,BBBB&size=100&q=hello",
			undefined,
			undefined,
		);
		expect(Object.fromEntries(new URLSearchParams(result.search))).toEqual({
			types: "resource.created,secret.set",
			before: "AAAA,BBBB",
			size: "100",
			q: "hello",
		});
		expect(result.dropped.map((f) => [f.label, f.value])).toEqual([
			["Time range", "forever"],
			["Event", "unknown"],
		]);
	});
	test("drops unavailable scope values in the selected workspace", () => {
		const result = auditLink("?res=missing&env=production&size=wat", ["checkout"], ["production"], "shared");
		expect(Object.fromEntries(new URLSearchParams(result.search))).toEqual({ env: "production" });
		expect(result.dropped.map((f) => f.value)).toEqual(["wat", "missing"]);
	});
	test("drops an environment without a workspace", () => {
		expect(auditLink("?env=production", undefined, undefined).dropped).toEqual([
			{ label: "Environment", value: "production", reason: "pick a workspace in the navbar to filter by environment" },
		]);
	});
	test("keeps resource and environment until the navbar's workspace is known", () => {
		expect(auditLink("?res=checkout&env=production", undefined, undefined, null).dropped).toEqual([]);
	});
	test("drops a workspace from the link, since the navbar picks it", () => {
		const result = auditLink("?ws=shared&q=hi", undefined, undefined, "shared");
		expect(result.search).toBe("q=hi");
		expect(result.dropped.map((f) => f.label)).toEqual(["Workspace"]);
	});
	test("the System log drops resource filters", () => {
		expect(auditLink("?res=checkout", undefined, undefined, "", true).dropped.map((f) => f.reason)).toEqual([
			"only an organization's audit log filters by resource",
		]);
	});
	test("waits for loaded metadata before treating an ID as missing", () => {
		expect(auditLink("?res=checkout&env=production", undefined, undefined, "shared").dropped).toEqual([]);
	});
});

test("filter errors require InvalidArgument with non-query field violations", () => {
	const details = [
		{
			desc: BadRequestSchema,
			value: create(BadRequestSchema, {
				fieldViolations: [
					{ field: "query", description: "syntax" },
					{ field: "start_time", description: "outside retention" },
				],
			}),
		},
	];
	expect(
		auditFilterViolations(new ConnectError("bad", Code.InvalidArgument, undefined, details)).map((v) => v.field),
	).toEqual(["start_time"]);
	expect(auditFilterViolations(new ConnectError("bad", Code.Internal, undefined, details))).toEqual([]);
	expect(auditFilterViolations(new Error("bad"))).toEqual([]);
});
