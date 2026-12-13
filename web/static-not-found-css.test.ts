import { expect, test } from "bun:test";

import { buildStaticNotFoundCss } from "./static-not-found-css";

test("the static 404 page follows the browser's light or dark preference", async () => {
	const css = await buildStaticNotFoundCss();
	expect(css).toMatch(/@media\s*\(prefers-color-scheme:\s*dark\)\s*\{\s*html\s*\{/);
});
