import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Route, Routes } from "react-router";
import { DashboardRedirect } from "@/pages/DashboardRedirect";
import { expect, onTestFinished, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrgPersonSchema, OrgService } from "@gen/loco/org/v1/org_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { RetentionSection } from "@/pages/settings/RetentionSection";
import { WorkspaceSchema, WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Organizations } from "@/pages/Organizations";
import { Team } from "@/pages/Team";
import { FakeApi, renderConsole } from "../fixture";

const workspaces = [
	{ id: "ws-shared", name: "shared", orgId: "org-acme" },
	{ id: "ws-sibling", name: "sibling", orgId: "org-acme" },
];
const people = ["Olivia Owner", "Max Member"].map((name, i) =>
	create(OrgPersonSchema, {
		person: {
			case: "member",
			value: {
				user: { id: i === 0 ? "owner" : "member", name },
				scopes: i === 0 ? ["read", "write", "admin"] : ["read"],
				joinedAt: timestampFromDate(new Date("2026-01-01T12:00:00Z")),
			},
		},
		workspaces: [{ workspaceId: "ws-shared", workspaceName: "shared", scopes: ["read"] }],
	}),
);
function orgApi(admin = true) {
	return new FakeApi()
		.on(UserService, {
			whoAmI: () => ({ user: { id: admin ? "owner" : "member", name: admin ? "Olivia Owner" : "Max Member" } }),
		})
		.on(TokenService, {
			getScopes: () => ({
				scopes: (admin ? [Scope.READ, Scope.WRITE, Scope.ADMIN] : [Scope.READ]).map((scope) => ({
					entityType: EntityType.ORGANIZATION,
					entityId: "org-acme",
					scope,
				})),
			}),
		})
		.on(ConfigService, { getConfig: () => ({}) })
		.on(OrgService, {
			listUserOrgs: (request) => ({
				orgs:
					request.name && request.name.toLowerCase() !== "acme"
						? []
						: [{ id: "org-acme", name: "acme", workspaceCount: 2n, memberCount: 3n }],
			}),
			getOrgLimits: () => ({
				limits: { limits: { logRetentionDays: 365, traceRetentionDays: 365, metricRetentionDays: 365 } },
			}),
			getOrg: () => ({ organization: { id: "org-acme", name: "acme" } }),
			listOrgPeople: () => ({ people, memberCount: 2, totalCount: 2 }),
		})
		.on(WorkspaceService, {
			getWorkspace: (request) => ({ workspace: workspaces.find((ws) => ws.id === request.workspaceId) }),
			listOrgWorkspaces: (request) => ({
				workspaces: workspaces.filter((ws) => ws.name.includes(request.query.toLowerCase())),
				totalCount: 2,
			}),
		});
}
async function organizations(admin = true, route = "/organizations") {
	return await renderConsole(
		<Routes>
			<Route path="/organizations" element={<Organizations />} />
			<Route path="/dashboard" element={<DashboardRedirect />} />
			<Route path="/org/:orgId/wks/:workspaceId" element={<h1>Workspace</h1>} />
		</Routes>,
		{ api: orgApi(admin), route },
	);
}
async function team(api = orgApi(), search = "") {
	return await renderConsole(<Team />, { api, route: `/org/org-acme/team${search}`, path: "/org/:orgId/team" });
}

