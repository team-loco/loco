import { useState } from "react";

function differs(a: unknown, b: unknown): boolean {
	return JSON.stringify(a) !== JSON.stringify(b);
}

/**
 * A form over saved values that can change while it is open. A field without an edit shows its saved value;
 * an edit remembers the value it started from, which tells it apart from a change someone else saved.
 */
export function useFieldEdits<T extends object>(saved: T) {
	const [state, setState] = useState<{ edits: Partial<T>; from: Partial<T> }>({ edits: {}, from: {} });
	const { edits, from } = state;
	const form: T = { ...saved, ...edits };
	const edited = Object.keys(edits) as (keyof T)[];
	const patch = (change: Partial<T>) => {
		const started = Object.fromEntries((Object.keys(change) as (keyof T)[]).map((key) => [key, saved[key]]));
		setState((current) => ({
			edits: { ...current.edits, ...change },
			from: { ...(started as Partial<T>), ...current.from },
		}));
	};
	const drop = (keys: readonly (keyof T)[]) => {
		const without = (fields: Partial<T>) =>
			Object.fromEntries(Object.entries(fields).filter(([key]) => !keys.includes(key as keyof T))) as Partial<T>;
		setState((current) => ({ edits: without(current.edits), from: without(current.from) }));
	};
	return {
		form,
		edits,
		/** The saved values the edits started from. */
		from: { ...saved, ...from },
		/** The edited fields someone else saved a different value for. */
		conflicts: edited.filter((key) => differs(from[key], saved[key]) && differs(edits[key], saved[key])),
		patch,
		drop,
		clear: () => {
			setState({ edits: {}, from: {} });
		},
	};
}
