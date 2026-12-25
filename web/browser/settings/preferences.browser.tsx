import { Code, ConnectError } from "@connectrpc/connect";
import { create } from "@bufbuild/protobuf";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { TokenService } from "@gen/loco/token/v1/token_pb";
import { ColorMode, ColorTheme, TimeDisplay, WorkspacePreferencesSchema } from "@gen/loco/user/v1/preferences_pb";
import { UserSchema, UserService } from "@gen/loco/user/v1/user_pb";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { PersonalSettings } from "@/pages/Settings";
import { controlsApi, renderControls } from "../observability/controls-fixture";
import { FakeApi, renderApp, renderConsole } from "../fixture";

const root = () => document.documentElement;

function accountApi() {
	return new FakeApi()
		.on(UserService, {
			whoAmI: () => ({ user: create(UserSchema, { id: "owner", name: "Olivia Owner", email: "owner@acme.test" }) }),
			listSessions: () => ({ sessions: [] }),
			getAccountDeletionImpact: () => ({}),
		})
		.on(OrgService, { listUserOrgs: () => ({ orgs: [] }) })
		.on(TokenService, { getScopes: () => ({ scopes: [] }) })
		.on(ConfigService, { getConfig: () => ({}) });
}

test("settings saved elsewhere replace what this browser last showed", async () => {
	localStorage.setItem("loco:mode:v1", "light");
	localStorage.setItem("loco:color:v1", "mint");
	const api = accountApi();
	api.preferences.account = {
		colorMode: ColorMode.DARK,
		colorTheme: ColorTheme.PAPER,
		timeDisplay: TimeDisplay.UTC,
		sounds: false,
	};
	await renderConsole(<PersonalSettings />, { api, route: "/profile" });
	await expect.poll(() => root().classList.contains("dark")).toBe(true);
	expect(root().dataset["theme"]).toBe("paper");
	await expect.element(page.getByRole("button", { name: "UTC", exact: true })).toHaveAttribute("aria-pressed", "true");
	await expect.element(page.getByRole("switch", { name: "Sounds", exact: true })).not.toBeChecked();
	expect(localStorage.getItem("loco:mode:v1")).toBe("dark");
	expect(localStorage.getItem("loco:color:v1")).toBe("paper");
});

test("a setting that cannot be saved returns to its value with a message", async () => {
	const api = accountApi();
	const save = api.hold<never>();
	api.on(UserService, { updatePreferences: async () => await save.response });
	await renderConsole(<PersonalSettings />, { api, route: "/profile" });
	const toasts = page.getByRole("switch", { name: "Show toast notifications", exact: true });
	await expect.element(toasts).toBeChecked();
	await toasts.click();
	await expect.element(toasts).not.toBeChecked();
	expect(api.requests(UserService, "updatePreferences")).toMatchObject([{ account: { toasts: false } }]);
	save.fail(new ConnectError("Preferences are unavailable", Code.Unavailable));
	await expect.element(toasts).toBeChecked();
	await expect.element(page.getByText(/^Preferences are unavailable/)).toBeVisible();
});

test("two queued saves that both fail leave the saved value", async () => {
	localStorage.setItem("loco:mode:v1", "light");
	const api = accountApi();
	api.preferences.account = { colorMode: ColorMode.LIGHT, sounds: true };
	const first = api.hold<never>();
	const second = api.hold<never>();
	const saves = [first, second];
	api.on(UserService, { updatePreferences: async () => await saves.shift()!.response });
	await renderConsole(<PersonalSettings />, { api, route: "/profile" });
	const appearance = page.getByRole("region", { name: "Appearance", exact: true });
	const mode = (name: string) => appearance.getByRole("radio", { name, exact: true });
	await expect.poll(() => api.requests(UserService, "getPreferences").length).toBe(1);
	await expect.element(mode("Light")).toBeChecked();
	await mode("Dark").click();
	await expect.poll(() => root().classList.contains("dark")).toBe(true);
	await mode("System").click();
	await expect.element(mode("System")).toBeChecked();
	first.fail(new ConnectError("First save failed", Code.Unavailable));
	await expect.poll(() => api.requests(UserService, "updatePreferences").length).toBe(2);
	await expect.element(mode("System")).toBeChecked();
	second.fail(new ConnectError("Second save failed", Code.Unavailable));
	await expect.element(mode("Light")).toBeChecked();
	expect(root().classList.contains("dark")).toBe(false);
	expect(localStorage.getItem("loco:mode:v1")).toBe("light");
});

