import { create } from "@bufbuild/protobuf";
import { ResourceSchema, ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { expect, onTestFinished } from "vitest";
import { cdp, page } from "vitest/browser";

import { dashboardApi, desktop, setup } from "../dashboard/dashboard-fixture";

export const service = (slug: string, regions: string[]) =>
	create(ResourceSchema, {
		id: `res-${slug}`,
		workspaceId: "wks-1",
		slug,
		name: slug,
		type: ResourceType.SERVICE,
		environments: [
			{
				environmentId: "env-1",
				spec: {
					spec: {
						case: "service",
						value: { regions: Object.fromEntries(regions.map((region) => [region, { enabled: true }])) },
					},
				},
			},
		],
	});

export const WEB = service("web", ["us-ca-1", "eu-de-1"]);
export const API = service("api", ["us-ca-1"]);

export const reading = (key: string) => ({
	resources: [
		{ resourceSlug: "api", usedBy: [{ resourceSlug: "web", references: [{ variable: "API_URL", key }] }] },
		{ resourceSlug: "web" },
	],
});

export function mapApi(key = "PUBLIC_URL", resources = [WEB, API]) {
	return dashboardApi().on(ResourceService, {
		listWorkspaceResources: () => ({ resources }),
		listResourceOutputs: () => reading(key),
	});
}

/** The address that opens the map on its variables lines. */
export const VARIABLES = "?env=production&lines=variables";

export const openMap = async (api = mapApi()) => await setup("map", desktop, api, VARIABLES);

/** Turns the dashboard widget to its variables lines. */
export const showVariables = async () => {
	await page.getByRole("group", { name: "Lines" }).getByRole("button", { name: "Variables", exact: true }).click();
};

export const box = (name: string) => page.getByRole("button", { name: `${name}, Service`, exact: true });
export const lines = (kind: string) => document.querySelectorAll(`[data-line="${kind}"]`).length;

export const chain = ["a", "b", "c", "d"];
/** Each slug reads the one after it. */
export const inTurn = (slugs: string[]) => ({
	resources: slugs.slice(1).map((slug, i) => ({ resourceSlug: slug, usedBy: [{ resourceSlug: slugs[i]! }] })),
});
export const chainApi = (resources = chain.map((slug) => service(slug, ["us-ca-1"]))) =>
	mapApi("PUBLIC_URL", resources).on(ResourceService, { listResourceOutputs: () => inTurn(chain) });

export const scroller = () => page.getByRole("region", { name: "Map" }).element();

/** The API as someone who can read the workspace and change nothing sees it. */
export const asReader = (api: ReturnType<typeof mapApi>) =>
	api.on(TokenService, {
		getScopes: () => ({
			scopes: [{ entityType: EntityType.WORKSPACE, entityId: "wks-1", scope: Scope.READ }],
		}),
	});

/** Runs the rest of the test as a device whose main pointer is a finger. */
export async function touchScreen() {
	await cdp().send("Emulation.setTouchEmulationEnabled", { enabled: true });
	onTestFinished(async () => {
		await cdp().send("Emulation.setTouchEmulationEnabled", { enabled: false });
	});
	expect(matchMedia("(pointer: coarse)").matches).toBe(true);
}
