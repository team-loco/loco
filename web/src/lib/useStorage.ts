import { useCallback, useSyncExternalStore } from "react";

import { readStorage, removeStorage, subscribeStorage, writeStorage, type StorageArea } from "./storage";

function parseJSON(raw: string | null): unknown {
	if (raw === null) return null;
	try {
		return JSON.parse(raw);
	} catch {
		return null;
	}
}

export function useStoredJSON<T>(
	key: string | null,
	parse: (value: unknown) => T,
	area: StorageArea = "local",
): [T, (fn: (current: T) => T | null) => boolean] {
	const raw = useSyncExternalStore(subscribeStorage, () => (key === null ? null : readStorage(key, area)));
	const update = useCallback(
		(fn: (current: T) => T | null): boolean => {
			if (key === null) return false;
			const next = fn(parse(parseJSON(readStorage(key, area))));
			let saved = true;
			if (next === null) removeStorage(key, area);
			else saved = writeStorage(key, JSON.stringify(next), area);
			return saved;
		},
		[key, parse, area],
	);
	return [parse(parseJSON(raw)), update];
}

export function useStoredValue(key: string, fallback: string): [string, (value: string) => boolean] {
	const value = useSyncExternalStore(subscribeStorage, () => readStorage(key) ?? fallback);
	const update = useCallback((next: string) => writeStorage(key, next), [key]);
	return [value, update];
}
