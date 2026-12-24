import { expect, test } from "bun:test";

import { isStartLine, startLineOverride, startSummary } from "./start-command";

const NONE = { command: [], args: [] };

test("an empty line and the detected line override nothing", () => {
	expect(startLineOverride("", "npm start")).toEqual(NONE);
	expect(startLineOverride("  ", undefined)).toEqual(NONE);
	expect(startLineOverride(" npm start ", "npm start")).toEqual(NONE);
	expect(startLineOverride("npm run worker", "npm start")).toEqual({ command: [], args: ["npm run worker"] });
	expect(startLineOverride("npm start", undefined)).toEqual({ command: [], args: ["npm start"] });
});

test("only a command or several arguments need more than one line", () => {
	expect(isStartLine(NONE)).toBe(true);
	expect(isStartLine({ command: [], args: ["npm start"] })).toBe(true);
	expect(isStartLine({ command: ["/serve"], args: [] })).toBe(false);
	expect(isStartLine({ command: [], args: ["serve", "--port=80"] })).toBe(false);
	expect(isStartLine({ command: [], args: [""] })).toBe(false);
});

test("the summary joins the entries, else names what runs", () => {
	expect(startSummary({ command: ["/http-echo"], args: ["-text=hi"] }, undefined, "Image default")).toBe(
		"/http-echo -text=hi",
	);
	expect(startSummary(NONE, undefined, "Image default")).toBe("Image default");
	expect(startSummary(NONE, { detected: undefined }, "Image default")).toBe("Detected during the build");
	expect(startSummary(NONE, { detected: "npm start" }, "Image default")).toBe("npm start");
	expect(startSummary(NONE, { detected: "" }, "Image default")).toBe("None detected");
});
