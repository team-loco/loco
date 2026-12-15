import { RegionAvailability, type RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import type { SourceProgress } from "@/lib/github-source";
import type { NewResourceForm } from "@/lib/new-resource";
import { imageName } from "@/lib/image";
import { slug } from "@/lib/slug";

export type DraftEdits = Partial<Omit<NewResourceForm, "image" | "name" | "slug">>;

export interface Draft {
	id: string;
	image: string;
	name: string;
	slug: string;
	createdMs: number;
	edits: DraftEdits;
	/** The steps of a deploy from a repository that already ran, so a reload can carry on after them. */
	progress?: SourceProgress;
}

const KEY_PREFIX = "loco:drafts:v1";

export const DRAFT_NOTE = "Not deployed yet";

export function draftsKey(orgId: string, workspaceId: string, environmentId: string): string {
	return `${KEY_PREFIX}:${orgId}:${workspaceId}:${environmentId}`;
}

function isEntries(value: unknown): boolean {
	return value === undefined || (Array.isArray(value) && value.every((entry) => typeof entry === "string"));
}

function isDraft(value: unknown): value is Draft {
	if (typeof value !== "object" || value === null) return false;
	const d = value as Record<string, unknown>;
	return (
		typeof d["id"] === "string" &&
		typeof d["image"] === "string" &&
		typeof d["name"] === "string" &&
		typeof d["slug"] === "string" &&
		typeof d["createdMs"] === "number" &&
		typeof d["edits"] === "object" &&
		d["edits"] !== null &&
		isEntries((d["edits"] as Record<string, unknown>)["command"]) &&
		isEntries((d["edits"] as Record<string, unknown>)["args"])
	);
}

export function parseDrafts(value: unknown): Draft[] {
	return Array.isArray(value) ? value.filter(isDraft) : [];
}

export function addDraft(drafts: readonly Draft[], draft: Draft): Draft[] {
	return [...drafts, draft];
}

export function editDraft(drafts: readonly Draft[], id: string, edits: DraftEdits): Draft[] {
	return drafts.map((d) => (d.id === id ? { ...d, edits: { ...d.edits, ...edits } } : d));
}

export function setDraftImage(drafts: readonly Draft[], id: string, image: string): Draft[] {
	return drafts.map((d) => (d.id === id ? { ...d, image } : d));
}

export function setDraftName(drafts: readonly Draft[], id: string, name: string): Draft[] {
	return drafts.map((d) => (d.id === id ? { ...d, name, slug: slug(name) } : d));
}

export function setDraftProgress(drafts: readonly Draft[], id: string, progress: SourceProgress): Draft[] {
	return drafts.map((d) => (d.id === id ? { ...d, progress } : d));
}

export function removeDraft(drafts: readonly Draft[], id: string): Draft[] {
	return drafts.filter((d) => d.id !== id);
}

export function draftRegions(draft: Draft, regions: readonly RegionInfo[], defaultRegion: string): string[] {
	return draft.edits.regions ?? draft.progress?.regions ?? defaultRegions(regions, defaultRegion);
}

/** The region a new resource starts in: the default when it has room, else the only available one. */
export function defaultRegions(regions: readonly RegionInfo[], defaultRegion: string): string[] {
	if (regions.some((r) => r.region === defaultRegion && r.availability !== RegionAvailability.FULL)) {
		return [defaultRegion];
	}
	const available = regions.filter((r) => r.availability === RegionAvailability.AVAILABLE);
	return available.length === 1 ? available.map((r) => r.region) : [];
}

export function draftIsPublic(draft: Draft): boolean {
	return draft.edits.isPublic ?? true;
}

export interface ServiceSizing {
	cpu: string;
	memory: string;
	minReplicas: number;
	cpuTarget: number;
}

export function draftSizing(draft: Draft, defaults: ServiceSizing) {
	const replicas = draft.edits.replicas ?? defaults.minReplicas;
	return {
		cpu: draft.edits.cpu ?? defaults.cpu,
		memory: draft.edits.memory ?? defaults.memory,
		replicas,
		maxReplicas: draft.edits.maxReplicas ?? replicas,
		cpuTarget: draft.edits.cpuTarget ?? defaults.cpuTarget,
	};
}

/** What a draft deploys, for lists: its repository, or its image's name. */
export function draftSource(draft: Draft): string {
	return draft.edits.source === undefined ? imageName(draft.image) : draft.edits.source.repository;
}
