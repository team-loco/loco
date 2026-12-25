import { ClockFormat, ColorMode, ColorTheme, TimeDisplay } from "@gen/loco/user/v1/preferences_pb";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, onTestFinished, test, vi } from "vitest";
import { act } from "react";
import { flushSync } from "react-dom";
import { notifyManager } from "@tanstack/react-query";
import { Audit } from "@/pages/Audit";
import { AuditService } from "@gen/loco/audit/v1/audit_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { page, userEvent } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { WorkspaceService, WorkspaceSchema } from "@gen/loco/workspace/v1/workspace_pb";
import { EnvironmentKind, EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WebhookService } from "@gen/loco/webhook/v1/webhook_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { Settings, PersonalSettings } from "@/pages/Settings";
import { Webhooks } from "@/pages/Webhooks";
import { Organizations } from "@/pages/Organizations";
import { Tokens } from "@/pages/Tokens";
import { AppRoutes } from "@/App";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { Toaster } from "@/components/design/Sonner";
import { pageImporters } from "@/lib/lazy-pages";
import { FakeApi, renderConsole, renderApp } from "../fixture";

const base = "/org/org-1/wks/ws-1";
const workspace = create(WorkspaceSchema, {
	id: "ws-1",
	orgId: "org-1",
	name: "shared",
	createdAt: timestampFromMs(Date.now()),
	description: "",
	resourceCount: 0,
});
function fixture(member = false, orgScope = true, nameless = false) {
	return new FakeApi()
		.on(UserService, {
			whoAmI: () => ({ user: { id: "user-1", name: nameless ? "" : "Olivia Owner", email: "nameless@acme.test" } }),
			listSessions: () => ({}),
		})
		.on(TokenService, {
			getScopes: () => ({
				scopes: orgScope
					? (member ? [Scope.READ] : [Scope.READ, Scope.WRITE, Scope.ADMIN]).map((scope) => ({
							entityType: EntityType.ORGANIZATION,
							entityId: "org-1",
							scope,
						}))
					: [{ entityType: EntityType.WORKSPACE, entityId: "ws-1", scope: Scope.READ }],
			}),
			listTokens: () => ({}),
		})
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }),
			getOrg: () => ({ organization: { id: "org-1", name: "acme", createdAt: timestampFromMs(Date.now()) } }),
			listOrgMembers: () => ({}),
			listOrgPeople: () => ({}),
			getOrgLimits: () => ({}),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace }),
			listOrgWorkspaces: () => ({ workspaces: [workspace], totalCount: 1 }),
			listWorkspaceMembers: () => ({}),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "ws-1", name: "Production EU", slug: "production" }],
			}),
		})
		.on(ResourceService, { listWorkspaceResources: () => ({}), listOrgResources: () => ({}) })
		.on(ConfigService, { getConfig: () => ({}) })
		.on(WebhookService, {
			listWebhooks: () => ({}),
			createWebhook: () => {
				throw new ConnectError("use an https URL with a host name", Code.InvalidArgument);
			},
		});
}
async function setup(scope = "workspace", member = false, orgScope = true, api = fixture(member, orgScope)) {
	await page.viewport(1280, 900);
	return await renderConsole(<Settings />, {
		api,
		route: `${base}/settings?scope=${scope}`,
		path: "/org/:orgId/wks/:workspaceId/settings",
	});
}
function descriptions(input: Element) {
	return (input.getAttribute("aria-describedby") ?? "")
		.split(/\s+/)
		.filter(Boolean)
		.map((id) => {
			const target = document.getElementById(id);
			if (target === null) throw new Error("Missing describedby target");
			return target.textContent;
		});
}
const name = () => page.getByRole("textbox", { name: "Name", exact: true });
const discard = () => page.getByRole("button", { name: "Discard", exact: true });

