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

test("hosted configuration must answer before the signed-out splash exposes its account actions", async () => {
	const api = new FakeApi().on(UserService, {
		whoAmI: () => {
			throw new ConnectError("signed out", Code.Unauthenticated);
		},
	});
	const config = api.hold<{ deploymentMode: DeploymentMode }>();
	api.on(ConfigService, { getConfig: async () => await config.response });
	const { router } = await renderPublic(<Splash />, api);
	await expect.element(page.getByRole("status")).toBeVisible();
	expect(router.state.location.pathname).toBe("/");
	await expect.element(page.getByRole("button", { name: "Onboard your agent to Loco" })).not.toBeInTheDocument();
	config.release({ deploymentMode: DeploymentMode.MULTI_TENANT });
	await expect.element(page.getByRole("heading", { name: /From Dockerfile/ })).toBeVisible();
	expect(router.state.location.pathname).toBe("/");
	const footer = page.getByRole("contentinfo");
	await expect.element(footer.getByRole("button", { name: "Sign in", exact: true })).toBeVisible();
	await expect.element(footer.getByRole("link", { name: "Dashboard", exact: true })).not.toBeInTheDocument();
});

test("the agent prompt copies by click and keyboard at phone width", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	const api = new FakeApi()
		.on(UserService, {
			whoAmI: () => {
				throw new ConnectError("signed out", Code.Unauthenticated);
			},
		})
		.on(ConfigService, {
			getConfig: () => ({ deploymentMode: DeploymentMode.MULTI_TENANT }),
		});
	await renderPublic(<Splash />, api);
	const prompt = "Deploy my app to Loco: https://loco.build/skills.md";
	expect(aiGuide).toContain(prompt);
	const onboard = page.getByRole("button", {
		name: "Onboard your agent to Loco",
		exact: true,
	});
	await expect.element(onboard).toHaveAttribute("title", `Copies: ${prompt}`);
	await onboard.click();
	const copied = page.getByRole("button", {
		name: "Copied. Paste it into your agent",
		exact: true,
	});
	await expect.element(copied).toBeVisible();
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
	await expect.element(copied).toBeVisible();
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

test("reduced motion exposes the completed deployment and ready-pod detail", async () => {
	const matchMedia = window.matchMedia.bind(window);
	const media = vi.spyOn(window, "matchMedia").mockImplementation((query) => {
		const result = matchMedia(query);
		if (query === "(prefers-reduced-motion: reduce)") Object.defineProperty(result, "matches", { value: true });
		return result;
	});
	onTestFinished(() => {
		media.mockRestore();
	});
	const api = new FakeApi()
		.on(UserService, {
			whoAmI: () => {
				throw new ConnectError("signed out", Code.Unauthenticated);
			},
		})
		.on(ConfigService, { getConfig: () => ({ deploymentMode: DeploymentMode.MULTI_TENANT }) });
	await renderPublic(<Splash />, api);
	await expect.element(page.getByRole("heading", { name: /From Dockerfile/ })).toBeVisible();
	const demo = page.elementLocator(document.querySelector("#product")!);
	await expect.element(demo.getByText(/^Build \S+ (running|succeeded in 38s)/)).toHaveLength(1);
	await expect.element(demo.getByText(/^Build \S+ succeeded in 38s/)).toBeVisible();
	const region = demo.getByText("us-ca-1", { exact: true }).element().parentElement!;
	await page.elementLocator(region.querySelector("i")!).hover();
	await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toContain("ready");
	await expect.element(page.elementLocator(document.querySelector('[data-slot="tooltip-content"]')!)).toBeVisible();
});
