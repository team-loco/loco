import { fileURLToPath } from "node:url";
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

// Suites that check how a time reads west of UTC.
const WESTERN = ["browser/observability/time-range.browser.tsx", "browser/volume/usage.browser.tsx"];

export default defineConfig({
	plugins: [
		locoEnv,
		tailwindcss(),
		{
			name: "bun-file-imports",
			enforce: "pre",
			transform(code, id) {
				if (!/\.tsx?($|\?)/.test(id)) return;
				return code.replace(/(from\s+["'])([^"']+)(["'])\s+with\s*\{\s*type:\s*["']file["']\s*\}/g, "$1$2?url$3");
			},
		},
	],
	resolve: {
		tsconfigPaths: true,
		// The tsconfig path is for types only; Vite needs the runtime module.
		alias: [
			{
				find: /^recharts\/es6\/util\/DOMUtils$/,
				replacement: fileURLToPath(new URL("./node_modules/recharts/es6/util/DOMUtils.js", import.meta.url)),
			},
		],
	},
	// Scanning the tests up front bundles every dependency before the first run, so Vite never reloads a test mid-run.
	optimizeDeps: {
		entries: ["browser/**/*.browser.tsx"],
	},
	// Pages download on first use; transforming them when the server starts keeps a test's first visit to a page from paying for it.
	server: { warmup: { clientFiles: ["src/pages/*.tsx"] } },
	test: {
		include: ["browser/**/*.browser.tsx"],
		setupFiles: ["browser/setup.ts"],
		retry: 0,
		browser: {
			enabled: true,
			headless: true,
			provider: playwright({ contextOptions: { reducedMotion: "reduce" } }),
			instances: [
				{ browser: "chromium", exclude: WESTERN },
				{
					browser: "chromium",
					name: "chromium-new-york",
					include: WESTERN,
					provider: playwright({ contextOptions: { reducedMotion: "reduce", timezoneId: "America/New_York" } }),
				},
			],
		},
	},
});