test("organization names validate duplicate, case, whitespace, Unicode and length before creation", async () => {
	const { api, router } = await organizations(true, "/organizations?new=1");
	const dialog = page.getByRole("dialog", { name: "New organization", exact: true });
	const name = dialog.getByRole("textbox", { name: "Name", exact: true });
	const createButton = dialog.getByRole("button", { name: "Create", exact: true });
	await name.fill("  acme  ");
	await expect.element(dialog.getByText("acme is taken.", { exact: true })).toBeVisible();
	await expect.element(createButton).toBeDisabled();
	expect(api.requests(OrgService, "listUserOrgs").some((request) => request.name === "acme")).toBe(true);
	await name.fill("   ");
	await expect.element(createButton).toBeDisabled();
	await name.fill("a".repeat(101));
	await expect.element(dialog.getByText("Use at most 100 characters.", { exact: true })).toBeVisible();
	await expect.element(createButton).toBeDisabled();
	await name.fill("ACME");
	await expect.element(dialog.getByText("ACME is taken.", { exact: true })).toBeVisible();
	for (const accepted of ["a", "Acme & Partners", "a".repeat(100), "🚀".repeat(100)]) {
		await name.fill(accepted);
		await expect.element(name).toHaveValue(accepted);
		await expect.element(createButton).toBeEnabled();
	}
	await name.fill("🚀".repeat(101));
	await expect.element(createButton).toBeDisabled();
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(new URLSearchParams(router.state.location.search).has("new")).toBe(false);
	expect(api.requests(OrgService, "createOrg")).toHaveLength(0);
});

test("members get only Open, Escape restores menu focus and Enter activates the organization row", async () => {
	await page.viewport(390, 844);
	onTestFinished(async () => {
		await page.viewport(1280, 800);
	});
	const { router } = await organizations(false);
	const table = page.getByRole("table", { name: "Organizations", exact: true });
	await expect.element(table.getByText("Member", { exact: true })).toBeVisible();
	await expect.element(table.getByRole("columnheader", { name: "Workspaces", exact: true })).not.toBeInTheDocument();
	const actions = page.getByRole("button", { name: "Actions for acme", exact: true });
	await actions.click();
	await expect.element(page.getByRole("menuitem", { name: "Open", exact: true })).toBeVisible();
	for (const name of ["Settings", "Delete organization"])
		await expect.element(page.getByRole("menuitem", { name, exact: true })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("menu", { name: "Actions for acme", exact: true })).not.toBeInTheDocument();
	await expect.element(actions).toHaveFocus();
	const row = table.getByRole("row", { name: "Open acme", exact: true });
	row.element().focus();
	await expect.element(row).toHaveFocus();
	await userEvent.keyboard("{Enter}");
	await expect.poll(() => router.state.location.pathname).toContain("/org/org-acme/wks/");
});

test("Team shows joined and last-active data, prevents changing one's own role and cancels another role change", async () => {
	const { api } = await team();
	for (const name of ["Joined / expires", "Last active"])
		await expect.element(page.getByRole("columnheader", { name, exact: true })).toBeVisible();
	for (const person of people) {
		if (person.person.case !== "member") throw new Error("Expected a member");
		const row = page.getByRole("row").filter({ hasText: person.person.value.user!.name });
		await expect.element(row.getByRole("cell").nth(5)).toHaveTextContent("Jan 2026");
	}
	const owner = page.getByRole("button", { name: "Change role for Olivia Owner", exact: true });
	await expect.element(owner).toBeDisabled();
	await expect.element(owner).toHaveTextContent("Admin");
	const member = page.getByRole("button", { name: "Change role for Max Member", exact: true });
	await expect.element(member).toHaveTextContent("Member");
	member.element().focus();
	await userEvent.keyboard("{Enter}");
	await page.getByRole("menuitem", { name: /^Admin/ }).click();
	await page.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(member).toHaveTextContent("Member");
	expect(api.requests(OrgService, "setOrgMemberRole")).toHaveLength(0);
});

