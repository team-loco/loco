import { Scope } from "@gen/loco/token/v1/token_pb";

export type ScopeName = "read" | "write" | "admin";
/** The grant presets: 0 holds nothing, 1 read, 2 read and write, 3 read, write and admin. */
export type AccessLevel = 0 | 1 | 2 | 3;

export const SCOPE_NAMES: ScopeName[] = ["read", "write", "admin"];
export const LEVEL_LABEL: Record<AccessLevel, string> = { 0: "None", 1: "Read", 2: "Write", 3: "Admin" };
export const LEVEL_TEXT: Record<AccessLevel, string> = {
	0: "text-fg3",
	1: "text-fg2",
	2: "text-info-fg",
	3: "text-warn-fg",
};

export function scopeNameOf(scope: Scope): ScopeName | null {
	switch (scope) {
		case Scope.READ:
			return "read";
		case Scope.WRITE:
			return "write";
		case Scope.ADMIN:
			return "admin";
		case Scope.MEMBER:
		case Scope.UNSPECIFIED:
			return null;
	}
}

export function scopeOf(name: ScopeName): Scope {
	switch (name) {
		case "read":
			return Scope.READ;
		case "write":
			return Scope.WRITE;
		case "admin":
			return Scope.ADMIN;
	}
}

/** The scopes a preset grants. */
export function scopesFor(level: AccessLevel): ScopeName[] {
	return SCOPE_NAMES.slice(0, level);
}

/** The preset whose scopes are exactly `scopes`, or null for any other set. */
export function presetOf(scopes: readonly ScopeName[]): AccessLevel | null {
	for (const level of [0, 1, 2, 3] as const) {
		const preset = scopesFor(level);
		if (preset.length === new Set(scopes).size && preset.every((s) => scopes.includes(s))) return level;
	}
	return null;
}

/** The label of a preset, or the exact scopes held when they are not one ("write only"). */
export function accessLabel(scopes: readonly ScopeName[]): string {
	const preset = presetOf(scopes);
	if (preset !== null) return LEVEL_LABEL[preset];
	return `${SCOPE_NAMES.filter((s) => scopes.includes(s)).join(", ")} only`;
}

export function accessText(scopes: readonly ScopeName[]): string {
	const preset = presetOf(scopes);
	return preset === null ? "text-fg2" : LEVEL_TEXT[preset];
}

/** Orders access sets: the larger preset first, then the sets that are no preset, each by scope names. */
export function compareAccess(a: readonly ScopeName[], b: readonly ScopeName[]): number {
	const rank = (scopes: readonly ScopeName[]) => presetOf(scopes) ?? -1;
	return rank(b) - rank(a) || a.join().localeCompare(b.join());
}
