import { volumeFacts } from "@/lib/volume";
import type { SizeOptions } from "@/lib/sizing";
import type { RailpackQuery } from "@/hooks/useRailpackStart";
import { startSummary } from "@/lib/start-command";
import { cpuWith, memoryWith, type SizeOption } from "@/lib/sizing";

import type { Baseline, SettingsDraft } from "./settings-draft";

export const GROUP_IDS = ["source", "compute", "network", "env", "rollout", "general", "danger"] as const;
export type GroupId = (typeof GROUP_IDS)[number];

/** What a row's value in plain words reads from. */
export interface SummaryInput {
	/** The settings as they will be once the draft saves. */
	want: Baseline;
	sizes: SizeOptions;
	/** The saved GitHub source, as "repository on branch". */
	source: string | undefined;
	/** What is known of how the image starts. */
	railpack: RailpackQuery;
	/** Hostnames the resource answers on in this environment. */
	hostnames: readonly string[];
	worker: boolean;
	/** Names of the variables the resource runs with. */
	variables: readonly string[];
	/** Names of the regions the resource runs in. */
	regions: readonly string[];
	/** The volume the settings hold once saved. */
	volume: { name: string | undefined; sizeGib: string; path: string } | undefined;
}

interface RowSpec {
	label: string;
	/** Draft keys whose change marks the row unsaved. */
	fields: readonly (keyof SettingsDraft)[];
	/** Error keys, by prefix, that belong to the row. */
	errors: readonly string[];
	summary: (input: SummaryInput) => string;
}

function labelOf(options: readonly SizeOption[], value: string): string {
	return options.find((o) => o.value === value)?.label ?? value;
}

function plural(count: number, noun: string): string {
	return `${count.toString()} ${noun}${count === 1 ? "" : "s"}`;
}

/** The start command of an image Railpack did not build, once its build is read. */
function imageStart({ loading, error }: RailpackQuery): string {
	if (loading) return "Loading";
	return error === null ? "The image's own" : "Unavailable";
}

export const ROWS = {
	image: {
		label: "Deploy from",
		fields: ["image"],
		errors: ["image"],
		summary: ({ want, source }) => source ?? (want.image === "" ? "No image yet" : want.image),
	},
	command: {
		label: "Start command",
		fields: ["command", "args"],
		errors: ["command"],
		summary: ({ want, railpack }) => startSummary(want, railpack.start, imageStart(railpack)),
	},
	regions: {
		label: "Regions",
		fields: ["regions"],
		errors: ["regions"],
		summary: ({ regions }) => (regions.length === 0 ? "None" : regions.join(", ")),
	},
	scaling: {
		label: "Scaling",
		fields: ["scaling"],
		errors: ["scaling"],
		summary: ({ want, volume }) => {
			if (volume !== undefined) return "One replica, fixed by the volume";
			const scaling = Object.values(want.scaling)[0];
			if (scaling === undefined) return "Available once deployed";
			if (scaling.maxReplicas > scaling.replicas)
				return `${scaling.replicas.toString()} to ${scaling.maxReplicas.toString()} replicas per region, at ${scaling.cpuTarget.toString()}% CPU`;
			return `${plural(scaling.replicas, "replica")} per region`;
		},
	},
	size: {
		label: "Size",
		fields: ["cpu", "memory"],
		errors: [],
		summary: ({ want, sizes }) => {
			if (want.cpu === "" || want.memory === "") return "Available once deployed";
			return `${labelOf(cpuWith(sizes.cpu, want.cpu), want.cpu)}, ${labelOf(memoryWith(sizes.memory, want.memory), want.memory)} per replica`;
		},
	},
	net: {
		label: "Access and domains",
		fields: ["isPublic", "port", "subdomain", "appDomain"],
		errors: ["port", "appDomain", "subdomain"],
		summary: ({ want, worker, hostnames }) => {
			if (worker) return "A worker, with no traffic";
			const access = `${want.isPublic ? "Public" : "Internal"}, on port ${want.port}`;
			return want.isPublic && hostnames.length > 0 ? `${access}, ${hostnames.join(", ")}` : access;
		},
	},
	health: {
		label: "Health check",
		fields: ["health"],
		errors: ["health", "healthPath", "healthInterval", "healthTimeout", "healthFailures"],
		summary: ({ want }) => (want.health.enabled ? `${want.health.path} every ${want.health.interval} sec` : "Off"),
	},
	volume: {
		label: "Volume",
		fields: ["volume", "volumeSize"],
		errors: ["volume"],
		summary: ({ volume }) =>
			volume === undefined
				? "None"
				: volumeFacts(volume)
						.map((fact) => fact.value)
						.join(" "),
	},
	env: {
		label: "Variables",
		fields: ["added", "env", "removedEnv"],
		errors: ["added"],
		summary: ({ variables }) => (variables.length === 0 ? "None" : variables.join(", ")),
	},
	observability: {
		label: "Observability",
		fields: ["observability"],
		errors: ["traceSampling"],
		summary: ({ want }) =>
			`${want.observability.injectOtel ? "SDK environment set by Loco" : "SDK environment not set"}, ${want.observability.traceSampling}% of traces kept`,
	},
	deployment: {
		label: "Restarts and timeout",
		fields: ["restartPolicy", "maxRestarts", "deployTimeout"],
		errors: ["maxRestarts", "deployTimeout"],
		summary: ({ want }) => {
			let restarts = "Never restart";
			if (want.restartPolicy === "on-failure") restarts = `Restart on failure, up to ${want.maxRestarts}`;
			else if (want.restartPolicy === "always") restarts = "Always restart";
			return `${restarts}. Healthy within ${want.deployTimeout} sec`;
		},
	},
} satisfies Record<string, RowSpec>;

