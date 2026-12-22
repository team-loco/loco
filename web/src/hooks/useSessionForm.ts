import { useRef, useState } from "react";

import { useStoredJSON } from "@/lib/useStorage";

/**
 * A dialog's fields, kept in the tab's session so a page load such as a connection round-trip brings them back.
 * The dialog edits its own copy, saved whole on each edit, so it stays editable when storage refuses writes.
 */
export function useSessionForm<T>(
	key: string,
	parse: (value: unknown) => T,
): [T, (next: (current: T) => T) => void, () => void] {
	const [stored, update] = useStoredJSON(key, parse, "session");
	const [value, setValue] = useState(stored);
	const latestRef = useRef(stored);
	const edit = (next: (current: T) => T) => {
		const changed = next(latestRef.current);
		latestRef.current = changed;
		setValue(changed);
		update(() => changed);
	};
	const clear = () => {
		update(() => null);
	};
	return [value, edit, clear];
}
