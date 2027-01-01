import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { BadRequestSchema } from "@gen/google/rpc/error_details_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceSchema, ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { type ServiceDraft } from "@/lib/drafts";
import { DraftSheet } from "@/pages/resources/NewService";
import { renderApp } from "../fixture";
import { addTo } from "../settings/settings-fixture";
import {
	ORG,
	WORKSPACE,
	REGION,
	EAST,
	OFFLINE,
	DOMAIN,
	IMAGE,
	PINNED,
	env,
	key,
	base,
	config,
	regionInventory,
	draft as makeDraft,
	serviceFixture,
	renderService,
} from "./service-fixture";

const field = (name: string) => page.getByRole("textbox", { name, exact: true });
const drawer = () => page.getByRole("dialog", { name: "shop", exact: true });
const deploy = () => page.getByRole("button", { name: "Deploy shop", exact: true });
const saved = () => JSON.parse(localStorage.getItem(key) ?? "[]") as ServiceDraft[];
const slugsAsked = (api: ReturnType<typeof serviceFixture>["api"]) =>
	api.requests(ResourceService, "getResource").flatMap((r) => (r.key.case === "slugKey" ? [r.key.value.slug] : []));
async function expand(name: string) {
	const button = page.getByRole("button", { name: new RegExp(`^${name}\\b`) });
	await button.click();
	await expect.element(button).toHaveAttribute("aria-expanded", "true");
	return button;
}

