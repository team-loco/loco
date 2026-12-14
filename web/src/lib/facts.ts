/** A labelled value, shown as one small chip. */
export interface Fact {
	label: string;
	value: string;
}

interface ProblemNumbers {
	exitCode?: number | undefined;
	restarts?: number | undefined;
	maxRestarts?: number | undefined;
}

/** The exit code and restarts a problem or event reports; "0 of 2" under a restart limit. */
export function problemFacts(numbers: ProblemNumbers | undefined): Fact[] {
	const facts: Fact[] = [];
	if (numbers?.exitCode !== undefined) facts.push({ label: "Exit code", value: String(numbers.exitCode) });
	if (numbers?.restarts !== undefined) {
		const limit = numbers.maxRestarts === undefined ? "" : ` of ${numbers.maxRestarts}`;
		facts.push({ label: "Restarts", value: `${numbers.restarts}${limit}` });
	}
	return facts;
}
