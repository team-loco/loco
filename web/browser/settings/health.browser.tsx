import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { CommandPaletteProvider } from "@/components/shell/CommandMenu";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { KeyboardShortcutsProvider } from "@/components/shell/KeyboardShortcuts";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { ContextProvider } from "@/context/ContextProvider";
import { Resource } from "@/pages/Resource";
import { renderApp } from "../fixture";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { CHECK, DEFAULTS, EAST, WEST, renderSettings, settingsFixture } from "./settings-fixture";

const toggle = () => page.getByRole("switch", { name: "Health check", exact: true });
const field = (name: string) => page.getByRole("textbox", { name, exact: true });
const discard = () => page.getByRole("button", { name: "Discard", exact: true });
const save = () => page.getByRole("button", { name: "Save & redeploy", exact: true });
async function saved() {
	await save().click();
	await expect.element(discard()).not.toBeInTheDocument();
}

test("health errors update while typing and prevent deployment until corrected", async () => {
	const { api } = await renderSettings();
	await expect.element(toggle()).toBeChecked();
	await field("Timeout").fill("30");
	await expect.element(page.getByText("Must be below the interval", { exact: true })).toBeVisible();
	await expect.element(field("Timeout")).toHaveAttribute("aria-invalid", "true");
	await field("Timeout").fill("5");
	await expect.element(page.getByText("Must be below the interval", { exact: true })).not.toBeInTheDocument();
	await field("Interval").fill("5");
	await expect.element(page.getByText("Must be below the interval", { exact: true })).toBeVisible();
	for (const value of ["4", "0"]) {
		await field("Interval").fill(value);
		await expect.element(page.getByText("Whole seconds, at least 5", { exact: true })).toBeVisible();
		await expect.element(field("Interval")).toHaveAttribute("aria-invalid", "true");
	}
	await field("Interval").fill("30");
	await field("Path").fill("nope");
	await expect.element(page.getByText("Start the path with /", { exact: true })).toBeVisible();
	await expect.element(field("Path")).toHaveAttribute("aria-invalid", "true");
	await field("Path").fill("/ready");
	await expect.element(page.getByText("Start the path with /", { exact: true })).not.toBeInTheDocument();
	await field("Timeout").fill("40");
	await save().click();
	await expect.element(save()).toBeDisabled();
	expect(api.requests(DeploymentService, "createDeployment")).toEqual([]);
	await field("Timeout").fill("6");
	await expect.element(save()).toBeEnabled();
	await saved();
	expect(api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec).toMatchObject({
		case: "service",
		value: { healthCheck: { path: "/ready", timeoutSeconds: 6 } },
	});
});

test("disabling health sends explicit removal and adopts the server's replacement", async () => {
	const fixture = settingsFixture();
	fixture.state.override.healthCheck = { ...CHECK, path: "/replacement" };
	await renderSettings(fixture);
	await toggle().click();
	await expect.element(field("Path")).not.toBeInTheDocument();
	await expect.element(page.getByText("Remove health check", { exact: true })).toBeVisible();
	await saved();
	const [request] = fixture.api.requests(DeploymentService, "createDeployment");
	expect(request?.removeHealthCheck).toBe(true);
	expect(request?.spec?.spec.case === "service" ? request.spec.spec.value.healthCheck : null).toBeUndefined();
	await expect.element(toggle()).toBeChecked();
	await expect.element(field("Path")).toHaveValue("/replacement");
});

for (const health of [true, false]) {
	test(`an undeployed resource shows its stored health state (${health}) without allowing edits`, async () => {
		await renderSettings(settingsFixture({ health, deployed: false }));
		await expect.element(page.getByText("The health check can be changed once the service is deployed.")).toBeVisible();
		await expect.element(toggle()).toBeDisabled();
		if (health) {
			await expect.element(toggle()).toBeChecked();
			await expect.element(field("Path")).toHaveValue("/server");
			await expect.element(field("Path")).toBeDisabled();
		} else {
			await expect.element(toggle()).not.toBeChecked();
			await expect.element(field("Path")).not.toBeInTheDocument();
		}
	});
}

