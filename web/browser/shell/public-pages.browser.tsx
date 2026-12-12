import { Code, ConnectError } from "@connectrpc/connect";
import type { ReactNode } from "react";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { AuthService } from "@gen/loco/auth/v1/auth_pb";
import { ConfigService, DeploymentMode } from "@gen/loco/config/v1/config_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { AuthProvider } from "@/auth/AuthProvider";
import { AppLoaderProvider } from "@/context/AppLoader";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { Splash } from "@/pages/Splash";
import { CliDevice } from "@/pages/cli/CliDevice";

import aiGuide from "../../../docs/content/reference/ai.md?raw";

import { FakeApi, renderApp } from "../fixture";

async function renderPublic(ui: ReactNode, api: FakeApi, route = "/") {
	return await renderApp(
		<AppLoaderProvider>
			<AuthProvider>
				<ThemeProvider>{ui}</ThemeProvider>
			</AuthProvider>
		</AppLoaderProvider>,
		{ api, route },
	);
}

function signedOutApi() {
	return new FakeApi()
		.on(UserService, {
			whoAmI: () => {
				throw new ConnectError("signed out", Code.Unauthenticated);
			},
		})
		.on(ConfigService, { getConfig: () => ({ deploymentMode: DeploymentMode.MULTI_TENANT }) });
}

test("hosted configuration must answer before the signed-out splash exposes its account actions", async () => {
	const api = signedOutApi();
	const config = api.hold<{ deploymentMode: DeploymentMode }>();
	api.on(ConfigService, { getConfig: async () => await config.response });
	const { router } = await renderPublic(<Splash />, api);
	await expect.element(page.getByRole("status")).toBeVisible();
	expect(router.state.location.pathname).toBe("/");
	await expect.element(page.getByRole("button", { name: "Sign in", exact: true })).not.toBeInTheDocument();
	config.release({ deploymentMode: DeploymentMode.MULTI_TENANT });
	await expect
		.element(page.getByRole("heading", { level: 1, name: "Welcome to the next generation of infrastructure." }))
		.toBeVisible();
	expect(router.state.location.pathname).toBe("/");
	const nav = page.getByRole("banner");
	await expect.element(nav.getByRole("button", { name: "Sign in", exact: true })).toBeVisible();
	await expect.element(nav.getByRole("link", { name: "Dashboard", exact: true })).not.toBeInTheDocument();
});

test("the agent prompt copies by click and keyboard at phone width", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	const api = signedOutApi();
	await renderPublic(<Splash />, api);
	const prompt = "Deploy my app to Loco: https://loco.build/skills.md";
	expect(aiGuide).toContain(prompt);
	const onboard = page.getByRole("button", {
		name: "Copy a prompt that onboards your agent to Loco",
		exact: true,
	});
	const announced = () => document.querySelector('[aria-live="polite"]')?.textContent;
	await expect.element(onboard).toBeVisible();
	expect(announced()).toBe("");
	await onboard.click();
	await expect.poll(announced).toBe("Paste the prompt into your agent");
	expect(copy).toHaveBeenLastCalledWith(prompt);
	await expect.element(onboard).toBeVisible();
	await page.viewport(390, 844);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	onboard.element().focus();
	await userEvent.keyboard("{Enter}");
	expect(copy).toHaveBeenCalledTimes(2);
	expect(copy).toHaveBeenLastCalledWith(prompt);
	await expect.poll(() => copy.mock.calls.length).toBe(2);
	await expect.element(onboard).toBeVisible();
});

