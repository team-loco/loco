import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { ErrorInfoSchema } from "@gen/google/rpc/error_details_pb";
import { EntityScopeSchema, EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { describe, expect, spyOn, test } from "bun:test";

import { logCaughtError, notFound, refetchUnlessMissing, resourceMissing, routeKnown, type Route } from "./not-found";

const ORG = "org-1";
const WS = "ws-1";

function elevationRefusal() {
	return new ConnectError("permission denied", Code.PermissionDenied, undefined, [
		{ desc: ErrorInfoSchema, value: create(ErrorInfoSchema, { reason: "ELEVATION_REQUIRED", domain: "loco.admin" }) },
	]);
}

function scope(entityType: EntityType, entityId: string) {
	return create(EntityScopeSchema, { entityType, entityId, scope: Scope.READ });
}

describe("resourceMissing", () => {
	test("NotFound is missing", () => {
		expect(resourceMissing(new ConnectError("gone", Code.NotFound), false)).toBe(true);
	});

	test("PermissionDenied is missing when the user can read the workspace", () => {
		expect(resourceMissing(new ConnectError("denied", Code.PermissionDenied), true)).toBe(true);
	});

	test("PermissionDenied keeps the error without workspace read", () => {
		expect(resourceMissing(new ConnectError("denied", Code.PermissionDenied), false)).toBe(false);
	});

	test("a refusal that asks for an elevation is not missing", () => {
		expect(resourceMissing(elevationRefusal(), true)).toBe(false);
	});

	test("a refusal that asks for an elevation is not refetched on focus", () => {
		expect(refetchUnlessMissing(false)({ state: { error: elevationRefusal() } })).toBe(false);
		expect(refetchUnlessMissing(false)({ state: { error: new ConnectError("down", Code.Unavailable) } })).toBe(true);
	});

	test("a malformed resource ID is missing", () => {
		expect(resourceMissing(new ConnectError("bad", Code.InvalidArgument), false)).toBe(true);
	});

	test("other errors keep the error", () => {
		expect(resourceMissing(new ConnectError("down", Code.Unavailable), true)).toBe(false);
		expect(resourceMissing(new Error("network"), true)).toBe(false);
	});
});

describe("routeKnown", () => {
	const route: Route = { orgId: ORG, workspaceId: WS, workspaceOrgId: undefined };
	const member = create(EntityScopeSchema, { entityType: EntityType.ORGANIZATION, entityId: ORG, scope: Scope.MEMBER });

	test("a workspace grant makes it known", () => {
		expect(routeKnown(route, [scope(EntityType.WORKSPACE, WS)])).toBe(true);
	});

	test("any resource grant makes it known", () => {
		expect(routeKnown(route, [scope(EntityType.RESOURCE, "res-1")])).toBe(true);
	});

	test("membership in the org makes every workspace in it known", () => {
		expect(routeKnown(route, [member])).toBe(true);
	});

	test("a workspace that belongs to another org is unknown", () => {
		expect(routeKnown({ ...route, workspaceOrgId: "org-2" }, [member])).toBe(false);
		expect(routeKnown({ ...route, workspaceOrgId: ORG }, [member])).toBe(true);
	});

	test("an org page is known only to the org's members", () => {
		const orgPage = { orgId: ORG, workspaceId: undefined, workspaceOrgId: undefined };
		expect(routeKnown(orgPage, [member])).toBe(true);
		expect(routeKnown(orgPage, [scope(EntityType.WORKSPACE, WS)])).toBe(false);
	});

	test("anything else is unknown", () => {
		expect(routeKnown(route, [scope(EntityType.WORKSPACE, "ws-2"), scope(EntityType.ORGANIZATION, "org-2")])).toBe(
			false,
		);
	});
});

describe("logCaughtError", () => {
	test("logs caught errors except the not-found page", () => {
		const log = spyOn(console, "error").mockImplementation(() => undefined);
		const info = { componentStack: "\n    at Page" };
		try {
			notFound();
		} catch (error) {
			logCaughtError(error, info);
		}
		expect(log).not.toHaveBeenCalled();
		const failure = new Error("render failed");
		logCaughtError(failure, info);
		expect(log).toHaveBeenCalledWith(failure, info.componentStack);
		log.mockRestore();
	});
});
