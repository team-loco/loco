import { ColorMode, ColorTheme as StoredColorTheme } from "@gen/loco/user/v1/preferences_pb";

import { readStorage, removeStorage, writeStorage } from "./storage";

export const modes = [
	{ id: "system", name: "System", stored: ColorMode.SYSTEM },
	{ id: "light", name: "Light", stored: ColorMode.LIGHT },
	{ id: "dark", name: "Dark", stored: ColorMode.DARK },
] as const;
export type Mode = (typeof modes)[number]["id"];
export type ResolvedTheme = Exclude<Mode, "system">;

export const colorThemes = [
	{ id: "loco", name: "Loco", stored: StoredColorTheme.LOCO },
	{ id: "catppuccin", name: "Catppuccin", stored: StoredColorTheme.CATPPUCCIN },
	{ id: "rose-pine", name: "Rosé Pine", stored: StoredColorTheme.ROSE_PINE },
	{ id: "solarized", name: "Solarized", stored: StoredColorTheme.SOLARIZED },
	{ id: "neobrutal", name: "Neobrutalism", stored: StoredColorTheme.NEOBRUTAL },
	{ id: "paper", name: "GitHub", stored: StoredColorTheme.PAPER },
	{ id: "mint", name: "Mint", stored: StoredColorTheme.MINT },
] as const;
export type ColorTheme = (typeof colorThemes)[number]["id"];
export const defaultColorTheme = "loco" satisfies ColorTheme;

const modeKey = "loco:mode:v1";
const colorKey = "loco:color:v1";
const darkQuery = "(prefers-color-scheme: dark)";

export function parseMode(value: string | null): Mode {
	return modes.find((mode) => mode.id === value)?.id ?? "system";
}

export function resolveMode(mode: Mode, systemDark: boolean): ResolvedTheme {
	if (mode === "system") {
		return systemDark ? "dark" : "light";
	}
	return mode;
}

export function parseColorTheme(value: string | null): ColorTheme {
	if (value === "gruvbox") return "solarized";
	return colorThemes.find((theme) => theme.id === value)?.id ?? defaultColorTheme;
}

/** The colour theme and mode the page last showed, for its first paint. */
export function readColorTheme(): ColorTheme {
	return parseColorTheme(readStorage(colorKey));
}

export function storeColorTheme(color: ColorTheme): void {
	writeStorage(colorKey, color);
}

export function readMode(): Mode {
	return parseMode(readStorage(modeKey));
}

export function storeMode(mode: Mode): void {
	if (mode === "system") {
		removeStorage(modeKey);
		return;
	}
	writeStorage(modeKey, mode);
}

export function systemPrefersDark(): boolean {
	return window.matchMedia(darkQuery).matches;
}

export function subscribeSystemTheme(onChange: () => void): () => void {
	const query = window.matchMedia(darkQuery);
	query.addEventListener("change", onChange);
	return () => {
		query.removeEventListener("change", onChange);
	};
}

const splashPath = "/";

export interface PageTheme {
	mode: ResolvedTheme;
	color: ColorTheme;
}

export function pageTheme(pathname: string, signedIn: boolean, mode: ResolvedTheme, color: ColorTheme): PageTheme {
	if (pathname === splashPath && !signedIn) {
		return { mode: "light", color: defaultColorTheme };
	}
	return { mode, color };
}

export function applyTheme(resolved: ResolvedTheme, color: ColorTheme): void {
	const root = document.documentElement;
	root.classList.toggle("dark", resolved === "dark");
	root.dataset["theme"] = color;
}