test("settings mounting during navigation preserves the destination URL", async () => {
	await page.viewport(1280, 900);
	const api = fixture().on(AuditService, { listAudit: () => ({ records: [] }) });
	const events = api.hold<never>();
	api.on(EventService, {
		listEvents: () => ({ events: [] }),
		async *streamEvents() {
			yield await events.response;
		},
	});
	const sibling = { ...workspace, name: "sibling" };
	const other = { ...workspace, id: "ws-other", name: "other" };
	api.on(WorkspaceService, {
		getWorkspace: ({ workspaceId }) => ({ workspace: [other, sibling].find((w) => w.id === workspaceId) }),
		listOrgWorkspaces: ({ pageSize }) => ({ workspaces: [other, sibling].slice(0, pageSize || 2) }),
	});
	const orgs = api.hold<{ orgs: { id: string; name: string }[] }>();
	api.on(OrgService, { listUserOrgs: async () => await orgs.response });
	const settings = api.hold<typeof import("@/pages/Settings")>();
	const audit = api.hold<typeof import("@/pages/Audit")>();
	const settingsImporter = vi.spyOn(pageImporters, "Settings").mockImplementation(async () => await settings.response);
	const auditImporter = vi.spyOn(pageImporters, "Audit").mockImplementation(async () => await audit.response);
	notifyManager.setNotifyFunction((callback) => {
		flushSync(callback);
	});
	onTestFinished(() => {
		settingsImporter.mockRestore();
		auditImporter.mockRestore();
		notifyManager.setNotifyFunction((callback) => {
			callback();
		});
	});
	history.replaceState(null, "", `${base}/settings`);
	await routes(api, `${base}/settings?scope=workspace`);
	const link = page.getByRole("link", { name: "Audit log", exact: true });
	await expect.element(link).toBeVisible();
	vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
	vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
	try {
		await act(async () => {
			await link.click();
			settings.release({ Settings, PersonalSettings });
			await settings.response;
			orgs.release({ orgs: [{ id: "org-1", name: "acme" }] });
			await orgs.response;
			await vi.runAllTimersAsync();
		});
		await act(async () => {
			audit.release({ Audit });
			await audit.response;
			await vi.runAllTimersAsync();
		});
	} finally {
		vi.unstubAllGlobals();
		vi.useRealTimers();
	}
	expect(location.pathname + location.search).toBe("/org/org-1/audit");
	await expect.element(page.getByRole("table", { name: "Audit events", exact: true })).toBeVisible();
	await expect.poll(() => api.requests(AuditService, "listAudit").length).toBeGreaterThan(0);
	for (const request of api.requests(AuditService, "listAudit")) expect(request.workspaceId).toBe(sibling.id);
});

for (const scope of ["workspace", "org"])
	for (const member of [false, true]) {
		test(`${scope} fields have unique labels, descriptions and access (${member ? "member" : "owner"})`, async () => {
			await setup(scope, member);
			await expect.element(name()).toHaveValue(scope === "workspace" ? "shared" : "acme");
			await expect.element(page.getByText("Created", { exact: true }).first()).toBeVisible();
			const input = name().element() as HTMLInputElement;
			expect(input.labels).toHaveLength(1);
			expect(descriptions(input)).toEqual([]);
			if (member) await expect.element(name()).toBeDisabled();
			else {
				await page.elementLocator(input.labels![0]!).click();
				await expect.element(name()).toHaveFocus();
				await name().fill("");
				const error = scope === "workspace" ? "Use 1–63 characters." : "Use 1–100 characters.";
				await expect.element(page.getByText(error, { exact: true })).toBeVisible();
				await expect.element(name()).toHaveAttribute("aria-invalid", "true");
				expect(descriptions(input)).toContain(error);
				await discard().click();
				await expect.element(name()).toHaveValue(scope === "workspace" ? "shared" : "acme");
				await expect.element(name()).toHaveAttribute("aria-invalid", "false");
				expect(descriptions(input)).not.toContain(error);
			}
			if (scope === "workspace") {
				const description = page.getByRole("textbox", { name: "Description", exact: true });
				const field = description.element() as HTMLTextAreaElement;
				expect(field.labels).toHaveLength(1);
				expect(descriptions(field).join(" ")).toContain("256");
				expect(field.id).not.toBe(input.id);
				if (member) await expect.element(description).toBeDisabled();
				else {
					await description.fill("😀😀");
					await expect.element(page.getByText("2 / 256", { exact: true })).toBeVisible();
					await discard().click();
					await expect.element(description).toHaveValue("");
					await page.elementLocator(field.labels[0]!).click();
					await expect.element(description).toHaveFocus();
					await name().click();
					await userEvent.keyboard("{Tab}");
					await expect.element(description).toHaveFocus();
				}
			}
		});
	}

