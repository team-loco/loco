import { useCallback, useSyncExternalStore } from "react";

type StorageArea = "local" | "session";

function storageFor(area: StorageArea): Storage {
	return area === "local" ? window.localStorage : window.sessionStorage;
}

const listeners = new Set<() => void>();

function notify(): void {
	for (const listener of listeners) listener();
}

/** For code that runs outside render. Components read through `useStoredValue` or `useStoredJSON`. */
export function readStorage(key: string, area: StorageArea = "local"): string | null {
	try {
		return storageFor(area).getItem(key);
	} catch {
		return null;
	}
}

export function writeStorage(key: string, value: string, area: StorageArea = "local"): boolean {
	try {
		storageFor(area).setItem(key, value);
		return true;
	} catch {
		return false;
	} finally {
		notify();
	}
}

export function removeStorage(key: string, area: StorageArea = "local"): void {
	try {
		storageFor(area).removeItem(key);
	} catch {
		return;
	} finally {
		notify();
	}
}

function subscribe(listener: () => void): () => void {
	listeners.add(listener);
	window.addEventListener("storage", listener);
	return () => {
		listeners.delete(listener);
		window.removeEventListener("storage", listener);
	};
}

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
	const raw = useSyncExternalStore(subscribe, () => (key === null ? null : readStorage(key, area)));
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
	const value = useSyncExternalStore(subscribe, () => readStorage(key) ?? fallback);
	const update = useCallback((next: string) => writeStorage(key, next), [key]);
	return [value, update];
}
