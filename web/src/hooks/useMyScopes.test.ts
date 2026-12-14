import { describe, expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { EntityScopeSchema, EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { hasOrganizationMembership, holdsScope } from "./useMyScopes";

const ORG = "organization";

describe("organization membership", () => {
	test("accepts every granted organization capability and system capability", () => {
		for (const scope of [Scope.MEMBER, Scope.READ, Scope.WRITE, Scope.ADMIN]) {
			expect(
				hasOrganizationMembership(
					[create(EntityScopeSchema, { entityType: EntityType.ORGANIZATION, entityId: ORG, scope })],
					ORG,
				),
			).toBe(true);
			expect(
				hasOrganizationMembership([create(EntityScopeSchema, { entityType: EntityType.SYSTEM, scope })], ORG),
			).toBe(true);
		}
	});
	test("does not infer organization membership from narrower access or another organization", () => {
		for (const entityType of [EntityType.WORKSPACE, EntityType.RESOURCE, EntityType.USER]) {
			expect(
				hasOrganizationMembership([create(EntityScopeSchema, { entityType, entityId: ORG, scope: Scope.ADMIN })], ORG),
			).toBe(false);
		}
		expect(
			hasOrganizationMembership(
				[create(EntityScopeSchema, { entityType: EntityType.ORGANIZATION, entityId: "other", scope: Scope.ADMIN })],
				ORG,
			),
		).toBe(false);
		expect(
			hasOrganizationMembership(
				[create(EntityScopeSchema, { entityType: EntityType.ORGANIZATION, entityId: ORG })],
				ORG,
			),
		).toBe(false);
		expect(hasOrganizationMembership([], ORG)).toBe(false);
	});
});

describe("held scopes", () => {
	const grant = (entityType: EntityType, entityId: string, scope: Scope) =>
		create(EntityScopeSchema, { entityType, entityId, scope });

	test("a system read scope holds read only", () => {
		const scopes = [grant(EntityType.SYSTEM, "", Scope.READ)];
		expect(holdsScope(scopes, ORG, "ws", Scope.READ)).toBe(true);
		expect(holdsScope(scopes, ORG, "ws", Scope.WRITE)).toBe(false);
		expect(holdsScope(scopes, ORG, "ws", Scope.ADMIN)).toBe(false);
	});
	test("a system admin scope holds every scope", () => {
		const scopes = [grant(EntityType.SYSTEM, "", Scope.ADMIN)];
		for (const scope of [Scope.READ, Scope.WRITE, Scope.ADMIN]) {
			expect(holdsScope(scopes, ORG, "ws", scope)).toBe(true);
		}
	});
	test("write held alone does not hold read, and admin held alone does not hold write", () => {
		const write = [grant(EntityType.WORKSPACE, "ws", Scope.WRITE)];
		expect(holdsScope(write, ORG, "ws", Scope.WRITE)).toBe(true);
		expect(holdsScope(write, ORG, "ws", Scope.READ)).toBe(false);
		const admin = [grant(EntityType.ORGANIZATION, ORG, Scope.ADMIN)];
		expect(holdsScope(admin, ORG, "", Scope.ADMIN)).toBe(true);
		expect(holdsScope(admin, ORG, "ws", Scope.WRITE)).toBe(false);
	});
	test("a scope held on the organization or workspace reaches the resource under it", () => {
		expect(holdsScope([grant(EntityType.ORGANIZATION, ORG, Scope.WRITE)], ORG, "ws", Scope.WRITE, "res")).toBe(true);
		expect(holdsScope([grant(EntityType.WORKSPACE, "ws", Scope.WRITE)], ORG, "ws", Scope.WRITE, "res")).toBe(true);
		expect(holdsScope([grant(EntityType.RESOURCE, "res", Scope.WRITE)], ORG, "ws", Scope.WRITE, "res")).toBe(true);
		expect(holdsScope([grant(EntityType.RESOURCE, "res", Scope.WRITE)], ORG, "ws", Scope.WRITE, "other")).toBe(false);
		expect(holdsScope([grant(EntityType.RESOURCE, "res", Scope.WRITE)], ORG, "ws", Scope.WRITE)).toBe(false);
	});
});
