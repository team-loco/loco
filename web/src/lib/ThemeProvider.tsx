import { useEffect, useLayoutEffect, useState, useSyncExternalStore } from "react";
import { useLocation } from "react-router";

import { useAuth } from "@/auth/AuthProvider";

import { AccountPreferencesContext, useLoadAccountPreferences, useSaveAccountPreferences } from "./preferences";
import {
	applyTheme,
	colorThemes,
	modes,
	pageTheme,
	readColorTheme,
	readMode,
	resolveMode,
	storeColorTheme,
	storeMode,
	subscribeSystemTheme,
	systemPrefersDark,
	type ColorTheme,
	type Mode,
} from "./theme";
import { ThemeContext } from "./theme-context";
import { ThemeStylesheet } from "./ThemeStylesheet";

const THEME_SOUND_VOLUME = 0.4;

function playThemeSound(toDark: boolean) {
	const audio = new Audio(toDark ? "/darkMode.wav" : "/lightMode.wav");
	audio.volume = THEME_SOUND_VOLUME;
	void audio.play().catch(() => undefined);
}

export function ThemeProvider({ children }: { children: React.ReactNode }) {
	const { isAuthenticated } = useAuth();
	const account = useLoadAccountPreferences(isAuthenticated);
	const save = useSaveAccountPreferences();
	// Until the account's preferences load, and while nobody is signed in, the page keeps what this browser last showed.
	const [browserMode, setBrowserMode] = useState<Mode>(readMode);
	const [browserColor, setBrowserColor] = useState<ColorTheme>(readColorTheme);
	const mode = modes.find((item) => item.stored === account?.colorMode)?.id ?? browserMode;
	const color = colorThemes.find((item) => item.stored === account?.colorTheme)?.id ?? browserColor;
	const systemDark = useSyncExternalStore(subscribeSystemTheme, systemPrefersDark);
	const { pathname } = useLocation();
	const resolved = resolveMode(mode, systemDark);
	const page = pageTheme(pathname, isAuthenticated, resolved, color);

	useLayoutEffect(() => {
		applyTheme(page.mode, page.color);
	}, [page.mode, page.color]);

	useEffect(() => {
		storeMode(mode);
		storeColorTheme(color);
	}, [mode, color]);

	const changeMode = (next: Mode) => {
		if (isAuthenticated) save({ colorMode: modes.find((item) => item.id === next)?.stored });
		else setBrowserMode(next);
		const nextResolved = resolveMode(next, systemDark);
		if (nextResolved !== resolved && account?.sounds !== false) playThemeSound(nextResolved === "dark");
	};

	const changeColor = (next: ColorTheme) => {
		if (isAuthenticated) save({ colorTheme: colorThemes.find((item) => item.id === next)?.stored });
		else setBrowserColor(next);
	};

	const contextValue = { theme: page.mode, mode, setMode: changeMode, color, setColor: changeColor };

	return (
		<ThemeContext value={contextValue}>
			<ThemeStylesheet color={page.color} />
			<AccountPreferencesContext value={account}>{children}</AccountPreferencesContext>
		</ThemeContext>
	);
}