test("enabling health uses configured defaults including startup delay and can be reverted", async () => {
	const { api } = await renderSettings(settingsFixture({ health: false }));
	await expect.element(toggle()).not.toBeChecked();
	await expect.element(field("Path")).not.toBeInTheDocument();
	await toggle().click();
	await expect.element(field("Path")).toHaveValue("/healthz");
	await toggle().click();
	await expect.element(discard()).not.toBeInTheDocument();
	await toggle().click();
	await expect.element(page.getByText("Add health check", { exact: true })).toBeVisible();
	await saved();
	const [request] = api.requests(DeploymentService, "createDeployment");
	expect(request?.removeHealthCheck).toBe(false);
	expect(request?.spec?.spec).toMatchObject({ case: "service", value: { healthCheck: DEFAULTS.healthCheck } });
	await expect.element(toggle()).toBeChecked();
});

test("a partial regional save names saved and failed regions, locks through reload, and clears the submitted draft", async () => {
	const fixture = settingsFixture({ regions: [WEST, EAST] });
	fixture.state.failing.add(EAST);
	const reload = fixture.api.hold<{ resource: typeof fixture.state.resource }>();
	fixture.api.on(ResourceService, { getResource: async () => await reload.response });
	await renderSettings(fixture);
	await toggle().click();
	await page
		.getByRole("region", { name: /^Variables/ })
		.getByRole("button", { name: "Add", exact: true })
		.click();
	await page.getByLabelText("Name of new variable", { exact: true }).fill("FEATURE_FLAG");
	await page.getByLabelText("Value of FEATURE_FLAG", { exact: true }).fill("on");
	await save().click();
	await expect.poll(() => fixture.api.requests(ResourceService, "getResource")).toHaveLength(1);
	await expect.element(page.getByRole("button", { name: "Saving…", exact: true })).toBeDisabled();
	await expect.element(toggle()).toBeDisabled();
	await page.getByRole("button", { name: "Overview", exact: true }).click();
	await page.getByRole("button", { name: "Resource settings", exact: true }).click();
	await expect.element(toggle()).toBeDisabled();
	await expect.element(page.getByRole("button", { name: "Saving…", exact: true })).toBeDisabled();
	reload.release({ resource: fixture.state.resource });
	await expect.element(discard()).not.toBeInTheDocument();
	const notice = page.getByRole("status").filter({ hasText: `${EAST}: Region down.` });
	await expect.element(notice).toMatchTextContent(`${EAST}: Region down.`);
	await expect.element(notice).toMatchTextContent("Saved changes in");
	await expect.element(notice).toMatchTextContent(WEST);
	await expect.element(toggle()).toBeChecked();
	await expect.element(toggle()).toBeEnabled();
	const requests = fixture.api.requests(DeploymentService, "createDeployment");
	expect(requests).toHaveLength(2);
	for (const request of requests) {
		expect(request.removeHealthCheck).toBe(true);
		expect(request.spec?.spec).toMatchObject({
			case: "service",
			value: { env: { FEATURE_FLAG: "on", LOG_LEVEL: "info" } },
		});
	}
});

test("toggling mixed health off and on preserves each region's check in a port-only save", async () => {
	const fixture = settingsFixture({ regions: [WEST, EAST] });
	const first = fixture.state.deployments[0]?.spec?.spec;
	if (first?.case !== "service") throw new Error("Missing service");
	first.value.healthCheck = undefined;
	await renderSettings(fixture);
	await expect.element(toggle()).toBeChecked();
	await toggle().click();
	await toggle().click();
	await expect.element(discard()).not.toBeInTheDocument();
	await field("Port").fill("9090");
	await saved();
	const requests = fixture.api.requests(DeploymentService, "createDeployment");
	expect(requests.map((request) => request.regions)).toEqual([[WEST], [EAST]]);
	for (const request of requests) {
		expect(request.removeHealthCheck).toBe(false);
		expect(request.spec?.spec).toMatchObject({ case: "service", value: { port: 9090 } });
		const health = request.spec?.spec.case === "service" ? request.spec.spec.value.healthCheck : null;
		expect(health).toEqual(request.regions[0] === WEST ? undefined : CHECK);
	}
});

