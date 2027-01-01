import { Code, ConnectError } from "@connectrpc/connect";
import type { ReactNode } from "react";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { AuthService } from "@gen/loco/auth/v1/auth_pb";
import { ConfigService, DeploymentMode } from "@gen/loco/config/v1/config_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { AuthProvider } from "@/auth/AuthProvider";
import { authClient } from "@/auth/connect-transport";
import { AppLoaderProvider } from "@/context/AppLoader";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { Toaster } from "@/components/design/Sonner";
import { Splash } from "@/pages/Splash";
import { CliDevice } from "@/pages/cli/CliDevice";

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
	const prompt = `Deploy my app to Loco: ${window.location.origin}/skills.md`;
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

test("the closing section copies the install command and starts sign-in from Get started", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	const api = signedOutApi();
	const startWebLogin = vi.spyOn(authClient, "startWebLogin").mockReturnValue(new Promise<never>(() => undefined));
	onTestFinished(() => {
		startWebLogin.mockRestore();
	});
	await renderPublic(<Splash />, api);
	const close = page.getByRole("region", { name: "Own your cloud today." });
	await expect.element(close.getByText("100% open source and self-hostable. MIT licensed.")).toBeVisible();
	expect(close.getByRole("listitem").elements()).toHaveLength(9);
	await close.getByRole("button", { name: /curl -fsSL/ }).click();
	expect(copy).toHaveBeenLastCalledWith(`curl -fsSL ${window.location.origin}/install.sh | sh`);

	await close.getByRole("button", { name: "Get started" }).click();
	await expect.element(close.getByRole("button", { name: "Get started" })).toBeDisabled();
	await expect.element(page.getByRole("banner").getByRole("button", { name: "Sign in", exact: true })).toBeDisabled();
	expect(startWebLogin).toHaveBeenCalledTimes(1);
});

test("starting sign-in twice against a refusing server shows one error toast", async () => {
	const startWebLogin = vi
		.spyOn(authClient, "startWebLogin")
		.mockRejectedValue(new ConnectError("sign-in is down", Code.Unavailable));
	onTestFinished(() => {
		startWebLogin.mockRestore();
	});
	await renderPublic(
		<>
			<Toaster />
			<Splash />
		</>,
		signedOutApi(),
	);
	const start = page
		.getByRole("region", { name: "Own your cloud today." })
		.getByRole("button", { name: "Get started" });
	await start.click();
	await expect.poll(() => document.querySelectorAll("[data-sonner-toast]").length).toBe(1);
	await expect.element(start).toBeEnabled();
	await start.click();
	await expect.poll(() => startWebLogin.mock.calls.length).toBe(2);
	await expect.element(start).toBeEnabled();
	expect(document.querySelectorAll("[data-sonner-toast]")).toHaveLength(1);
});

test("the comparison ends with the open source row and the top bar has one Sign in", async () => {
	await renderPublic(<Splash />, signedOutApi());
	const rows = page.getByRole("rowheader");
	await expect.element(rows.last()).toHaveTextContent("100% open source and self-hostable");
	await expect.element(rows.last()).not.toHaveTextContent("MIT licensed");
	await expect.element(page.getByRole("button", { name: "Sign in", exact: true })).toBeVisible();
	await expect
		.element(page.getByRole("region", { name: "Own your cloud today." }).getByRole("button", { name: "Get started" }))
		.toBeVisible();
	expect(document.querySelectorAll("header button")).toHaveLength(1);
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

test.each(["linked", "typed"])("a %s device code that expired says so once and cannot be approved", async (entry) => {
	const api = new FakeApi()
		.on(UserService, {
			whoAmI: () => ({ user: { id: "owner", email: "owner@acme.test" } }),
		})
		.on(AuthService, {
			getDeviceLogin: ({ userCode }) => {
				if (userCode === "ABCD-EFGH") throw new ConnectError("That code is invalid or has expired.", Code.NotFound);
				return { ipAddress: "203.0.113.7" };
			},
		});
	await renderPublic(<CliDevice />, api, entry === "linked" ? "/cli/device?code=ABCD-EFGH" : "/cli/device");
	const code = page.getByRole("textbox", { name: "Device code" });
	if (entry === "typed") await code.fill("ABCD-EFGH");
	const expired = page.getByText("That code is invalid or has expired.");
	await expect.element(expired).toBeVisible();
	expect(expired.elements()).toHaveLength(1);
	await expect.element(page.getByRole("button", { name: "Retry" })).not.toBeInTheDocument();
	const approve = page.getByRole("button", { name: "Approve", exact: true });
	await expect.element(approve).toBeDisabled();
	if (entry === "typed") {
		await code.fill("JKLM-NPQR");
		await expect.element(page.getByText("203.0.113.7", { exact: true })).toBeVisible();
		await expect.element(expired).not.toBeInTheDocument();
		await expect.element(approve).toBeEnabled();
	}
});

test("device details that fail to load say so and load on retry", async () => {
	let fail = true;
	const api = new FakeApi()
		.on(UserService, {
			whoAmI: () => ({ user: { id: "owner", email: "owner@acme.test" } }),
		})
		.on(AuthService, {
			getDeviceLogin: () => {
				if (fail) throw new ConnectError("The sign-in service is not responding.", Code.Unavailable);
				return { ipAddress: "203.0.113.7" };
			},
		});
	await renderPublic(<CliDevice />, api, "/cli/device?code=ABCD-EFGH");
	await expect.element(page.getByText("Couldn’t load the device’s details", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Approve", exact: true })).toBeEnabled();
	fail = false;
	await page.getByRole("button", { name: "Retry" }).click();
	await expect.element(page.getByText("203.0.113.7", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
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
	expect(anchors.map((a) => a.textContent)).toEqual(["Architecture", "Compare", "Open source"]);
	for (const anchor of anchors) expect(document.querySelector(anchor.getAttribute("href")!)).not.toBeNull();
});

test("the architecture diagram opens and its steps select", async () => {
	reduceMotion();
	await renderPublic(<Splash />, signedOutApi());
	const toggle = page.getByRole("button", { name: "Architecture diagram" });
	await expect.element(toggle).toHaveAttribute("aria-expanded", "false");
	await toggle.click();
	await expect.element(toggle).toHaveAttribute("aria-expanded", "true");
	await page.getByRole("tab", { name: /One command, every region/ }).click();
	await expect
		.element(page.getByRole("tab", { name: /One command, every region/ }))
		.toHaveAttribute("aria-selected", "true");
	await toggle.click();
	await expect.element(toggle).toHaveAttribute("aria-expanded", "false");
});