test("a second Next while people are loading sends only one cursor and keeps the first page", async () => {
	const api = orgApi();
	const next = api.hold<{ people: typeof people }>();
	api.on(OrgService, {
		listOrgPeople: async (request) => {
			if (request.pageToken) return await next.response;
			return { people, nextPageToken: "second", totalCount: 30, memberCount: 30 };
		},
	});
	const { router } = await team(api);
	const button = page.getByRole("button", { name: "Next page", exact: true });
	await button.click();
	await expect
		.poll(() => api.requests(OrgService, "listOrgPeople").filter((request) => request.pageToken === "second"))
		.toHaveLength(1);
	await button.click();
	next.release({ people });
	await expect.element(page.getByText("Page 2", { exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("pages")).toBe("second");
	expect(api.requests(OrgService, "listOrgPeople").filter((request) => request.pageToken === "second")).toHaveLength(1);
});

test("retention edits are inline, validate whole days, use the limit and cancel without saving", async () => {
	const workspace = create(WorkspaceSchema, {
		id: "ws-shared",
		orgId: "org-acme",
		name: "shared",
		retention: { logDays: 7 },
		effectiveRetention: { logDays: 7, traceDays: 365, metricDays: 365 },
	});
	const api = orgApi();
	await renderConsole(<RetentionSection workspace={workspace} canWrite />, { api, route: "/profile" });
	const section = page.getByRole("region", { name: "Data retention", exact: true });
	const edit = section.getByRole("button", { name: "Edit retention" });
	await edit.click();
	await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
	await expect.element(edit).not.toBeInTheDocument();
	const save = section.getByRole("button", { name: "Save", exact: true });
	await expect.element(save).toBeDisabled();
	const traces = section.getByRole("textbox", { name: "Traces retention in days" });
	await traces.fill("400");
	await expect.element(section.getByText("Whole days, 1 to 365", { exact: true })).toBeVisible();
	await expect.element(save).toBeDisabled();
	await section
		.getByRole("row")
		.filter({ has: page.getByRole("cell", { name: "Traces", exact: true }) })
		.getByRole("button", { name: "Use limit" })
		.click();
	await expect.element(traces).toHaveValue("");
	const logs = section.getByRole("textbox", { name: "Logs retention in days" });
	await expect.element(logs).toHaveValue("7");
	await logs.fill("14");
	await expect.element(save).toBeEnabled();
	await section.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(logs).not.toBeInTheDocument();
	await expect
		.element(section.getByRole("row").filter({ has: page.getByRole("cell", { name: "Logs", exact: true }) }))
		.toHaveTextContent("Logs7 daysset for this workspace365 days");
	expect(api.requests(WorkspaceService, "updateWorkspace")).toHaveLength(0);
});

test("slash focuses page search and allows immediate typing", async () => {
	await team();
	const search = page.getByRole("textbox", {
		name: "Search people",
		exact: true,
	});
	await expect.element(search).toBeVisible();
	if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
	await userEvent.keyboard("/checkout");
	await expect.element(search).toHaveFocus();
	await expect.element(search).toHaveValue("checkout");
	await userEvent.keyboard("/");
	await expect.element(search).toHaveValue("checkout/");
});

test("Team shows a member's exact scopes when they are not one of the levels", async () => {
	const writer = create(OrgPersonSchema, {
		person: {
			case: "member",
			value: {
				user: { id: "writer", name: "Wanda Writer" },
				scopes: ["read"],
				joinedAt: timestampFromDate(new Date("2026-01-01T12:00:00Z")),
			},
		},
		workspaces: [{ workspaceId: "ws-shared", workspaceName: "shared", scopes: ["write"] }],
	});
	const api = orgApi().on(OrgService, { listOrgPeople: () => ({ people: [writer], memberCount: 1, totalCount: 1 }) });
	await team(api);
	const row = page.getByRole("row").filter({ hasText: "Wanda Writer" });
	await expect.element(row.getByText("write only", { exact: true })).toBeVisible();
	await expect.element(row.getByText("Write", { exact: true })).not.toBeInTheDocument();
});

test("changing a member's workspace access sets their scopes in one request and None removes them", async () => {
	const member = (scopes: string[]) =>
		create(OrgPersonSchema, {
			person: {
				case: "member",
				value: {
					user: { id: "member", name: "Max Member" },
					scopes: ["member"],
					joinedAt: timestampFromDate(new Date("2026-01-01T12:00:00Z")),
				},
			},
			workspaces: scopes.length === 0 ? [] : [{ workspaceId: "ws-shared", workspaceName: "shared", scopes }],
		});
	let scopes = ["read", "write", "admin"];
	const api = orgApi()
		.on(OrgService, { listOrgPeople: () => ({ people: [member(scopes)], memberCount: 1, totalCount: 1 }) })
		.on(WorkspaceService, {
			setMemberScopes: (request) => {
				scopes = request.scopes;
				return {};
			},
			createMember: (request) => {
				scopes = request.scopes;
				return {};
			},
			deleteMember: () => {
				scopes = [];
				return {};
			},
		});
	await team(api, "?access=member&af=all");
	const access = page.getByRole("group", { name: "Access to shared", exact: true });
	const level = (name: string) => access.getByRole("button", { name, exact: true });
	await level("Read").click();
	await expect.element(level("Read")).toHaveAttribute("aria-pressed", "true");
	expect(api.requests(WorkspaceService, "deleteMember")).toHaveLength(0);
	expect(api.requests(WorkspaceService, "setMemberScopes")).toMatchObject([
		{ workspaceId: "ws-shared", userId: "member", scopes: ["read"] },
	]);
	await level("None").click();
	await expect.element(level("None")).toHaveAttribute("aria-pressed", "true");
	expect(api.requests(WorkspaceService, "deleteMember")).toHaveLength(1);
	await level("Write").click();
	await expect.element(level("Write")).toHaveAttribute("aria-pressed", "true");
	expect(api.requests(WorkspaceService, "createMember")).toMatchObject([{ scopes: ["read", "write"] }]);
});

test("the access drawer shows the listed level over an older answer about the member", async () => {
	const person = (scopes: string[]) =>
		create(OrgPersonSchema, {
			person: { case: "member", value: { user: { id: "member", name: "Max", email: "max@example.test" } } },
			workspaces: [{ workspaceId: "ws-shared", workspaceName: "shared", scopes }],
		});
	const api = orgApi().on(OrgService, {
		listOrgPeople: ({ query }) => ({
			people: [person(query === "" ? ["read", "write"] : ["read"])],
			memberCount: 1,
			totalCount: 1,
		}),
	});
	await team(api, "?access=member&af=all");
	const level = page
		.getByRole("group", { name: "Access to shared", exact: true })
		.getByRole("button", { name: "Write", exact: true });
	await expect
		.poll(() => api.requests(OrgService, "listOrgPeople").map(({ query }) => query))
		.toContain("max@example.test");
	await new Promise((resolve) => setTimeout(resolve, 100));
	await expect.element(level).toHaveAttribute("aria-pressed", "true");
});

test("the access drawer stays open when a change takes the member out of the filtered list", async () => {
	let scopes = ["read"];
	const api = orgApi()
		.on(OrgService, {
			listOrgPeople: (request) => {
				const person = create(OrgPersonSchema, {
					person: { case: "member", value: { user: { id: "member", name: "Max", email: "max@example.test" } } },
					workspaces: scopes.length === 0 ? [] : [{ workspaceId: "ws-shared", workspaceName: "shared", scopes }],
				});
				const filteredOut = request.workspaceId !== "" && scopes.length === 0;
				return { people: filteredOut ? [] : [person], memberCount: 1, totalCount: 1 };
			},
		})
		.on(WorkspaceService, {
			deleteMember: () => {
				scopes = [];
				return {};
			},
		});
	await team(api, "?ws=ws-shared&access=member&af=all");
	const drawer = page.getByRole("dialog", { name: "Max", exact: true });
	const level = (name: string) =>
		drawer.getByRole("group", { name: "Access to shared", exact: true }).getByRole("button", { name, exact: true });
	await level("None").click();
	await expect.element(level("None")).toHaveAttribute("aria-pressed", "true");
	await expect.element(level("Write")).toBeEnabled();
});
