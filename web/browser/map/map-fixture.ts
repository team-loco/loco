/// <reference types="@vitest/browser-playwright" />
import { create } from "@bufbuild/protobuf";
import { ResourceDomainSchema } from "@gen/loco/domain/v1/domain_pb";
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

/** A service the internet can call. */
export function publicService(slug: string) {
	const made = service(slug, ["us-ca-1"]);
	made.domains = [create(ResourceDomainSchema, { environmentId: "env-1", domain: `${slug}.example.test` })];
	return made;
}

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

export const openMap = async (api = mapApi()) => await setup("map", desktop, api);

/** The address that opens the map on its traffic lines. */
export const TRAFFIC = "?env=production&lines=traffic";

export const box = (name: string) => page.getByRole("button", { name: `${name}, Service`, exact: true });
export const internet = () => page.getByRole("group", { name: "Internet" });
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

/** Tells the browser which fingers are on the screen, at places in the test page. */
export async function touch(
	type: "touchStart" | "touchMove" | "touchEnd" | "touchCancel",
	fingers: { x: number; y: number }[] = [],
) {
	// The test page sits, scaled, in a frame of the runner's page, which is what the browser is driven in.
	const frame = window.frameElement!.getBoundingClientRect();
	const scale = frame.width / window.innerWidth;
	const touchPoints = fingers.map(({ x, y }, id) => ({ id, x: frame.left + x * scale, y: frame.top + y * scale }));
	await cdp().send("Input.dispatchTouchEvent", { type, touchPoints });
}

export const middleOf = (element: Element) => {
	const { x, y, width, height } = element.getBoundingClientRect();
	return { x: x + width / 2, y: y + height / 2 };
};

/** A finger drawn from the middle of the element. */
export async function swipe(element: Element, x: number, y: number) {
	const from = middleOf(element);
	const STEPS = 10;
	const moveTo = async (step: number) => {
		await touch("touchMove", [{ x: from.x + (x * step) / STEPS, y: from.y + (y * step) / STEPS }]);
	};
	// Sent together: a finger slow to move off is a hold.
	await Promise.all([touch("touchStart", [from]), moveTo(1)]);
	for (let step = 2; step <= STEPS; step++) await moveTo(step);
	// The finger rests before it lifts: a flick coasts on, and the next touch only stops it.
	await new Promise((resolve) => setTimeout(resolve, 100));
	await touch("touchEnd");
}
