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

/** The exit code, the restarts and the restart limit a problem or event reports, each its own chip. */
export function problemFacts(numbers: ProblemNumbers | undefined): Fact[] {
	const facts: Fact[] = [];
	if (numbers?.exitCode !== undefined) facts.push({ label: "Exit code", value: String(numbers.exitCode) });
	if (numbers?.restarts !== undefined) facts.push({ label: "Restarts", value: String(numbers.restarts) });
	if (numbers?.maxRestarts !== undefined) facts.push({ label: "Restart limit", value: String(numbers.maxRestarts) });
	return facts;
}
