import { expect, test } from "bun:test";

import { problemFacts } from "./facts";

test("problem facts name the exit code, the restarts and the restart limit", () => {
	expect(problemFacts(undefined)).toEqual([]);
	expect(problemFacts({ exitCode: 2, restarts: 0, maxRestarts: 2 })).toEqual([
		{ label: "Exit code", value: "2" },
		{ label: "Restarts", value: "0" },
		{ label: "Restart limit", value: "2" },
	]);
	expect(problemFacts({ restarts: 3 })).toEqual([{ label: "Restarts", value: "3" }]);
});
