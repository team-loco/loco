import tailwindcss from "@tailwindcss/vite";
import { playwright } from "@vitest/browser-playwright";
import { defineConfig, type Plugin } from "vitest/config";

const publicEnv = ["PUBLIC_API_URL", "PUBLIC_APP_ENV"];

// The same module env-plugin.ts provides to the Bun build.
const locoEnv: Plugin = {
	name: "loco-env",
	resolveId: (id) => (id === "loco:env" ? "\0loco:env" : undefined),
	load: (id) =>
		id === "\0loco:env"
			? publicEnv.map((name) => `export const ${name} = ${JSON.stringify(process.env[name] ?? "")};`).join("\n")
			: undefined,
};

export default defineConfig({
	plugins: [locoEnv, tailwindcss()],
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
