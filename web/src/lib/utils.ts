import { createCn } from "cn/config";

const THEME_RADII = ["control", "control-inner", "card", "overlay"];
const THEME_ANIMATIONS = ["skeleton"];

export const cn = createCn({ extend: { theme: { radius: THEME_RADII, animate: THEME_ANIMATIONS } } });

export function formatShortId(id: string): string {
	if (!id) return "";
	return id.slice(-8);
}
