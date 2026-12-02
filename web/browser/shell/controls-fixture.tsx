import { Route, Routes } from "react-router";
import { page } from "vitest/browser";
import { Dashboard } from "@/pages/Dashboard";
import { Resources } from "@/pages/Resources";
import { Resource } from "@/pages/Resource";
import { Settings } from "@/pages/Settings";
import { Team } from "@/pages/Team";
import { Tokens } from "@/pages/Tokens";
import { renderConsole } from "../fixture";
import { base, orgId, workspaceId, shellApi } from "./controls-api";

export async function renderShell(route = `${base}?env=production`, api = shellApi()) {
	await page.viewport(1280, 900);
	localStorage.setItem("loco:active-org:v1", orgId);
	localStorage.setItem("loco:active-workspace:v1", workspaceId);
	history.replaceState(null, "", route);
	return await renderConsole(
		<Routes>
			<Route path="/tokens" element={<Tokens />} />
			<Route path="/org/:orgId/wks/:workspaceId" element={<Dashboard />} />
			<Route path="/org/:orgId/wks/:workspaceId/resources" element={<Resources />} />
			<Route path="/org/:orgId/wks/:workspaceId/resource/:resourceId" element={<Resource />} />
			<Route path="/org/:orgId/wks/:workspaceId/settings" element={<Settings />} />
			<Route path="/org/:orgId/settings" element={<Settings />} />
			<Route path="/org/:orgId/team" element={<Team />} />
		</Routes>,
		{ api, route, path: "*" },
	);
}
