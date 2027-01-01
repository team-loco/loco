import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { AppRoutes } from "@/App";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";

import { renderApp } from "../fixture";
import { base, orgId, shellApi, workspaceId } from "./controls-fixture";

const storageKey = `loco:env:v1:${workspaceId}`;
const switcher = () => page.getByTitle("Switch environment", { exact: true });

test("a page whose address names no environment follows deploys of the one the last workspace page showed", async () => {
	const api = shellApi().on(EnvironmentService, {
		listEnvironments: () => ({
			environments: [
				{ id: "env-production", workspaceId, name: "production", slug: "production" },
				{ id: "env-staging", workspaceId, name: "staging", slug: "staging" },
			],
		}),
	});
	localStorage.setItem("loco:active-org:v1", orgId);
	localStorage.setItem("loco:active-workspace:v1", workspaceId);
	localStorage.setItem(storageKey, "production");
	await page.viewport(1280, 900);
	const route = `${base}/resources?env=staging`;
	history.replaceState(null, "", route);
	const { router } = await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<AppRoutes />
			</ThemeProvider>
		</AuthProvider>,
		{ api, route, path: "*" },
	);
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).toBeVisible();
	await expect.element(switcher()).toHaveTextContent("staging");

	const followed = () => api.requests(EventService, "listEvents").map((request) => request.environmentId);
	await expect.poll(followed).toContain("env-staging");

	await router.navigate("/tokens");
	await expect.element(page.getByRole("heading", { name: "Tokens", exact: true })).toBeVisible();
	await new Promise((resolve) => setTimeout(resolve, 300));
	expect(followed()).not.toContain("env-production");
});