test("workspace search initializes from the URL, switching scope clears it, and workspace rows open settings", async () => {
	const api = fixture();
	const { router } = await renderConsole(<Settings />, {
		api,
		route: `${base}/settings?scope=org&q=zzz`,
		path: "/org/:orgId/wks/:workspaceId/settings",
	});
	await expect.element(page.getByPlaceholder("Search workspaces", { exact: true })).toHaveValue("zzz");
	const scopes = page.getByRole("group", { name: "Settings for" });
	await scopes.getByRole("button", { name: "Workspace", exact: true }).click();
	await expect.element(page.getByPlaceholder("storefront", { exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).has("q")).toBe(false);
	await scopes.getByRole("button", { name: "Organization", exact: true }).click();
	const workspaces = page.getByRole("region", { name: "Workspaces", exact: true });
	await expect.element(workspaces.getByRole("button", { name: "Next page", exact: true })).toBeDisabled();
	await workspaces
		.getByRole("row")
		.filter({ has: page.getByRole("link", { name: "shared", exact: true }) })
		.click();
	await expect.element(page.getByPlaceholder("storefront", { exact: true })).toBeVisible();
	await expect
		.element(scopes.getByRole("button", { name: "Workspace", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
});

test("missing organization scope explains denial and personal/workspace switches update the URL", async () => {
	const { router } = await setup("org", true, false);
	await expect.element(page.getByText("Organization settings need admin access", { exact: true })).toBeVisible();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("scope")).toBe("workspace");
	const scopes = page.getByRole("group", { name: "Settings for", exact: true });
	await expect.element(scopes.getByRole("button", { name: "Organization", exact: true })).not.toBeInTheDocument();
	await scopes.getByRole("button", { name: "Personal", exact: true }).click();
	await expect
		.element(scopes.getByRole("button", { name: "Personal", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	expect(new URLSearchParams(router.state.location.search).get("scope")).toBe("personal");
	await scopes.getByRole("button", { name: "Workspace", exact: true }).click();
	await expect
		.element(scopes.getByRole("button", { name: "Workspace", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	expect(new URLSearchParams(router.state.location.search).get("scope")).toBe("workspace");
});

test("a nameless profile shows email without unsaved changes and time preferences survive remount", async () => {
	const api = fixture(false, true, true);
	const options = { api, route: "/profile", path: "*" };
	const rendered = await renderConsole(<PersonalSettings />, options);
	await expect.element(name()).toHaveAttribute("placeholder", "Your name");
	await expect.element(name()).toHaveValue("nameless@acme.test");
	await expect.element(page.getByText("Unsaved changes")).not.toBeInTheDocument();
	const time = () => page.getByRole("region", { name: "Date and time", exact: true });
	await time()
		.getByRole("group", { name: "Time zone", exact: true })
		.getByRole("button", { name: "UTC", exact: true })
		.click();
	await time().getByRole("button", { name: "12-hour", exact: true }).click();
	await expect.element(time().getByRole("time")).toMatchTextContent(/\d+:\d{2}:\d{2}\.\d{3} (AM|PM) UTC/);
	await expect
		.poll(() => api.preferences.account)
		.toMatchObject({ timeDisplay: TimeDisplay.UTC, clockFormat: ClockFormat.CLOCK_FORMAT_12_HOUR });
	await rendered.unmount();
	await renderConsole(<PersonalSettings />, options);
	await expect
		.element(time().getByRole("button", { name: "UTC", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	await expect
		.element(time().getByRole("button", { name: "12-hour", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	await time().getByRole("button", { name: "24-hour", exact: true }).click();
	await expect.element(time().getByRole("time")).toMatchTextContent(/\d{2}:\d{2}:\d{2}\.\d{3} UTC/);
});

test("environment drafts count Unicode characters, revert dirty state and validate names", async () => {
	await setup();
	await page.getByRole("button", { name: "Edit Production EU", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Edit Production EU", exact: true });
	const save = dialog.getByRole("button", { name: "Save", exact: true });
	await expect.element(save).toBeDisabled();
	const description = dialog.getByRole("textbox", { name: "Description", exact: true });
	await description.fill("😀");
	await expect.element(dialog.getByText("1 / 256", { exact: true })).toBeVisible();
	await description.fill("Customer traffic");
	await expect.element(save).toBeEnabled();
	await description.fill("");
	await expect.element(save).toBeDisabled();
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await page.getByRole("button", { name: "New environment", exact: true }).click();
	const createButton = page.getByRole("button", { name: "Create", exact: true });
	for (const [typed, error] of [
		["production eu", "production eu already exists in this workspace"],
		["Production", "Too close to an existing name in this workspace"],
		["🚀", "Include a letter from a to z"],
	]) {
		await name().fill(typed!);
		await expect.element(page.getByText(error!, { exact: true })).toBeVisible();
		await expect.element(createButton).toBeDisabled();
	}
});

test("webhook focus restores after dismissal and errors describe its uniquely labeled URL", async () => {
	await renderConsole(<Webhooks />, {
		api: fixture(),
		route: `${base}/webhooks`,
		path: "/org/:orgId/wks/:workspaceId/webhooks",
	});
	const opener = page.getByRole("button", { name: "New webhook", exact: true }).first();
	await opener.click();
	await userEvent.keyboard("{Escape}");
	await expect.element(opener).toHaveFocus();
	await userEvent.keyboard("{Enter}");
	await page.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(opener).toHaveFocus();
	await opener.click();
	await expect.element(page.getByRole("textbox", { name: "Name (optional)", exact: true })).toHaveFocus();
	const url = page.getByRole("textbox", { name: "Endpoint URL", exact: true });
	const input = url.element() as HTMLInputElement;
	expect(input.labels).toHaveLength(1);
	expect(descriptions(input)).toEqual([]);
	await url.fill("https://hooks.invalid/rejected");
	await page.getByRole("button", { name: "Create webhook", exact: true }).click();
	await expect.element(page.getByText("Use an https URL with a host name.", { exact: true })).toBeVisible();
	await expect.element(url).toHaveAttribute("aria-invalid", "true");
	expect(descriptions(input)).toContain("Use an https URL with a host name.");
	await url.fill("https://hooks.invalid/loco");
	await expect.element(url).toHaveAttribute("aria-invalid", "false");
	expect(descriptions(input)).not.toContain("Use an https URL with a host name.");
	await page.getByRole("button", { name: "Choose events", exact: true }).click();
	await expect.element(page.getByRole("button", { name: "Create webhook", exact: true })).toBeDisabled();
	await expect.element(page.getByText("None chosen yet", { exact: true })).toBeVisible();
	const picker = page.getByRole("group", { name: "Events to send", exact: true });
	const builds = picker.getByRole("checkbox", { name: /^Builds / });
	const deployments = picker.getByRole("checkbox", { name: /^Deployments / });
	await expect.element(builds).toHaveAccessibleName(/^Builds \d+ events$/);
	await expect.element(builds).not.toBeChecked();
	await builds.click();
	await expect.element(builds).toBeChecked();
	await picker.getByRole("button", { name: "Show builds events", exact: true }).click();
	const failed = picker.getByRole("checkbox", { name: "build.failed", exact: true });
	await expect.element(failed).toBeChecked();
	await failed.click();
	await expect.element(failed).not.toBeChecked();
	await expect.element(builds).toHaveAttribute("aria-checked", "mixed");
	await expect.element(builds).toHaveAccessibleName(/^Builds \d+ of \d+$/);
	const [chosen, total] = (builds.element().getAttribute("aria-label") ?? "").replace("Builds ", "").split(" of ");
	expect(Number(chosen)).toBe(Number(total) - 1);
	await expect.element(page.getByText(new RegExp(`^${chosen} of \\d+ events$`))).toBeVisible();
	await picker.getByRole("button", { name: "Show deployments events", exact: true }).click();
	await expect.element(failed).not.toBeInTheDocument();
	await expect
		.element(picker.getByRole("button", { name: "Hide deployments events", exact: true }))
		.toHaveAttribute("aria-expanded", "true");
	await deployments.click();
	await expect.element(deployments).toBeChecked();
	await deployments.click();
	await expect.element(deployments).not.toBeChecked();
	await expect.element(builds).toHaveAttribute("aria-checked", "mixed");
});

for (const kind of ["organization", "workspace", "token"] as const)
	test(`${kind} creation focuses its name and restores focus on Escape`, async () => {
		localStorage.setItem("loco:active-org:v1", "org-1");
		localStorage.setItem("loco:active-workspace:v1", "ws-1");
		const targets = {
			organization: { ui: <Organizations />, route: "/organizations" },
			workspace: { ui: <Settings />, route: `${base}/settings?scope=org` },
			token: { ui: <Tokens />, route: "/tokens" },
		};
		const { ui, route } = targets[kind];
		await renderConsole(ui, {
			api: fixture(),
			route,
			path: kind === "workspace" ? "/org/:orgId/wks/:workspaceId/settings" : "*",
		});
		const opener = page.getByRole("button", { name: `New ${kind}`, exact: true }).first();
		await opener.click();
		await expect.element(name()).toHaveFocus();
		if (kind === "workspace") {
			const dialog = page.getByRole("dialog", { name: "New workspace in acme", exact: true });
			await expect.element(dialog.getByText("A workspace is a project inside acme.", { exact: false })).toBeVisible();
			await expect.element(dialog.getByRole("button", { name: "Close", exact: true })).not.toBeInTheDocument();
			await expect.element(dialog.getByText("Organization", { exact: true })).not.toBeInTheDocument();
		}
		await userEvent.keyboard("{Escape}");
		await expect.element(opener).toHaveFocus();
	});

test("linked token creation previews its normalized name and custom expiry, then clears the URL on dismissal", async () => {
	localStorage.setItem("loco:active-org:v1", "org-1");
	localStorage.setItem("loco:active-workspace:v1", "ws-1");
	const { router } = await renderConsole(<Tokens />, { api: fixture(), route: "/tokens?new=1", path: "*" });
	const dialog = page.getByRole("dialog", { name: "New token", exact: true });
	await dialog.getByRole("textbox", { name: "Name", exact: true }).fill("CI Deploy");
	await expect.element(dialog.getByRole("textbox", { name: "Name", exact: true })).toHaveValue("CI Deploy");
	await expect.element(dialog.getByText("Saved as ci-deploy")).toBeVisible();
	await expect.element(dialog.getByRole("button", { name: "Create token", exact: true })).toBeDisabled();
	await dialog.getByRole("button", { name: "Custom", exact: true }).click();
	await expect.element(dialog.getByRole("button", { name: "Expires at date", exact: true })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => new URLSearchParams(router.state.location.search).has("new")).toBe(false);
});

async function routes(api: FakeApi, route = "/org/org-1/settings") {
	return await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<Toaster />
				<AppRoutes />
			</ThemeProvider>
		</AuthProvider>,
		{ api, route, path: "*" },
	);
}

test("direct organization settings resolve their own workspace without an organization list, and empty organizations return to the list", async () => {
	localStorage.setItem("loco:active-org:v1", "stale-org");
	localStorage.setItem("loco:active-workspace:v1", "stale-workspace");
	const api = fixture();
	api.on(OrgService, {
		listUserOrgs: () => {
			throw new ConnectError("list unavailable", Code.Unavailable);
		},
	});
	const rendered = await routes(api);
	await expect.element(name()).toHaveValue("acme");
	expect(rendered.router.state.location.pathname).toBe(`${base}/settings`);
	expect(new URLSearchParams(rendered.router.state.location.search).get("scope")).toBe("org");
	await rendered.unmount();
	const empty = fixture();
	empty.on(WorkspaceService, { listOrgWorkspaces: () => ({ workspaces: [] }) });
	const next = await routes(empty);
	await expect.element(page.getByRole("heading", { name: "Organizations", exact: true })).toBeVisible();
	expect(next.router.state.location.pathname).toBe("/organizations");
});

for (const [color, colorTheme] of [
	["neobrutal", ColorTheme.NEOBRUTAL],
	["catppuccin", ColorTheme.CATPPUCCIN],
	["mint", ColorTheme.MINT],
] as const) {
	test(`account mode selection applies Dark in ${color}`, async () => {
		const api = fixture();
		api.preferences.account = { colorMode: ColorMode.LIGHT, colorTheme };
		await setup("workspace", false, true, api);
		expect(document.documentElement.classList.contains("dark")).toBe(false);
		expect(document.documentElement.dataset["theme"]).toBe(color);
		await page.getByRole("button").filter({ hasText: "Olivia Owner" }).click();
		const mode = page.getByRole("radiogroup", { name: "Mode", exact: true });
		await mode.getByRole("radio", { name: "Dark", exact: true }).click();
		await expect.poll(() => api.preferences.account.colorMode).toBe(ColorMode.DARK);
		await expect.poll(() => document.documentElement.classList.contains("dark")).toBe(true);
	});
}

test("settings without a scope normalize the URL to the workspace", async () => {
	history.replaceState(null, "", `${base}/settings`);
	const { router } = await renderConsole(<Settings />, {
		api: fixture(),
		route: `${base}/settings`,
		path: "/org/:orgId/wks/:workspaceId/settings",
	});
	await expect
		.element(
			page
				.getByRole("group", { name: "Settings for", exact: true })
				.getByRole("button", { name: "Workspace", exact: true }),
		)
		.toHaveAttribute("aria-pressed", "true");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("scope")).toBe("workspace");
});

test("a new environment copies services from the picked environment, and starts empty by default", async () => {
	await page.viewport(1280, 900);
	const api = fixture().on(EnvironmentService, {
		createEnvironment: () => ({ environmentId: "env-2" }),
		listEnvironments: () => ({
			environments: [
				{ id: "env-1", workspaceId: "ws-1", name: "Production EU", slug: "production" },
				{ id: "env-p", workspaceId: "ws-1", name: "pr-7", slug: "pr-7", kind: EnvironmentKind.PREVIEW },
			],
		}),
	});
	await renderConsole(<Settings />, {
		api,
		route: `${base}/settings?scope=workspace`,
		path: "/org/:orgId/wks/:workspaceId/settings",
	});
	const createFrom = async (source?: string) => {
		await page.getByRole("button", { name: "New environment", exact: true }).click();
		await name().fill("Staging");
		const picker = page.getByRole("button", { name: "Copy services from", exact: true });
		await expect.element(picker).toHaveTextContent("Nothing, start empty");
		if (source !== undefined) {
			await picker.click();
			await expect.element(page.getByRole("option", { name: "pr-7", exact: true })).not.toBeInTheDocument();
			await page.getByRole("option", { name: source, exact: true }).click();
		}
		await page.getByRole("button", { name: "Create", exact: true }).click();
	};
	await createFrom("Production EU");
	await expect.poll(() => api.requests(EnvironmentService, "createEnvironment")).toHaveLength(1);
	await createFrom();
	await expect.poll(() => api.requests(EnvironmentService, "createEnvironment")).toHaveLength(2);
	expect(api.requests(EnvironmentService, "createEnvironment").map((r) => [r.name, r.sourceEnvironmentId])).toEqual([
		["Staging", "env-1"],
		["Staging", undefined],
	]);
});
