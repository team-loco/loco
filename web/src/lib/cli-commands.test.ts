import { expect, test } from "bun:test";

import { signInCommand } from "./cli-commands";

test("loco.build signs in with the CLI's defaults", () => {
	expect(signInCommand("https://api.loco.build", "https://loco.build")).toBe("loco login");
});

test("another installation names its API and dashboard", () => {
	expect(signInCommand("https://loco.acme.test/api", "https://loco.acme.test")).toBe(
		"loco login --host https://loco.acme.test/api --web-host https://loco.acme.test",
	);
});
