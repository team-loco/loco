import { useState } from "react";

function differs(a: unknown, b: unknown): boolean {
	return JSON.stringify(a) !== JSON.stringify(b);
}

function without<T extends object>(fields: Partial<T>, keys: readonly (keyof T)[]): Partial<T> {
	return Object.fromEntries(Object.entries(fields).filter(([key]) => !keys.includes(key as keyof T))) as Partial<T>;
}

/**
 * A form over saved values that can change while it is open. A field without an edit shows its saved value;
 * an edit remembers the value it started from, which tells it apart from a change someone else saved.
 * Setting a field back to that value takes the edit back. `sections` names the section that shows each field;
 * a field it leaves out is never a conflict, because its save merges both changes.
 */
export function useFieldEdits<T extends object>(saved: T, sections: Partial<Record<keyof T, string>>) {
	const [state, setState] = useState<{ edits: Partial<T>; from: Partial<T> }>({ edits: {}, from: {} });
	const { edits, from } = state;
	const [changed, setChanged] = useState<readonly string[]>([]);
	const form: T = { ...saved, ...edits };
	const edited = Object.keys(edits) as (keyof T)[];
	const drop = (keys: readonly (keyof T)[]) => {
		setState((current) => ({ edits: without(current.edits, keys), from: without(current.from, keys) }));
	};
	const patch = (change: Partial<T>) => {
		const keys = Object.keys(change) as (keyof T)[];
		const started = Object.fromEntries(keys.map((key) => [key, saved[key]])) as Partial<T>;
		setState((current) => {
			const next = { edits: { ...current.edits, ...change }, from: { ...started, ...current.from } };
			const undone = keys.filter((key) => !differs(next.edits[key], next.from[key]));
			return { edits: without(next.edits, undone), from: without(next.from, undone) };
		});
	};
	return {
		form,
		edits,
		/** The saved values the edits started from. */
		from: { ...saved, ...from },
		patch,
		drop,
		clear: () => {
			setState({ edits: {}, from: {} });
			setChanged([]);
		},
		/** The sections whose edits the last `yieldConflicts` took back. */
		changed,
		/** Takes back each edit of a field someone else saved a different value for, and reports whether there was one. */
		yieldConflicts: () => {
			const savedByOthers = edited.filter((key) => differs(from[key], saved[key]) && differs(edits[key], saved[key]));
			const conflicts = savedByOthers.filter((key) => sections[key] !== undefined);
			setChanged([...new Set(conflicts.flatMap((key) => sections[key] ?? []))]);
			drop(conflicts);
			return conflicts.length > 0;
		},
	};
}