test("the draft keeps an increase made right before autoscaling and deploys with it", async () => {
	const api = serviceFixture().api;
	const draft = makeDraft({ isPublic: false, port: "8080" });
	localStorage.setItem(key, JSON.stringify([draft]));
	await renderApp(<DraftSheet orgId={ORG} workspaceId={WORKSPACE} env={env} draftId={draft.id} />, { api });
	await page.getByRole("button", { name: /^Scaling/ }).click();
	await page.getByRole("button", { name: "Increase replicas", exact: true }).click();
	await page.getByRole("switch", { name: "Autoscaling", exact: true }).click();
	await expect.element(page.getByText("Autoscaling, 2 to 3 replicas per region")).toBeVisible();
	const stored = JSON.parse(localStorage.getItem(key) ?? "[]") as ServiceDraft[];
	expect(stored[0]?.edits).toMatchObject({ replicas: 2, maxReplicas: 3 });

	await page.getByRole("button", { name: "Deploy shop" }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const [created] = api.requests(ResourceService, "createResource");
	const [deployed] = api.requests(DeploymentService, "createDeployment");
	for (const request of [created?.spec?.spec, deployed?.spec?.spec]) {
		expect(request?.case === "service" ? request.value.regions[REGION] : undefined).toMatchObject({
			minReplicas: 2,
			maxReplicas: 3,
		});
	}
});

test("a new image derives its draft name and looks up only the first candidate name, once, while it is free", async () => {
	const { api, router } = await renderService();
	const ask = page.getByRole("dialog", { name: "New resource", exact: true });
	const image = field("Container image");
	await expect.element(image).toHaveFocus();
	await expect.element(ask.getByRole("button", { name: "Continue", exact: true })).toBeDisabled();
	await expect.element(field("Name")).not.toBeInTheDocument();
	await image.fill("not an image!");
	await expect
		.element(ask.getByText("Use registry/repository:tag or an @sha256 digest.", { exact: true }))
		.toBeVisible();
	// A lookup starts after the 300 ms typing pause.
	await new Promise((resolve) => setTimeout(resolve, 600));
	expect(slugsAsked(api)).toEqual([]);
	await image.fill(IMAGE);
	await expect.element(field("Name")).toHaveValue("shop");
	await ask.getByRole("button", { name: "Continue", exact: true }).click();
	await expect.element(drawer()).toBeVisible();
	await expect.element(field("Container image")).toHaveValue(IMAGE);
	await expect.element(page.getByRole("button", { name: REGION, exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("draft")).toBe(saved()[0]?.id);
	expect(api.requests(ResourceService, "listWorkspaceResources").filter((r) => r.pageSize === 200)).toHaveLength(0);
	// A lookup by the drawer starts after the 300 ms typing pause.
	await new Promise((resolve) => setTimeout(resolve, 600));
	expect(slugsAsked(api)).toEqual(["shop"]);
});

test("a new image skips a name a local draft holds and one the workspace holds", async () => {
	localStorage.setItem(key, JSON.stringify([makeDraft()]));
	const service = serviceFixture();
	service.state.resources = [
		create(ResourceSchema, { id: "res-two", name: "shop-2", slug: "shop-2", type: ResourceType.SERVICE }),
	];
	const { api } = await renderService(service);
	await field("Container image").fill(IMAGE);
	await expect.element(field("Name")).toHaveValue("shop-3");
	expect(slugsAsked(api).slice(0, 2)).toEqual(["shop-2", "shop-3"]);
	expect(new Set(slugsAsked(api)).size).toBe(slugsAsked(api).length);
});

test("deploying a draft refreshes the resource lists once, without the empty state in between", async () => {
	const fixture = serviceFixture();
	const draft = makeDraft({ isPublic: false, port: "8080" });
	const { api } = await renderService(fixture, draft);
	await expect.element(deploy()).toBeEnabled();
	await expect.poll(() => api.requests(ResourceService, "listWorkspaceResources").length).toBeGreaterThan(0);
	const services = () =>
		api
			.requests(ResourceService, "listWorkspaceResources")
			.filter((r) => r.type === ResourceType.SERVICE && r.pageSize === 25);
	const before = services().length;
	await deploy().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	await expect.element(page.getByText("Deploying", { exact: false }).first()).toBeVisible();
	await new Promise((resolve) => setTimeout(resolve, 500));
	expect(services().length - before).toBeLessThanOrEqual(1);
});

test("typing an image name looks up names after pauses, not once per key", async () => {
	const { api } = await renderService();
	const image = field("Container image");
	await image.click();
	await userEvent.keyboard(IMAGE);
	await expect.element(field("Name")).toHaveValue("shop");
	await expect.poll(() => slugsAsked(api).at(-1)).toBe("shop");
	// A slow runner can leave a pause between keys; asking per key would send one per name typed so far.
	expect(slugsAsked(api).length).toBeLessThanOrEqual(5);
});

test("Continue waits for the lookup of the current name", async () => {
	const fixture = serviceFixture();
	const lookup = fixture.api.hold<{ resource: undefined }>();
	fixture.api.on(ResourceService, {
		getResource: async (request) => {
			if (request.key.case === "slugKey") return await lookup.response;
			return {};
		},
	});
	await renderService(fixture);
	await field("Container image").fill(IMAGE);
	const ask = page.getByRole("dialog", { name: "New resource", exact: true });
	await expect.element(field("Name")).toHaveValue("shop");
	await expect.element(ask.getByRole("button", { name: "Continue", exact: true })).toBeDisabled();
	lookup.release({ resource: undefined });
	await expect.element(ask.getByRole("button", { name: "Continue", exact: true })).toBeEnabled();
});

test("configuration loading hides replica controls until real defaults arrive", async () => {
	const fixture = serviceFixture();
	const held = fixture.api.hold<typeof config>();
	fixture.api.on(ConfigService, { getConfig: async () => await held.response });
	await renderService(fixture, makeDraft());
	await expect.element(page.getByRole("status", { name: "Loading draft", exact: true })).toBeVisible();
	await expect.element(page.getByRole("group", { name: "Replicas", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByText("Use at most 0 replicas per region", { exact: true })).not.toBeInTheDocument();
	held.release(config);
	await expand("Scaling");
	await expect.element(page.getByRole("group", { name: "Replicas", exact: true })).toBeVisible();
});

test("delayed region inventory preserves a draft's chosen region, and an unavailable selection can be removed", async () => {
	const fixture = serviceFixture();
	const held = fixture.api.hold<{ regions: typeof regionInventory }>();
	fixture.api.on(ResourceService, { listRegions: async () => await held.response });
	await renderService(fixture, makeDraft({ regions: [REGION, "ap-south-1"] }));
	await expect.poll(() => fixture.api.requests(ResourceService, "listRegions").length).toBeGreaterThan(0);
	expect(saved()[0]?.edits.regions).toEqual([REGION, "ap-south-1"]);
	held.release({ regions: [regionInventory[0]!] });
	await expect.element(page.getByRole("button", { name: REGION, exact: true })).toHaveAttribute("aria-pressed", "true");
	const missing = page.getByRole("button", { name: "ap-south-1 No cluster in this region", exact: true });
	await expect.element(missing).toBeEnabled();
	await expect.element(missing).toHaveAttribute("aria-pressed", "true");
	await missing.click();
	await expect.element(missing).not.toBeInTheDocument();
	await expect.element(page.getByText("Choose at least one region")).not.toBeInTheDocument();
});

test("an image typed before supporting scopes arrive keeps its derived name", async () => {
	const fixture = serviceFixture();
	const held = fixture.api.hold<{ scopes: { scope: Scope; entityType: EntityType }[] }>();
	fixture.api.on(TokenService, { getScopes: async () => await held.response });
	await renderService(fixture);
	await field("Container image").click();
	await userEvent.keyboard("ghcr.io/acme/early:1");
	held.release({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] });
	await expect.element(field("Name")).toHaveValue("early");
	await expect.element(field("Container image")).toHaveValue("ghcr.io/acme/early:1");
});

test("image completion preserves a hovered port explanation and nested Escape leaves the draft open", async () => {
	const fixture = serviceFixture();
	const held = fixture.api.hold<{ image: string }>();
	fixture.api.on(DeploymentService, { resolveImage: async () => await held.response });
	await renderService(fixture, makeDraft());
	const info = page.getByRole("button", { name: "About the container port", exact: true });
	const popup = page.getByRole("dialog", { name: "Container port", exact: true });
	await info.hover();
	await expect.element(popup).toMatchTextContent("The port your application listens on inside the container.");
	held.release({ image: PINNED });
	await expect.element(page.getByText("Checking the image…", { exact: true })).not.toBeInTheDocument();
	await expect.element(popup).toBeVisible();
	await page.getByRole("button", { name: /^Size per replica/ }).hover();
	await expect.element(popup).not.toBeInTheDocument();
	await info.click();
	await expect.element(popup).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(popup).not.toBeInTheDocument();
	await expect.element(drawer()).toBeVisible();
	info.element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.element(popup).toBeVisible();
	await userEvent.keyboard("{Escape}");
});

test("draft identity, worker addresses, region selection and domain validation follow edits", async () => {
	await renderService(serviceFixture(), makeDraft());
	await page.getByRole("button", { name: "Internal", exact: true }).click();
	await expect
		.element(page.getByText("Without a port, this runs as a worker with no internal address.", { exact: true }))
		.toBeVisible();
	await field("Port").fill("8080");
	await expect.element(page.getByText("http://shop", { exact: true })).toBeVisible();
	await expect
		.element(page.getByText("Reachable at http://shop inside the workspace in Production.", { exact: true }))
		.toBeVisible();
	await expect.element(field("Description")).toHaveValue("");
	await expect.element(field("Description")).toHaveAttribute("placeholder", "Add a description");
	await expect.element(page.getByText("Optional. Shown under the name in lists.")).not.toBeInTheDocument();
	await field("Name").fill("renamed-shop");
	await expect.element(page.getByRole("dialog", { name: "renamed-shop", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Deploy renamed-shop", exact: true })).toBeVisible();
	expect(saved()[0]?.name).toBe("renamed-shop");
	await field("Name").fill("");
	await field("Description").click();
	await expect.element(field("Name")).toHaveValue("renamed-shop");
	await field("Name").fill("shop");
	const lastRegion = page.getByRole("button", { name: REGION, exact: true });
	await expect.element(lastRegion).toBeDisabled();
	await expect.element(lastRegion).toHaveAttribute("aria-pressed", "true");
	await page.getByRole("heading", { name: "Regions", exact: true }).hover();
	await expect.element(lastRegion).toHaveAttribute("title", "A resource needs at least one region");
	lastRegion.element().focus();
	await expect.element(lastRegion).toHaveFocus();
	await userEvent.keyboard("{Shift>}{Tab}{/Shift}{Tab}");
	await expect.element(lastRegion).toHaveFocus();
	await userEvent.keyboard(" ");
	await expect.element(lastRegion).toHaveAttribute("aria-pressed", "true");
	await expect.element(page.getByRole("button", { name: `${OFFLINE} Offline`, exact: true })).toBeDisabled();
	const east = page.getByRole("button", { name: `${EAST} degraded`, exact: true });
	await expect.element(east).toBeEnabled();
	await east.click();
	await expect.element(east).toHaveAttribute("aria-pressed", "true");
	east.element().focus();
	await userEvent.keyboard(" ");
	await expect.element(east).toHaveAttribute("aria-pressed", "false");
	await page.getByRole("button", { name: "Public", exact: true }).click();
	await page.getByRole("button", { name: `App domain: ${DOMAIN}`, exact: true }).click();
	const domain = page.getByRole("menuitemradio", { name: new RegExp(`^${DOMAIN.replaceAll(".", "\\.")}`) });
	await expect.element(domain.getByText(REGION, { exact: true })).toBeVisible();
	await expect.element(domain.getByText("healthy", { exact: true })).not.toBeInTheDocument();
	await expect.element(domain.getByText(EAST, { exact: true })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await expect
		.element(page.getByRole("button", { name: "Public", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	await expect.element(field("Subdomain")).toHaveValue("shop");
	await expect.element(page.getByText(`shop.${DOMAIN} is available`, { exact: true })).toBeVisible();
	await field("Subdomain").fill("x".repeat(64));
	await expect.element(page.getByText("Use at most 63 characters", { exact: true })).toBeVisible();
	await field("Subdomain").fill("shop");
	await field("Port").fill("");
	await deploy().click();
	await expect.element(drawer().getByRole("alert")).toMatchTextContent(/port/i);
});

test("sizing, variables, health and command edits survive closing and remounting and reach both create requests", async () => {
	const fixture = serviceFixture();
	fixture.api.on(ResourceService, {
		createResource: (request) => {
			const spec = request.spec?.spec;
			if (spec?.case === "service" && spec.value.healthCheck?.intervalSeconds === 0) {
				throw new ConnectError("invalid health check", Code.InvalidArgument, undefined, [
					{
						desc: BadRequestSchema,
						value: create(BadRequestSchema, {
							fieldViolations: [
								{
									field: "spec.service.health_check.interval_seconds",
									description: "must be greater than or equal to 1",
								},
							],
						}),
					},
				]);
			}
			return { resourceId: "res-1" };
		},
	});
	const rendered = await renderService(fixture, makeDraft({ isPublic: false, port: "8080" }));
	const scaling = await expand("Scaling");
	await expect.element(page.getByRole("button", { name: "Decrease replicas", exact: true })).toBeDisabled();
	await page.getByRole("button", { name: "Increase replicas", exact: true }).click();
	await expect.element(scaling).toMatchTextContent("2 replicas per region");
	await expect.element(page.getByText("Runs exactly 2 per region.", { exact: true })).not.toBeInTheDocument();
	const size = await expand("Size per replica");
	const cpu = page.getByRole("slider", { name: "CPU", exact: true });
	const memory = page.getByRole("slider", { name: "Memory", exact: true });
	await expect.element(cpu).toHaveAttribute("max", "4");
	await expect.element(memory).toHaveAttribute("max", "5");
	cpu.element().focus();
	await userEvent.keyboard("{Home}{ArrowRight}{ArrowRight}");
	await expect.element(cpu).toHaveAttribute("aria-valuetext", "0.5 vCPU");
	const rail = drawer().element().querySelectorAll<HTMLElement>(".dsl-rail")[1];
	if (rail === undefined) throw new Error("Missing memory track");
	const box = rail.getBoundingClientRect();
	await page.elementLocator(rail).click({ position: { x: box.width - 3, y: box.height / 2 } });
	await expect.element(memory).toHaveAttribute("aria-valuetext", "4 Gi");
	memory.element().focus();
	await userEvent.keyboard("{Home}{ArrowRight}{ArrowRight}{ArrowRight}");
	await expect.element(memory).toHaveAttribute("aria-valuetext", "1 Gi");
	await expect.element(size).toMatchTextContent("0.5 vCPU, 1 Gi");
	const variablesHeader = await expand("Variables");
	const pasteButton = page.getByRole("button", { name: "Paste .env", exact: true });
	await pasteButton.click();
	const paste = field("Paste .env");
	await expect.element(pasteButton).toHaveAttribute("aria-expanded", "true");
	const panelId = pasteButton.element().getAttribute("aria-controls");
	expect(panelId).toBeTruthy();
	await expect.element(page.elementLocator(document.getElementById(panelId ?? "")!)).toBeVisible();
	pasteButton.element().focus();
	await userEvent.keyboard(" ");
	await expect.element(paste).not.toBeInTheDocument();
	await userEvent.keyboard(" ");
	await expect.element(paste).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Add", exact: true }).last()).toBeDisabled();
	await paste.fill('# billing\n\nexport STRIPE_API_KEY="sk_test"\nLOG_LEVEL=debug\nnot a variable\nLOG_LEVEL=info');
	await page.getByRole("button", { name: "Add 2", exact: true }).click();
	await expect.element(paste).not.toBeInTheDocument();
	const variables = page.getByRole("list", { name: "Variables", exact: true });
	await expect.element(variablesHeader).toMatchTextContent("2 variables");
	const names = variables.getByRole("textbox", { name: "Variable name", exact: true });
	await expect.element(names.nth(0)).toHaveValue("STRIPE_API_KEY");
	await expect.element(names.nth(1)).toHaveValue("LOG_LEVEL");
	await expect.element(page.getByLabelText("Value of LOG_LEVEL", { exact: true })).toHaveValue("info");
	await expect.element(page.getByLabelText("Value of STRIPE_API_KEY", { exact: true })).toHaveValue("sk_test");
	await page.getByLabelText("Value of STRIPE_API_KEY", { exact: true }).fill("${{ secrets.STRIPE_API_KEY }}");
	const add = drawer().getByRole("button", { name: "Add", exact: true });
	await add.click();
	await expect.element(names.nth(2)).toHaveFocus();
	await names.nth(2).fill("1EXTRA");
	await add.click();
	await page.getByLabelText("Value of variable", { exact: true }).fill("orphan");
	await expect
		.element(variables.getByRole("listitem").nth(2))
		.toMatchTextContent("Use letters, digits and _, not starting with a digit");
	await expect.element(variables.getByRole("listitem").nth(3)).toMatchTextContent("Enter a name for this value");
	await expect.poll(() => variables.element().querySelectorAll("[data-invalid]").length).toBe(2);
	await deploy().click();
	await expect.element(drawer().getByRole("alert")).toHaveTextContent("Fix the 2 highlighted variables");
	await page.getByRole("button", { name: "Remove 1EXTRA", exact: true }).click();
	await page.getByRole("button", { name: "Remove variable", exact: true }).click();
	await expect.element(variables.getByRole("listitem")).toHaveLength(2);
	await add.click();
	await names.nth(2).fill("EMPTY_FLAG");
	await expect.poll(() => variables.element().querySelectorAll("[data-invalid]").length).toBe(0);
	await expect.element(variablesHeader).toMatchTextContent("3 variables");
	const health = page.getByRole("switch", { name: "Health check", exact: true });
	await expect.element(health).not.toBeChecked();
	await expect.element(field("Interval, sec")).not.toBeInTheDocument();
	await health.click();
	await expect.element(field("Path")).toHaveValue("/healthz");
	await health.click();
	await expect.element(field("Interval, sec")).not.toBeInTheDocument();
	await health.click();
	await field("Interval, sec").fill("1x5");
	await expect.element(field("Interval, sec")).toHaveValue("15");
	await field("Timeout, sec").fill("15");
	await expect.element(page.getByText("Must be below the interval", { exact: true }).first()).toBeVisible();
	await expect.element(field("Timeout, sec")).toHaveAttribute("aria-invalid", "true");
	await field("Timeout, sec").fill("4");
	await expect.element(page.getByText("Must be below the interval", { exact: true })).not.toBeInTheDocument();
	await field("Fail after, checks").fill("6");
	const command = await expand("Start command");
	await addTo("Arguments").click();
	await field("Arguments 1").fill("-text=hello world");
	await addTo("Arguments").click();
	await field("Arguments 2").fill("-listen=:8080");
	await expect.element(command).toMatchTextContent("-text=hello world -listen=:8080");
	await expect.element(page.getByText("To production", { exact: true })).toBeVisible();
	await rendered.unmount();
	rendered.queryClient.clear();
	await renderService(fixture, saved()[0]);
	for (const name of ["Scaling", "Size per replica", "Variables"]) {
		await expect
			.element(page.getByRole("button", { name: new RegExp(`^${name}\\b`) }))
			.toHaveAttribute("aria-expanded", "false");
		await expand(name);
	}
	await expect
		.element(page.getByLabelText("Value of STRIPE_API_KEY", { exact: true }))
		.toHaveValue("${{ secrets.STRIPE_API_KEY }}");
	await expect.element(memory).toHaveAttribute("aria-valuetext", "1 Gi");
	await expect
		.element(page.getByRole("group", { name: "Replicas", exact: true }).getByText("2", { exact: true }))
		.toBeVisible();
	await expect.element(health).toBeChecked();
	await expect.element(field("Interval, sec")).toHaveValue("15");
	await expect.element(command).toMatchTextContent("-text=hello world -listen=:8080");
	await field("Interval, sec").fill("0");
	await deploy().click();
	await expect
		.element(drawer().getByRole("alert"))
		.toHaveTextContent("Health check interval: Must be greater than or equal to 1");
	expect(fixture.api.requests(ResourceService, "createResource")).toHaveLength(1);
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	await field("Interval, sec").fill("15");
	await deploy().click();
	await expect.poll(() => fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const created = fixture.api.requests(ResourceService, "createResource").at(-1);
	const [deployed] = fixture.api.requests(DeploymentService, "createDeployment");
	expect(created).toMatchObject({ name: "shop", environmentId: env.id, workspaceId: WORKSPACE });
	expect(created?.spec?.spec).toMatchObject({
		case: "service",
		value: {
			routing: { port: 8080 },
			regions: { [REGION]: { enabled: true, cpu: "500m", memory: "1Gi", minReplicas: 2, maxReplicas: 2 } },
		},
	});
	expect(deployed?.spec?.spec).toMatchObject({
		case: "service",
		value: {
			build: { image: PINNED },
			port: 8080,
			regions: {
				[REGION]: { minReplicas: 2, maxReplicas: 2, cpu: "500m", memory: "1Gi", scalers: { enabled: false } },
			},
			env: { STRIPE_API_KEY: "${{ secrets.STRIPE_API_KEY }}", LOG_LEVEL: "info", EMPTY_FLAG: "" },
			args: ["-text=hello world", "-listen=:8080"],
			command: [],
			healthCheck: { path: "/healthz", intervalSeconds: 15, timeoutSeconds: 4, failureThreshold: 6 },
		},
	});
});

test("draft table actions and filters reopen the same locally saved draft", async () => {
	const { router } = await renderService(serviceFixture(), makeDraft({ isPublic: false, port: "8080" }));
	await field("Description").fill("local description");
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("draft")).toBe(null);
	await expect.element(drawer()).not.toBeInTheDocument();
	const row = page.getByRole("row").filter({ has: page.getByRole("link", { name: "shop", exact: true }) });
	await expect.element(row.getByText("Not deployed yet", { exact: true })).toBeVisible();
	await expect.element(row.getByText("Draft", { exact: true })).toBeVisible();
	await expect.element(row.getByText(/^[a-z]+-[a-z]+-\d/)).toBeVisible();
	await expect.element(row.getByRole("checkbox")).not.toBeInTheDocument();
	await expect.element(row.getByRole("button")).toHaveLength(2);
	await row.getByRole("button", { name: "Actions for shop", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: "Discard draft", exact: true })).toBeVisible();
	await page.getByRole("menuitem", { name: "Edit draft", exact: true }).click();
	await expect.element(drawer()).toBeVisible();
	await expect.element(field("Description")).toHaveValue("local description");
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("draft")).toBe(null);
	const all = page.getByRole("group", { name: "Filter by status", exact: true });
	await expect.element(all.getByRole("button", { name: /^All/ }).getByText("0", { exact: true })).toBeVisible();
	await all.getByRole("button", { name: /^Draft\b/ }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("status")).toBe("draft");
	await expect.element(row).toBeVisible();
	await router.navigate(`${base}/resources?env=production`);
	await expect.element(page.getByRole("heading", { name: "Resources", exact: true })).toBeVisible();
	await expect.element(drawer()).not.toBeInTheDocument();
	await expect.element(row).toBeVisible();
	await expect
		.element(row.getByRole("link", { name: "shop", exact: true }))
		.toHaveAttribute("href", expect.stringContaining(`${base}/resources?`));
	row.getByRole("link", { name: "shop", exact: true }).element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.element(drawer()).toBeVisible();
});

test("storage failures report once until a successful write permits another notification", async () => {
	await renderService(
		serviceFixture(),
		makeDraft({ isPublic: false, vars: [{ id: "var-1", key: "LOG_LEVEL", value: "info" }] }),
	);
	await expand("Variables");
	const value = page.getByLabelText("Value of LOG_LEVEL", { exact: true });
	const failure = page.getByText("Couldn't save changes to this draft", { exact: true });
	const setItem = localStorage.setItem.bind(localStorage);
	const spy = vi.spyOn(Storage.prototype, "setItem");
	onTestFinished(() => {
		spy.mockRestore();
	});
	for (let attempt = 0; attempt < 2; attempt++) {
		spy.mockImplementation(function (this: Storage, name, content) {
			if (name === key) throw new DOMException("full", "QuotaExceededError");
			setItem(name, content);
		});
		await value.click();
		await userEvent.keyboard("{End}abc");
		await expect.element(failure).toHaveLength(1);
		await expect.element(value).toHaveValue("info");
		spy.mockImplementation(setItem);
		await userEvent.keyboard("{End}x");
		await expect.element(value).toHaveValue("infox");
		await value.fill("info");
		await expect.element(failure).not.toBeInTheDocument();
	}
});

test("image validation and resource creation errors retain a retryable draft without premature creation", async () => {
	const fixture = serviceFixture();
	let resourceFailed = false;
	fixture.api.on(ResourceService, {
		createResource: () => {
			if (resourceFailed) throw new ConnectError("Resource creation unavailable", Code.Unavailable);
			return { resourceId: "res-1" };
		},
	});
	fixture.api.on(DeploymentService, {
		resolveImage: ({ image }) => {
			if (image.endsWith(":missing"))
				throw new ConnectError(
					`Image "${image}" was not found. Check the repository and tag or digest.`,
					Code.InvalidArgument,
				);
			if (image.endsWith(":invalid"))
				throw new ConnectError("Invalid image reference. Use a repository with a tag or digest.", Code.InvalidArgument);
			return { image: PINNED };
		},
	});
	await renderService(fixture, makeDraft({ isPublic: false, port: "8080" }));
	await field("Container image").fill("registry.example.com/acme/shop:invalid");
	await expect
		.element(page.getByText("Invalid image reference. Use a repository with a tag or digest.", { exact: true }))
		.toBeVisible();
	await expect.element(drawer().getByRole("alert")).not.toBeInTheDocument();
	await field("Container image").fill("UPPER/Case");
	const lowercase = page.getByText("Use lowercase letters in the image reference", { exact: true });
	await expect.element(lowercase).toHaveLength(1);
	await deploy().click();
	await expect.element(lowercase).toHaveLength(1);
	await expect.element(drawer().getByRole("alert")).not.toBeInTheDocument();
	const missing = "registry.example.com/acme/shop:missing";
	await field("Container image").fill(missing);
	await expect
		.element(
			page.getByText(`Image "${missing}" was not found. Check the repository and tag or digest.`, { exact: true }),
		)
		.toBeVisible();
	expect(fixture.api.requests(ResourceService, "createResource")).toHaveLength(0);
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	await field("Container image").fill(IMAGE);
	await expect.element(page.getByText("Checking the image…", { exact: true })).not.toBeInTheDocument();
	expect(saved()[0]?.image).toBe(IMAGE);
	resourceFailed = true;
	await deploy().click();
	await expect.element(drawer().getByRole("alert")).toHaveTextContent("Resource creation unavailable.");
	await expect.element(deploy()).toBeEnabled();
	await expect.element(drawer().getByRole("link", { name: "Open resource", exact: true })).not.toBeInTheDocument();
	expect(saved()).toHaveLength(1);
});

test("a pending deploy disables submission, reuses the pinned image and opens the resource", async () => {
	const fixture = serviceFixture();
	const held = fixture.api.hold<{ deploymentId: string }>();
	fixture.api.on(DeploymentService, { createDeployment: async () => await held.response });
	const { router } = await renderService(fixture, makeDraft({ isPublic: false, port: "8080" }));
	await expect.poll(() => fixture.api.requests(DeploymentService, "resolveImage")).toHaveLength(1);
	await expect.element(page.getByText("Checking the image…", { exact: true })).not.toBeInTheDocument();
	await deploy().click();
	await expect.element(deploy()).toBeDisabled();
	const spinner = deploy().element().querySelector("[data-slot=spinner]");
	if (spinner === null) throw new Error("Pending deploy has no loading indicator");
	await expect.element(page.elementLocator(spinner)).toBeVisible();
	await expect.poll(() => fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(new URLSearchParams(router.state.location.search).get("draft")).toBe("draft-1");
	const request = fixture.api.requests(DeploymentService, "createDeployment")[0];
	expect(request?.spec?.spec).toMatchObject({ case: "service", value: { build: { image: PINNED } } });
	expect(fixture.api.requests(DeploymentService, "resolveImage")).toHaveLength(1);
	held.release({ deploymentId: "dep-created" });
	await expect.element(drawer()).not.toBeInTheDocument();
	expect(router.state.location.pathname).toBe(`${base}/resource/res-1`);
	expect(saved()).toHaveLength(0);
});

test("a failed first rollout preserves the failure detail, replica, log links and autoscaling request", async () => {
	const fixture = serviceFixture();
	fixture.state.failed = true;
	await renderService(fixture, makeDraft({ isPublic: false, port: "8080" }));
	await expand("Scaling");
	await page.getByRole("button", { name: "Increase replicas", exact: true }).click();
	await page.getByRole("switch", { name: "Autoscaling", exact: true }).click();
	await expect
		.element(page.getByText("Adds replicas when average CPU stays above 70%.", { exact: true }))
		.toBeVisible();
	await expect.element(page.getByRole("slider", { name: "CPU target (%)", exact: true })).toHaveValue("70");
	const increase = page.getByRole("button", { name: "Increase maximum replicas", exact: true });
	await increase.click();
	await expect.element(increase).toBeDisabled();
	await page.getByRole("button", { name: "Decrease maximum replicas", exact: true }).click();
	await deploy().click();
	const panel = page.getByRole("region", { name: "Deploy failed", exact: true });
	await expect
		.element(panel.getByRole("alert").getByText("ImagePullBackOff: manifest unknown", { exact: false }).first())
		.toBeVisible();
	await expect
		.element(panel.getByRole("region", { name: "Replicas", exact: true }).getByText("Failing", { exact: true }))
		.toBeVisible();
	await expect.element(panel.getByRole("link", { name: /^Open in Logs/ })).toHaveLength(1);
	await panel.getByRole("button", { name: /^Deploy\s*,/ }).click();
	await expect
		.element(panel.getByRole("alert").getByRole("link", { name: /^Open in Logs/ }))
		.toHaveAttribute("href", expect.stringContaining("q=replica%3Aservice-new-1"));
	expect(fixture.api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec).toMatchObject({
		case: "service",
		value: { regions: { [REGION]: { minReplicas: 2, maxReplicas: 3, scalers: { enabled: true, cpuTarget: 70 } } } },
	});
});

test("one deployment request opens two rollout lanes for a multi-region service", async () => {
	const fixture = serviceFixture();
	await renderService(fixture, makeDraft({ isPublic: false, port: "8080", regions: [REGION, EAST] }));
	await deploy().click();
	const panel = page.getByRole("region", { name: "Deploying", exact: true });
	await expect.element(panel).toHaveLength(1);
	const lanes = panel.getByRole("list", { name: "Regions", exact: true }).getByRole("listitem");
	await expect.element(lanes).toHaveLength(2);
	await expect.element(lanes.nth(0)).toMatchTextContent(REGION);
	await expect.element(lanes.nth(1)).toMatchTextContent(EAST);
	const requests = fixture.api.requests(DeploymentService, "createDeployment");
	expect(requests).toHaveLength(1);
	expect(requests[0]?.regions.toSorted()).toEqual([REGION, EAST].toSorted());
	expect(requests[0]?.environmentId).toBe(env.id);
	await expect
		.element(panel.getByRole("button", { name: /^Deploy\s*,/ }).first())
		.toHaveAttribute("aria-expanded", "true");
	const version = panel.getByRole("region", { name: "Replicas", exact: true });
	await expect.element(version.getByText("service-new-1", { exact: true })).toBeVisible();
	await expect.element(version.getByText("worker-east-1", { exact: true })).toBeVisible();
	await expect.element(version.getByText("Starting", { exact: true })).toBeVisible();
});

test("a read-only member cannot create or see owner drafts, and empty telemetry explains the next step", async () => {
	const fixture = serviceFixture();
	fixture.api.on(TokenService, {
		getScopes: () => ({ scopes: [{ entityType: EntityType.WORKSPACE, entityId: WORKSPACE, scope: Scope.READ }] }),
	});
	localStorage.setItem(key, JSON.stringify([makeDraft()]));
	const { router } = await renderService(fixture);
	await expect
		.element(page.getByRole("dialog").getByText("You can't create resources here", { exact: true }))
		.toBeVisible();
	await page
		.getByRole("dialog", { name: "New resource", exact: true })
		.getByRole("button", { name: "Close", exact: true })
		.last()
		.click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("new")).toBe(null);
	await expect.element(page.getByRole("dialog", { name: "New resource", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("heading", { name: "You can't create resources here" })).toBeVisible();
	await expect.element(page.getByText("shop", { exact: true })).not.toBeInTheDocument();
	await router.navigate(`${base}?env=production`);
	await expect.element(page.getByRole("heading", { name: "You can't create resources here" })).toBeVisible();
	await expect.element(page.getByText("shop", { exact: true })).not.toBeInTheDocument();
	for (const view of ["logs", "metrics", "traces"]) {
		await router.navigate(`${base}/observability?view=${view}&env=production`);
		await expect.element(page.getByText(`No ${view} yet`, { exact: true })).toBeVisible();
	}
	expect(fixture.api.requests(ResourceService, "createResource")).toHaveLength(0);
});

test("a narrow stale draft can be kept or discarded, and new names detect collisions and validate display names", async () => {
	await page.viewport(390, 844);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	const fixture = serviceFixture();
	fixture.state.resources = [
		create(ResourceSchema, { id: "res-other", workspaceId: WORKSPACE, name: "shop", slug: "shop" }),
	];
	const { router } = await renderService(fixture, makeDraft());
	await expect
		.element(drawer().getByRole("note"))
		.toHaveTextContent(
			"shop already uses this name or slug in this workspace. Deploying this draft will fail; discard it and start again with another name.",
		);
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("draft")).toBe(null);
	await expect.element(drawer()).not.toBeInTheDocument();
	const row = page
		.getByRole("row")
		.filter({ has: page.getByRole("link", { name: "shop", exact: true }), hasText: "Not deployed yet" });
	await row.getByRole("button", { name: "Actions for shop", exact: true }).click();
	await page.getByRole("menuitem", { name: "Discard draft", exact: true }).click();
	await page
		.getByRole("alertdialog", { name: "Discard shop?", exact: true })
		.getByRole("button", { name: "Cancel", exact: true })
		.click();
	await expect.element(row).toBeVisible();
	await row.getByRole("link", { name: "shop", exact: true }).click();
	await drawer().getByRole("button", { name: "Discard draft", exact: true }).click();
	await page
		.getByRole("alertdialog", { name: "Discard shop?", exact: true })
		.getByRole("button", { name: "Discard draft", exact: true })
		.click();
	await expect.element(page.getByText("Discarded shop", { exact: true })).toBeVisible();
	expect(saved()).toHaveLength(0);
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("draft")).toBe(null);
	await router.navigate(`${base}/resources?env=production&new=1`);
	await field("Container image").fill(IMAGE);
	await expect.element(field("Name")).toHaveValue("shop-2");
	for (const name of ["shop", "SHOP"]) {
		await field("Name").fill(name);
		await expect.element(page.getByText(`${name} already exists in this workspace`, { exact: true })).toBeVisible();
	}
	// The existing shop slug also collides with a display name that transliterates to it.
	await field("Name").fill("Shöp");
	await expect
		.element(page.getByText("Too close to an existing name in this workspace", { exact: true }))
		.toBeVisible();
	for (const name of ["QA Echo", "🚀 Rocket Launch", " Café Orders ", "Zürich"]) {
		await field("Name").fill(name);
		await expect.element(field("Name")).toHaveAttribute("aria-invalid", "false");
	}
	for (const [name, message] of [
		["🚀", "Include a letter from a to z"],
		["7 Cart", "Start the name with a letter"],
		["localhost", "localhost is reserved"],
		["a".repeat(64), "Use at most 63 characters"],
		["   ", "Enter a name"],
	]) {
		await field("Name").fill(name ?? "");
		await expect.element(page.getByText(message ?? "", { exact: true })).toBeVisible();
	}
});

test("the address shows no missing-domain error until the domain list has answered", async () => {
	const fixture = serviceFixture();
	const held = fixture.api.hold<{ appDomains: { domain: string; regions: string[] }[] }>();
	fixture.api.on(DomainService, { listAppDomains: async () => await held.response });
	await renderService(fixture, makeDraft());
	await expect.element(field("Name")).toBeVisible();
	await expect.element(page.getByText("No app domain is served in every selected region")).not.toBeInTheDocument();
	held.release({ appDomains: [] });
	await expect.element(page.getByText("No app domain is served in every selected region")).toBeVisible();
});

test("the address shows no missing-domain error when the domain list failed to load", async () => {
	const fixture = serviceFixture();
	fixture.api.on(DomainService, {
		listAppDomains: () => {
			throw new ConnectError("unavailable", Code.Unavailable);
		},
	});
	await renderService(fixture, makeDraft());
	await expect.element(field("Name")).toBeVisible();
	await expect.element(page.getByText("Couldn’t load the domains")).toBeVisible();
	await expect.element(page.getByText("No app domain is served in every selected region")).not.toBeInTheDocument();
});
