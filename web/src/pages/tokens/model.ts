import { EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import type { EntityScope, Token } from "@gen/loco/token/v1/token_pb";

import { accessLabel, scopeNameOf, scopesFor, SCOPE_NAMES, type ScopeName } from "@/lib/access";
import { pluralize } from "@/lib/format";
import { DAY_MS, formatRelative, maybeTsMs } from "@/lib/time";
import { formatShortId } from "@/lib/utils";

export type NodeKind = "org" | "ws" | "res" | "user" | "system";
export type Level = 1 | 2 | 3;

export const OWNER_KEYS = ["org", "ws", "user"] as const;
export type OwnerKey = (typeof OWNER_KEYS)[number];
export const OWNER_TITLE: Record<OwnerKey, string> = {
	org: "Organization",
	ws: "Workspace",
	user: "Personal",
};

export const LEVELS: Level[] = [1, 2, 3];

export const ALLOWS: Record<NodeKind, string[]> = {
	org: [
		"View the organization, its workspaces and members",
		"Create workspaces and add members",
		"Delete the organization and remove members",
	],
	ws: [
		"List resources, environments and members",
		"Create resources and environments, add members",
		"Delete the workspace or environments, remove members",
	],
	res: [
		"View status, logs, events and deployments",
		"Deploy, scale, restart, edit variables and domains",
		"Delete the resource",
	],
	user: [
		"View your profile, organizations and workspaces",
		"Update your profile and create organizations",
		"Delete your account",
	],
	system: ["Read anything on the platform", "Change anything on the platform", "Administer the platform"],
};

export function defaultExpirySeconds(maxSeconds: bigint): number {
	return Math.min((30 * DAY_MS) / 1000, Number(maxSeconds));
}

const HOUR_MS = 3_600_000;
export const TOKEN_NAME_RE = /^[a-z0-9][a-z0-9-]+$/;

export function sanitizeTokenName(raw: string): string {
	return raw.toLowerCase().replace(/[^a-z0-9-]/g, "-");
}

export function customExpiryError(atMs: number, now: number, maxSeconds: bigint): string | null {
	if (Number.isNaN(atMs)) return "Pick a date and time.";
	if (atMs < now + HOUR_MS) return "Pick a time at least an hour from now.";
	const maxMs = Number(maxSeconds) * 1000;
	if (atMs > now + maxMs) return `Tokens can last at most ${pluralize(Math.floor(maxMs / DAY_MS), "day")}.`;
	return null;
}

export function expiryOptions(maxSeconds: bigint): number[] {
	const maximum = Number(maxSeconds);
	return [1, 7, 14, 30]
		.map((days) => (days * DAY_MS) / 1000)
		.filter((seconds) => seconds < maximum)
		.concat(maximum);
}

export interface EntityNode {
	key: string;
	kind: NodeKind;
	entityType: EntityType;
	id: string;
	label: string;
	parent: EntityNode | null;
	/** How many resources a workspace holds, when the caller can read it. */
	resources?: number;
}

/** The entities the page knows, by nodeKey. */
export type Entities = ReadonlyMap<string, EntityNode>;

export interface HeldScopes {
	scopes: Set<string>;
	system: Set<Level>;
}

export type Grants = Map<string, ScopeName[]>;

export function nodeKey(entityType: EntityType, id: string): string {
	return `${entityType.toString()}:${id}`;
}

export function entityNode(
	entityType: EntityType,
	id: string,
	label: string,
	parent: EntityNode | null,
	resources?: number,
): EntityNode {
	const node: EntityNode = { key: nodeKey(entityType, id), kind: kindOf(entityType), entityType, id, label, parent };
	if (resources !== undefined) node.resources = resources;
	return node;
}

export function kindOf(entityType: EntityType): NodeKind {
	switch (entityType) {
		case EntityType.ORGANIZATION:
			return "org";
		case EntityType.WORKSPACE:
			return "ws";
		case EntityType.RESOURCE:
			return "res";
		case EntityType.USER:
			return "user";
		case EntityType.SYSTEM:
			return "system";
		case EntityType.UNSPECIFIED:
			return "system";
	}
}

/** The level a scope stands for: read 1, write 2, admin 3, and 0 for a scope that grants no access. Levels are labels, never ranks. */
function scopeLevel(scope: Scope): Level | 0 {
	const name = scopeNameOf(scope);
	return name === null ? 0 : ((SCOPE_NAMES.indexOf(name) + 1) as Level);
}

function levelScope(level: Level): Scope {
	switch (level) {
		case 1:
			return Scope.READ;
		case 2:
			return Scope.WRITE;
		case 3:
			return Scope.ADMIN;
	}
}

export function buildHeld(scopes: EntityScope[]): HeldScopes {
	const held: HeldScopes = { scopes: new Set(), system: new Set() };
	for (const s of scopes) {
		const level = scopeLevel(s.scope);
		if (level === 0) continue;
		if (s.entityType === EntityType.SYSTEM) {
			held.system.add(level);
			continue;
		}
		const key = nodeKey(s.entityType, s.entityId);
		held.scopes.add(`${key}#${level.toString()}`);
	}
	return held;
}

export function holds(held: HeldScopes, node: EntityNode, level: Level): boolean {
	// A system admin holds every scope.
	if (held.system.has(level) || held.system.has(3)) return true;
	for (let cur: EntityNode | null = node; cur !== null; cur = cur.parent) {
		if (held.scopes.has(`${cur.key}#${level.toString()}`)) return true;
	}
	return false;
}

/** The largest level the caller can hand out on the node: the one whose every scope (read through it) they hold. */
export function heldLevel(held: HeldScopes, node: EntityNode): Level | 0 {
	for (const level of [3, 2, 1] as const) {
		if (LEVELS.filter((l) => l <= level).every((l) => holds(held, node, l))) return level;
	}
	return 0;
}

/** The largest preset the scopes contain (read, then write, then admin), or 0 when they do not hold read. */
export function presetWithin(scopes: readonly ScopeName[]): Level | 0 {
	for (const level of [3, 2, 1] as const) {
		if (scopesFor(level).every((s) => scopes.includes(s))) return level;
	}
	return 0;
}

export function tokenGrants(token: Token): Grants {
	const grants: Grants = new Map();
	for (const s of token.scopes) {
		const name = scopeNameOf(s.scope);
		if (name === null) continue;
		const key = nodeKey(s.entityType, s.entityId);
		const held = grants.get(key) ?? [];
		if (!held.includes(name))
			grants.set(
				key,
				SCOPE_NAMES.filter((n) => n === name || held.includes(n)),
			);
	}
	return grants;
}

export function grantsToScopes(
	items: { node: EntityNode; level: Level }[],
): { entityType: EntityType; entityId: string; scope: Scope }[] {
	const out: { entityType: EntityType; entityId: string; scope: Scope }[] = [];
	for (const it of items) {
		for (const level of LEVELS) {
			if (level > it.level) break;
			out.push({ entityType: it.node.entityType, entityId: it.node.id, scope: levelScope(level) });
		}
	}
	return out;
}

export function resolveNode(entities: Entities, key: string): EntityNode {
	return (
		entities.get(key) ?? {
			key,
			kind: "system",
			entityType: EntityType.UNSPECIFIED,
			id: key,
			label: key,
			parent: null,
		}
	);
}

/** Adds the scopes' entities the page could not name, labelled by a short ID. */
export function withScopeEntities(entities: Entities, scopes: EntityScope[]): Entities {
	const nodes = new Map(entities);
	for (const s of scopes) {
		const key = nodeKey(s.entityType, s.entityId);
		if (nodes.has(key)) continue;
		nodes.set(key, entityNode(s.entityType, s.entityId, formatShortId(s.entityId), null));
	}
	return nodes;
}

const KIND_ORDER: Record<NodeKind, number> = { system: 0, user: 1, org: 2, ws: 3, res: 4 };

/** Orders keys by kind; organizations keep the entities' order, which puts the active one first, and the rest sort by name. */
export function sortKeys(entities: Entities, keys: string[]): string[] {
	const index = new Map([...entities.keys()].map((k, i) => [k, i]));
	const at = (k: string) => index.get(k) ?? Number.MAX_SAFE_INTEGER;
	return keys.toSorted((a, b) => {
		const na = resolveNode(entities, a);
		const nb = resolveNode(entities, b);
		const kd = KIND_ORDER[na.kind] - KIND_ORDER[nb.kind];
		if (kd !== 0) return kd;
		return na.kind === "org" ? at(a) - at(b) : na.label.localeCompare(nb.label);
	});
}

export interface AccessChip {
	key: string;
	scopes: ScopeName[];
	node: EntityNode;
}

export interface Creator {
	name: string;
	avatarUrl: string;
}

export interface ScopeGroup {
	scopes: ScopeName[];
	nodes: EntityNode[];
}

/** The chips with the same exact scopes, the groups holding the most scopes first. */
export function accessByScopes(chips: readonly AccessChip[]): ScopeGroup[] {
	const groups = new Map<string, ScopeGroup>();
	for (const c of chips) {
		const label = accessLabel(c.scopes);
		const group = groups.get(label) ?? { scopes: c.scopes, nodes: [] };
		group.nodes.push(c.node);
		groups.set(label, group);
	}
	return [...groups.values()].toSorted((a, b) => b.scopes.length - a.scopes.length);
}

const CHIP_NAMES = 3;

/** How an access chip names a grant: "<name> org", "<name> workspace", or the bare name. */
export function chipName(node: EntityNode): string {
	if (node.kind === "org") return `${node.label} org`;
	if (node.kind === "ws") return `${node.label} workspace`;
	return node.label;
}

/** Joins chip names, collapsing past three to "a, b, c +N". */
export function collapsedNames(names: readonly string[]): string {
	const shown = names.slice(0, CHIP_NAMES).join(", ");
	return names.length > CHIP_NAMES ? `${shown} +${(names.length - CHIP_NAMES).toString()}` : shown;
}

export function accessChips(entities: Entities, token: Token): AccessChip[] {
	const grants = tokenGrants(token);
	return sortKeys(entities, [...grants.keys()])
		.map((key) => ({ key, scopes: grants.get(key) ?? [], node: resolveNode(entities, key) }))
		.toSorted((a, b) => b.scopes.length - a.scopes.length);
}

const ALLOWS_SCOPE: Record<NodeKind, string> = {
	org: "",
	ws: " (selected workspaces)",
	res: " (selected resources)",
	user: "",
	system: "",
};

export function allowsFor(kinds: { kind: NodeKind; level: Level }[]): string[] {
	const max = new Map<NodeKind, Level>();
	for (const k of kinds) {
		if (k.level > (max.get(k.kind) ?? 0)) max.set(k.kind, k.level);
	}
	return [...max.entries()]
		.toSorted(([a], [b]) => KIND_ORDER[a] - KIND_ORDER[b])
		.flatMap(([kind, level]) => ALLOWS[kind].slice(0, level).map((line) => `${line}${ALLOWS_SCOPE[kind]}`));
}

export const EXPIRING_DAYS = 7;

export type TokenStatus = "active" | "expiring" | "expired";

export function tokenStatus(token: Token, now: number): TokenStatus {
	const exp = maybeTsMs(token.expiresAt);
	if (exp === undefined) return "active";
	if (exp < now) return "expired";
	if (exp - now <= EXPIRING_DAYS * DAY_MS) return "expiring";
	return "active";
}

export function expiresLabel(token: Token, now: number): string {
	const exp = maybeTsMs(token.expiresAt) ?? now;
	const when = formatRelative(exp, now);
	return exp < now ? `expired ${when}` : when;
}

export function lastUsedLabel(token: Token, now: number): string {
	const used = maybeTsMs(token.lastUsedAt);
	return used === undefined ? "never" : formatRelative(used, now, { past: true });
}

export function matchesQuery(entities: Entities, token: Token, q: string, creator = ""): boolean {
	if (q === "") return true;
	if (token.name.toLowerCase().includes(q) || creator.toLowerCase().includes(q)) return true;
	for (const s of token.scopes) {
		const node = entities.get(nodeKey(s.entityType, s.entityId));
		if (node?.label.toLowerCase().includes(q) === true) return true;
	}
	return false;
}