test("a change made before the first load keeps the settings the load brings", async () => {
	const api = accountApi();
	api.preferences.account = { colorTheme: ColorTheme.MINT, sounds: true, logParsedJson: true };
	const load = api.hold<{ account: typeof api.preferences.account }>();
	let loads = 0;
	api.on(UserService, {
		getPreferences: async () => (loads++ === 0 ? await load.response : { account: api.preferences.account }),
	});
	await renderConsole(<PersonalSettings />, { api, route: "/profile" });
	const sounds = page.getByRole("switch", { name: "Sounds", exact: true });
	await expect.poll(() => loads).toBe(1);
	const before = { ...api.preferences.account };
	await sounds.click();
	await expect.element(sounds).not.toBeChecked();
	await expect.element(page.getByRole("switch", { name: "Parsed JSON", exact: true })).toBeChecked();
	expect(root().dataset["theme"]).toBe("mint");
	load.release({ account: before });
	await expect.element(sounds).not.toBeChecked();
	expect(loads).toBe(2);
});

test("a saved setting stays when the read after it fails", async () => {
	const api = accountApi();
	let loads = 0;
	api.on(UserService, {
		getPreferences: () => {
			if (loads++ > 0) throw new ConnectError("Preferences are unavailable", Code.Unavailable);
			return { account: { sounds: true, logParsedJson: true } };
		},
	});
	await renderConsole(<PersonalSettings />, { api, route: "/profile" });
	const sounds = page.getByRole("switch", { name: "Sounds", exact: true });
	const parsedJson = page.getByRole("switch", { name: "Parsed JSON", exact: true });
	await expect.element(parsedJson).toBeChecked();
	await sounds.click();
	await expect.poll(() => loads).toBe(2);
	await expect.element(sounds).not.toBeChecked();
	await expect.element(parsedJson).toBeChecked();
});

test("a signed-out page keeps this browser's theme and asks for no preferences", async () => {
	localStorage.setItem("loco:mode:v1", "dark");
	const api = new FakeApi().on(UserService, {
		whoAmI: () => {
			throw new ConnectError("sign in", Code.Unauthenticated);
		},
	});
	await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<h1>Sign in</h1>
			</ThemeProvider>
		</AuthProvider>,
		{ api, route: "/login" },
	);
	await expect.element(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
	await expect.poll(() => api.requests(UserService, "whoAmI").length).toBe(1);
	expect(root().classList.contains("dark")).toBe(true);
	expect(api.requests(UserService, "getPreferences")).toHaveLength(0);
});

test("pinning a search keeps the ones pinned elsewhere since the page opened", async () => {
	const api = controlsApi();
	await renderControls(api, "&view=logs&live=0&q=checkout");
	const pin = page.getByRole("button", { name: "Pin this search" });
	const unpin = page.getByRole("button", { name: "Unpin this search" });
	await expect.element(pin).toBeVisible();
	api.preferences.workspaces.set(
		"ws-1",
		create(WorkspacePreferencesSchema, { pinnedLogs: { queries: ["level:error"] } }),
	);
	await pin.click();
	await expect.element(unpin).toBeVisible();
	const saved = () => api.preferences.workspaces.get("ws-1")?.pinnedLogs?.queries;
	await expect.poll(saved).toEqual(["checkout", "level:error"]);
	await unpin.click();
	await expect.poll(saved).toEqual(["level:error"]);
	await expect.element(pin).toBeVisible();
});

test("a pin that cannot be saved is taken back from a full list", async () => {
	const api = controlsApi();
	const queries = Array.from({ length: 10 }, (_, i) => `saved-${i}`);
	api.preferences.workspaces.set("ws-1", create(WorkspacePreferencesSchema, { pinnedLogs: { queries } }));
	api.on(UserService, {
		updatePreferences: () => {
			throw new ConnectError("Preferences are unavailable", Code.Unavailable);
		},
	});
	await renderControls(api, "&view=logs&live=0&q=checkout");
	await page.getByRole("button", { name: "Pin this search" }).click();
	await expect.element(page.getByText(/^Preferences are unavailable/)).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Pin this search" })).toBeVisible();
	await page.getByRole("combobox", { name: "Search and filter" }).fill("");
	const suggestions = page.getByRole("listbox", { name: "Suggestions" });
	for (const query of queries) {
		await expect.element(suggestions.getByRole("button", { name: `Unpin ${query}`, exact: true })).toBeVisible();
	}
});
