export type StorageArea = "local" | "session";

function storageFor(area: StorageArea): Storage {
	return area === "local" ? window.localStorage : window.sessionStorage;
}

const listeners = new Set<() => void>();

function notify(): void {
	for (const listener of listeners) listener();
}

/** For code that runs outside render. Components read through the hooks in `useStorage.ts`. */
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

export function subscribeStorage(listener: () => void): () => void {
	listeners.add(listener);
	window.addEventListener("storage", listener);
	return () => {
		listeners.delete(listener);
		window.removeEventListener("storage", listener);
	};
}
