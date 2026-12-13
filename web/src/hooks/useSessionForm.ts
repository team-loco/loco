import { useState } from "react";

import { useStoredJSON } from "@/lib/storage";

/**
 * A dialog's fields, kept in the tab's session so a page load such as a connection round-trip brings them back.
 * The dialog edits its own copy, so it stays editable when storage refuses writes.
 */
export function useSessionForm<T>(
	key: string,
	parse: (value: unknown) => T,
): [T, (next: (current: T) => T) => void, () => void] {
	const [stored, update] = useStoredJSON(key, parse, "session");
	const [value, setValue] = useState(stored);
	const edit = (next: (current: T) => T) => {
		setValue(next);
		update(next);
	};
	const clear = () => {
		update(() => null);
	};
	return [value, edit, clear];
}