export type RowId = keyof typeof ROWS;

interface GroupSpec {
	label: string;
	rows: readonly RowId[];
	/** Plain fields shown without rows, by the draft key and its name. */
	plain?: Partial<Record<keyof SettingsDraft, string>>;
	/** What search matches for a group without rows. */
	keywords?: string;
}

export const GROUPS: Record<GroupId, GroupSpec> = {
	source: { label: "Source", rows: ["image", "command"] },
	compute: { label: "Compute", rows: ["regions", "scaling", "size", "volume"] },
	network: { label: "Network", rows: ["net", "health"] },
	env: { label: "Environment", rows: ["env", "observability"] },
	rollout: { label: "Rollout", rows: ["deployment"] },
	general: {
		label: "General",
		rows: [],
		plain: { name: "Name", description: "Description" },
		keywords: "general name description",
	},
	danger: { label: "Danger zone", rows: [], keywords: "danger zone delete resource" },
};

export const DEFAULT_GROUP: GroupId = "source";

export function isGroupId(value: string | null): value is GroupId {
	return GROUP_IDS.some((id) => id === value);
}

function isRowId(value: string | null): value is RowId {
	return value !== null && Object.hasOwn(ROWS, value);
}

export function groupOf(row: RowId): GroupId {
	return GROUP_IDS.find((id) => GROUPS[id].rows.includes(row)) ?? DEFAULT_GROUP;
}

/** The id the section of a row or the general group carries in the page. */
export function sectionId(id: RowId | "general"): string {
	return `set-${id}`;
}

/** Where a link to one setting opens: its group, and the one row left open when the link names a row. */
export interface SettingsTarget {
	group: GroupId;
	only: RowId | undefined;
}

/** Reads `?set=` or a `#set-` hash. */
export function linkedTarget(set: string | null, hash: string): SettingsTarget | undefined {
	const name = set ?? (hash.startsWith("#set-") ? hash.slice("#set-".length) : null);
	if (isRowId(name)) return { group: groupOf(name), only: name };
	if (name === "general" || name === "danger") return { group: name, only: undefined };
	return undefined;
}

/** Every section a settings page can show, in the order its groups list them. */
export const SECTION_ORDER: readonly (RowId | "general")[] = GROUP_IDS.flatMap((id): (RowId | "general")[] =>
	id === "general" ? ["general"] : [...GROUPS[id].rows],
);

/** The row whose section holds the first error, in the order the rows appear. */
export function firstErrorRow(errorKeys: readonly string[]): RowId | "general" | undefined {
	return SECTION_ORDER.find((id) =>
		id === "general"
			? errorKeys.includes("name")
			: errorKeys.some((key) => ROWS[id].errors.some((prefix) => key === prefix || key.startsWith(`${prefix}.`))),
	);
}

/** The rows search shows for a query, and the groups without rows it matches. Every word must match somewhere. */
export function searchHits(
	query: string,
	summaries: Record<RowId, string>,
): { rows: ReadonlySet<RowId>; groups: ReadonlySet<GroupId> } {
	const words = query.toLowerCase().split(/\s+/).filter(Boolean);
	const matches = (text: string) => words.every((word) => text.toLowerCase().includes(word));
	const rows = new Set<RowId>();
	const groups = new Set<GroupId>();
	for (const id of GROUP_IDS) {
		const group = GROUPS[id];
		if (group.keywords !== undefined && matches(`${group.label} ${group.keywords}`)) groups.add(id);
		for (const row of group.rows) if (matches(`${ROWS[row].label} ${summaries[row]} ${group.label}`)) rows.add(row);
	}
	return { rows, groups };
}

export interface GroupChanges {
	/** Whether the row, or each plain field, holds a change. */
	rows: ReadonlySet<RowId>;
	/** The plain fields that changed, by name. */
	plain: readonly string[];
}

export function groupChanges(id: GroupId, changed: ReadonlySet<keyof SettingsDraft>): GroupChanges {
	const group = GROUPS[id];
	return {
		rows: new Set(group.rows.filter((row) => ROWS[row].fields.some((key) => changed.has(key)))),
		plain: Object.entries(group.plain ?? {})
			.filter(([key]) => changed.has(key as keyof SettingsDraft))
			.map(([, name]) => name),
	};
}

/** The groups with changes named as "Compute: Scaling, Size; General: Name", and how many rows and fields changed. */
export function changeSummary(changed: ReadonlySet<keyof SettingsDraft>): { text: string; count: number } {
	const parts: string[] = [];
	let count = 0;
	for (const id of GROUP_IDS) {
		const { rows, plain } = groupChanges(id, changed);
		const names = [...GROUPS[id].rows.filter((row) => rows.has(row)).map((row) => ROWS[row].label), ...plain];
		count += names.length;
		if (names.length > 0) parts.push(`${GROUPS[id].label}: ${names.join(", ")}`);
	}
	return { text: parts.join("; "), count };
}