test("removing the final check stays removed during a later unrelated save", async () => {
	const { api } = await renderSettings();
	await toggle().click();
	await saved();
	expect(api.requests(DeploymentService, "createDeployment")[0]?.removeHealthCheck).toBe(true);
	await expect.element(toggle()).not.toBeChecked();
	await expect.element(field("Path")).not.toBeInTheDocument();
	await field("Port").fill("9090");
	await saved();
	const request = api.requests(DeploymentService, "createDeployment")[1];
	expect(request?.spec?.spec.case === "service" ? request.spec.spec.value.healthCheck : null).toBeUndefined();
	await expect.element(toggle()).not.toBeChecked();
});

test("typing preserves description trailing spaces and command newlines", async () => {
	await renderSettings();
	await field("Description").click();
	await userEvent.keyboard("description ");
	await expect.element(field("Description")).toHaveValue("description ");
	await field("Command").click();
	await userEvent.keyboard("/serve{Enter}");
	await expect.element(field("Command")).toHaveValue("/serve\n");
});

test("the resource page keeps settings locked across tabs until its refresh reconciles the saved command", async () => {
	const fixture = settingsFixture({ publicAccess: true });
	fixture.state.override.command = ["/other"];
	fixture.state.override.healthCheck = { ...CHECK, path: "/replacement" };
	const reload = fixture.api.hold<{ resource: typeof fixture.state.resource }>();
	let holdReload = false;
	fixture.api
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", email: "tester@example.test" } }) })
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace: { id: "ws-1", orgId: "org-1", name: "Shared", slug: "shared" } }),
		})
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "Production" }],
			}),
		})
		.on(ResourceService, {
			getResource: async () => {
				if (holdReload) return await reload.response;
				return { resource: fixture.state.resource };
			},
			listWorkspaceResources: () => ({ resources: [fixture.state.resource] }),
			listResourceOutputs: () => ({ resources: [] }),
		})
		.on(DomainService, { listAppDomains: () => ({ appDomains: [] }) })
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) })
		.on(EventService, { listEvents: () => ({ events: [] }) })
		.on(ObservabilityService, { queryMetrics: () => ({}) })
		.on(DeploymentService, { queryDeploymentBuckets: () => ({ buckets: [] }) });
	await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<ContextProvider>
					<KeyboardShortcutsProvider>
						<CommandPaletteProvider>
							<Resource />
						</CommandPaletteProvider>
					</KeyboardShortcutsProvider>
				</ContextProvider>
			</ThemeProvider>
		</AuthProvider>,
		{
			api: fixture.api,
			route: "/org/org-1/wks/ws-1/resource/res-1?env=production&tab=settings",
			path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
		},
	);
	await expect.element(toggle()).toBeChecked();
	await page.getByRole("button", { name: "Actions for web.apps.example.test", exact: true }).click();
	await page.getByRole("menuitem", { name: "Edit hostname", exact: true }).click();
	const hostname = field("Hostname for web.apps.example.test");
	await expect.element(hostname).toBeEnabled();
	await field("Command").fill("/serve");
	await toggle().click();
	const reads = fixture.api.requests(ResourceService, "getResource").length;
	holdReload = true;
	await save().click();
	await expect.poll(() => fixture.api.requests(ResourceService, "getResource").length).toBeGreaterThan(reads);
	await expect.element(page.getByRole("button", { name: "Saving…", exact: true })).toBeDisabled();
	await expect.element(hostname).toBeDisabled();
	await expect.element(field("Command")).toBeDisabled();
	await expect.element(toggle()).toBeDisabled();
	await page.getByRole("button", { name: "Overview", exact: true }).click();
	await page.getByRole("button", { name: "Resource settings", exact: true }).click();
	await expect.element(page.getByRole("button", { name: "Saving…", exact: true })).toBeDisabled();
	await expect.element(toggle()).toBeDisabled();
	holdReload = false;
	reload.release({ resource: fixture.state.resource });
	await expect.element(discard()).not.toBeInTheDocument();
	await expect.element(toggle()).toBeEnabled();
	await expect.element(toggle()).toBeChecked();
	await expect.element(field("Path")).toHaveValue("/replacement");
	await expect.element(field("Command")).toHaveValue("/other");
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toMatchObject([
		{ removeHealthCheck: true, spec: { spec: { case: "service", value: { command: ["/serve"] } } } },
	]);
});
