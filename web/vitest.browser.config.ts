import tailwindcss from "@tailwindcss/vite";
import { playwright } from "@vitest/browser-playwright";
import { defineConfig, type Plugin } from "vitest/config";

import { envModule } from "./env-plugin";

// The same module env-plugin.ts provides to the Bun build.
const locoEnv: Plugin = {
	name: "loco-env",
	resolveId: (id) => (id === "loco:env" ? "\0loco:env" : undefined),
	load: (id) => (id === "\0loco:env" ? envModule() : undefined),
};

// Imports a theme stylesheet as its URL, as the Bun build does.
const themeFiles: Plugin = {
	name: "theme-files",
	enforce: "pre",
	async resolveId(id, importer, options) {
		if (!/\/themes\/[^/?]+\.css$/.test(id) || importer === undefined || importer.endsWith(".css")) return undefined;
		const resolved = await this.resolve(id, importer, { ...options, skipSelf: true });
		return resolved === null ? undefined : `${resolved.id}?url`;
	},
};

export default defineConfig({
	plugins: [locoEnv, themeFiles, tailwindcss()],
	resolve: { tsconfigPaths: true },
	// Scanning the tests up front bundles every dependency before the first run, so Vite never reloads a test mid-run.
	optimizeDeps: { entries: ["browser/**/*.browser.tsx"] },
	test: {
		include: ["browser/**/*.browser.tsx"],
		retry: 0,
		browser: {
			enabled: true,
			headless: true,
			provider: playwright(),
			instances: [{ browser: "chromium" }],
		},
	},
});
