import { RegionAvailability, type RegionInfo } from "@gen/loco/resource/v1/resource_pb";
import type { SourceProgress } from "@/lib/github-source";
import type { NewResourceForm } from "@/lib/new-resource";
import type { RuleDraft } from "@/lib/bucket-expiry";
import { imageName } from "@/lib/image";
import { slug } from "@/lib/slug";

export type DraftEdits = Partial<Omit<NewResourceForm, "image" | "name" | "slug">>;

export interface BucketEdits {
	description?: string;
	region?: string;
	rules?: RuleDraft[];
}

interface DraftBase {
	id: string;
	name: string;
	slug: string;
	createdMs: number;
}

export interface ServiceDraft extends DraftBase {
	type: "service";
	image: string;
	edits: DraftEdits;
	/** The steps of a deploy from a repository that already ran, so a reload can carry on after them. */
	progress?: SourceProgress;
}

export interface BucketDraft extends DraftBase {
	type: "bucket";
	edits: BucketEdits;
}

export type Draft = ServiceDraft | BucketDraft;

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
		(d["type"] === "bucket" || (d["type"] === "service" && typeof d["image"] === "string")) &&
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

function mapDraft(drafts: readonly Draft[], id: string, change: (draft: Draft) => Draft): Draft[] {
	return drafts.map((d) => (d.id === id ? change(d) : d));
}

export function editDraft(drafts: readonly Draft[], id: string, edits: DraftEdits): Draft[] {
	return mapDraft(drafts, id, (d) => (d.type === "service" ? { ...d, edits: { ...d.edits, ...edits } } : d));
}

export function editBucketDraft(drafts: readonly Draft[], id: string, edits: BucketEdits): Draft[] {
	return mapDraft(drafts, id, (d) => (d.type === "bucket" ? { ...d, edits: { ...d.edits, ...edits } } : d));
}

export function setDraftDescription(drafts: readonly Draft[], id: string, description: string): Draft[] {
	return mapDraft(drafts, id, (d) => ({ ...d, edits: { ...d.edits, description } }));
}

export function setDraftImage(drafts: readonly Draft[], id: string, image: string): Draft[] {
	return mapDraft(drafts, id, (d) => (d.type === "service" ? { ...d, image } : d));
}

export function setDraftName(drafts: readonly Draft[], id: string, name: string): Draft[] {
	return mapDraft(drafts, id, (d) => ({ ...d, name, slug: slug(name) }));
}

export function setDraftProgress(drafts: readonly Draft[], id: string, progress: SourceProgress): Draft[] {
	return mapDraft(drafts, id, (d) => (d.type === "service" ? { ...d, progress } : d));
}

/** The progress a service draft has in a stored drafts value, read when an attempt starts. */
export function storedProgress(raw: string | null, id: string): SourceProgress | undefined {
	if (raw === null) return undefined;
	try {
		const found = parseDrafts(JSON.parse(raw)).find((d) => d.id === id);
		return found?.type === "service" ? found.progress : undefined;
	} catch {
		return undefined;
	}
}

export function removeDraft(drafts: readonly Draft[], id: string): Draft[] {
	return drafts.filter((d) => d.id !== id);
}

/** The regions a draft goes to; `regions` are the ones its environment's clusters serve. */
export function draftRegions(draft: Draft, defaultRegion: string, regions: readonly RegionInfo[]): string[] {
	if (draft.type === "bucket") {
		const region = bucketRegion(draft, defaultRegion);
		return region === "" ? [] : [region];
	}
	return draft.edits.regions ?? draft.progress?.regions ?? defaultRegions(serviceRegion(defaultRegion, regions));
}

/** The region a new service starts in: the default when the environment has it, else the only one with room, if any. */
function serviceRegion(defaultRegion: string, regions: readonly RegionInfo[]): string {
	if (regions.some((info) => info.region === defaultRegion)) return defaultRegion;
	const [only, ...others] = regions.filter((info) => info.availability === RegionAvailability.AVAILABLE);
	return only === undefined || others.length > 0 ? defaultRegion : only.region;
}

/** The one region a bucket draft is stored in; empty when none is chosen and the platform has no default. */
export function bucketRegion(draft: BucketDraft, defaultRegion: string): string {
	return draft.edits.region ?? defaultRegion;
}

/** The regions a new resource starts in: the platform's default region, if it has one. */
export function defaultRegions(defaultRegion: string): string[] {
	return defaultRegion === "" ? [] : [defaultRegion];
}

/**
 * The port a service draft deploys with. The port its image or Dockerfile exposes is the default until the
 * port is edited, and an emptied port stays empty: the service is a worker. Undefined when nothing has decided it.
 */
export function draftPort(draft: ServiceDraft): string | undefined {
	if (draft.edits.port !== undefined) return draft.edits.port;
	return draft.progress?.resourceId === undefined ? undefined : (draft.progress.port ?? "");
}

export function draftIsPublic(draft: ServiceDraft): boolean {
	return draft.edits.isPublic ?? true;
}

export interface ServiceSizing {
	cpu: string;
	memory: string;
	minReplicas: number;
	cpuTarget: number;
}

export function serviceSizing(draft: ServiceDraft, defaults: ServiceSizing) {
	const replicas = draft.edits.replicas ?? defaults.minReplicas;
	return {
		cpu: draft.edits.cpu ?? defaults.cpu,
		memory: draft.edits.memory ?? defaults.memory,
		replicas,
		maxReplicas: draft.edits.maxReplicas ?? replicas,
		cpuTarget: draft.edits.cpuTarget ?? defaults.cpuTarget,
	};
}

/** A draft's sizing; a bucket has none. */
export function draftSizing(draft: Draft, defaults: ServiceSizing) {
	return draft.type === "service" ? serviceSizing(draft, defaults) : undefined;
}

/** What a draft deploys, for lists: a bucket, its repository, or its image's name. */
export function draftSource(draft: Draft): string {
	if (draft.type === "bucket") return "";
	return draft.edits.source === undefined ? imageName(draft.image) : draft.edits.source.repository;
}

/** The words a list search matches a draft on besides its name and regions. */
export function draftSearchFields(draft: Draft): string[] {
	return draft.type === "bucket" ? ["bucket"] : [draft.image, draft.edits.source?.repository ?? ""];
}