test("a linked device code becomes the only exposed status when account loading ends", async () => {
	const api = new FakeApi();
	const account = api.hold<{ user: { id: string; email: string } }>();
	api.on(UserService, { whoAmI: async () => await account.response });
	api.on(AuthService, { getDeviceLogin: () => ({}) });
	await renderPublic(<CliDevice />, api, "/cli/device?code=ABCD-EFGH");
	await expect.element(page.getByRole("status")).toBeVisible();
	account.release({ user: { id: "owner", email: "owner@acme.test" } });
	await expect.element(page.getByText("Check that this matches your terminal", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("status")).toHaveTextContent("ABCD-EFGH");
	await expect.element(page.getByRole("textbox", { name: "Device code" })).not.toBeInTheDocument();
});

test("editing an invalid device code clears the approval error", async () => {
	const api = new FakeApi()
		.on(UserService, {
			whoAmI: () => ({ user: { id: "owner", email: "owner@acme.test" } }),
		})
		.on(AuthService, {
			approveDeviceLogin: () => {
				throw new ConnectError("That code is invalid or has expired.", Code.NotFound);
			},
		});
	await renderPublic(<CliDevice />, api, "/cli/device");
	const code = page.getByRole("textbox", { name: "Device code" });
	await code.fill("WRONG-CODE");
	await userEvent.keyboard("{Enter}");
	await expect.element(page.getByText("That code is invalid or has expired.", { exact: true })).toBeVisible();
	expect(api.requests(AuthService, "approveDeviceLogin")).toMatchObject([{ userCode: "WRONG-CODE" }]);
	await code.fill("OTHER-CODE");
	await expect.element(page.getByText("That code is invalid or has expired.", { exact: true })).not.toBeInTheDocument();
});

function reduceMotion() {
	const matchMedia = window.matchMedia.bind(window);
	const media = vi.spyOn(window, "matchMedia").mockImplementation((query) => {
		const result = matchMedia(query);
		if (query === "(prefers-reduced-motion: reduce)") Object.defineProperty(result, "matches", { value: true });
		return result;
	});
	onTestFinished(() => {
		media.mockRestore();
	});
}

test("reduced motion shows the globe's regions as deployed and leaves the tour paused", async () => {
	reduceMotion();
	await renderPublic(<Splash />, signedOutApi());
	await expect.element(page.getByRole("img", { name: "One deploy landing in every region" })).toBeVisible();
	await expect.poll(() => document.querySelectorAll(".sp-g-pin.live").length).toBeGreaterThan(0);
	await expect.element(page.getByRole("button", { name: "Play" })).toBeVisible();
});

test("a signed-in visitor goes to the dashboard", async () => {
	const api = new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "owner", email: "owner@acme.test" } }) })
		.on(ConfigService, { getConfig: () => ({ deploymentMode: DeploymentMode.MULTI_TENANT }) });
	const { router } = await renderPublic(<Splash />, api);
	await expect.poll(() => router.state.location.pathname).toBe("/dashboard");
});

test("a self-hosted install sends a signed-out visitor to its login page", async () => {
	const api = new FakeApi()
		.on(UserService, {
			whoAmI: () => {
				throw new ConnectError("signed out", Code.Unauthenticated);
			},
		})
		.on(ConfigService, { getConfig: () => ({ deploymentMode: DeploymentMode.SELF_HOSTED }) });
	const { router } = await renderPublic(<Splash />, api, "/?login_hint=ada@acme.test");
	await expect.poll(() => router.state.location.pathname).toBe("/login");
	expect(router.state.location.search).toBe("?login_hint=ada@acme.test");
});

test("every link in the top bar points at a section on the page", async () => {
	reduceMotion();
	await page.viewport(1280, 720);
	await renderPublic(<Splash />, signedOutApi());
	const nav = page.getByRole("navigation", { name: "Sections" });
	await expect.element(nav).toBeVisible();
	const anchors = [...document.querySelectorAll<HTMLAnchorElement>('nav[aria-label="Sections"] a[href^="#"]')];
	expect(anchors.map((a) => a.textContent)).toEqual(["Regions", "Architecture", "Telemetry", "Compare", "Self-host"]);
	for (const anchor of anchors) expect(document.querySelector(anchor.getAttribute("href")!)).not.toBeNull();
});

test("the architecture diagram opens from the address and its steps write the address", async () => {
	reduceMotion();
	await renderPublic(<Splash />, signedOutApi());
	const toggle = page.getByRole("button", { name: "See how it's built" });
	await toggle.click();
	await expect.poll(() => new URLSearchParams(location.search).get("arch")).toBe("1");
	await page.getByRole("tab", { name: /One command, every region/ }).click();
	await expect.poll(() => new URLSearchParams(location.search).get("step")).toBe("2");
	await expect
		.element(page.getByRole("tab", { name: /One command, every region/ }))
		.toHaveAttribute("aria-selected", "true");
	await page.getByRole("button", { name: "Hide the diagram" }).click();
	await expect.poll(() => new URLSearchParams(location.search).get("arch")).toBeNull();
	expect(new URLSearchParams(location.search).get("step")).toBeNull();
});

test("the sample trace has no controls that lead into the signed-in app", async () => {
	reduceMotion();
	await renderPublic(<Splash />, signedOutApi());
	await expect.element(page.getByRole("tablist", { name: "Trace bottom panel" })).toBeVisible();
	await expect.element(page.getByRole("tab", { name: /^Logs/ })).toBeVisible();
	await expect.element(page.getByRole("tab", { name: "Infrastructure" })).not.toBeInTheDocument();
	await page.getByRole("button", { name: "More for this trace" }).click();
	await expect.element(page.getByRole("menuitem", { name: /Copy as JSON/ })).toBeVisible();
	await expect.element(page.getByRole("menuitem", { name: /Download JSON/ })).toBeVisible();
	await expect.element(page.getByRole("menuitem", { name: /Logs for this trace/ })).not.toBeInTheDocument();
	await expect.element(page.getByRole("menuitem", { name: /Copy link/ })).not.toBeInTheDocument();
});
