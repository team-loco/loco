import tailwind from "bun-plugin-tailwind";

import envPlugin from "./env-plugin";

/** The static 404's stylesheet, minified for inlining into the page. */
export async function buildStaticNotFoundCss(): Promise<string> {
	const built = await Bun.build({
		entrypoints: [new URL("./src/not-found-static.css", import.meta.url).pathname],
		plugins: [tailwind, envPlugin],
		minify: true,
		throw: true,
	});
	const [output] = built.outputs;
	if (output === undefined) throw new Error("the static 404 stylesheet has no output");
	return await output.text();
}
