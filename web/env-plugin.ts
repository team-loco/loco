import type { BunPlugin } from "bun";

const publicEnv = ["PUBLIC_API_URL", "PUBLIC_APP_ENV"];

/** The source of the `loco:env` module: one export per public variable. */
export function envModule(): string {
	return publicEnv.map((name) => `export const ${name} = ${JSON.stringify(process.env[name] ?? "")};`).join("\n");
}

const envPlugin: BunPlugin = {
	name: "loco-env",
	setup(build) {
		build.onResolve({ filter: /^loco:env$/ }, () => ({ path: "loco:env", namespace: "loco-env" }));
		build.onLoad({ filter: /.*/, namespace: "loco-env" }, () => ({
			contents: envModule(),
			loader: "js",
		}));
	},
};

export default envPlugin;
