import type { SourceProgress } from "@/lib/github-source";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { useMyScopes } from "@/hooks/useMyScopes";
import {
	addDraft,
	draftsKey,
	editBucketDraft,
	editDatabaseDraft,
	editVolumeDraft,
	editDraft,
	editJobDraft,
	parseDrafts,
	removeDraft,
	setDraftDescription,
	setDraftImage,
	setDraftName,
	setDraftProgress,
	setDraftRetained,
	storedProgress,
	type Draft,
	type BucketEdits,
	type DatabaseEdits,
	type VolumeEdits,
	type DraftEdits,
	type JobEdits,
	type RetainedJob,
} from "@/lib/drafts";
// eslint-disable-next-line no-restricted-imports -- read when a deploy starts, in an event handler
import { readStorage } from "@/lib/storage";
import { useStoredJSON } from "@/lib/useStorage";

export function useDrafts(orgId: string, workspaceId: string, environmentId: string | undefined) {
	const scopes = useMyScopes();
	const canWrite = !scopes.isLoading && scopes.holds(orgId, workspaceId, Scope.WRITE);
	const key = canWrite && environmentId !== undefined ? draftsKey(orgId, workspaceId, environmentId) : null;
	const [drafts, update] = useStoredJSON(key, parseDrafts);
	const change = (fn: (drafts: Draft[]) => Draft[]) =>
		update((all) => {
			const next = fn(all);
			return next.length === 0 ? null : next;
		});
	return {
		drafts,
		create: (draft: Draft) => change((all) => addDraft(all, draft)),
		edit: (id: string, edits: DraftEdits) => change((all) => editDraft(all, id, edits)),
		editBucket: (id: string, edits: BucketEdits) => change((all) => editBucketDraft(all, id, edits)),
		editVolume: (id: string, edits: VolumeEdits) => change((all) => editVolumeDraft(all, id, edits)),
		editDatabase: (id: string, edits: DatabaseEdits) => change((all) => editDatabaseDraft(all, id, edits)),
		editJob: (id: string, edits: JobEdits) => change((all) => editJobDraft(all, id, edits)),
		setRetained: (id: string, retained: RetainedJob | undefined) =>
			change((all) => setDraftRetained(all, id, retained)),
		setDescription: (id: string, description: string) => change((all) => setDraftDescription(all, id, description)),
		setImage: (id: string, image: string) => change((all) => setDraftImage(all, id, image)),
		setName: (id: string, name: string) => change((all) => setDraftName(all, id, name)),
		setProgress: (id: string, progress: SourceProgress) => change((all) => setDraftProgress(all, id, progress)),
		/** The progress saved now, which another tab may have moved on since this one loaded the draft. */
		savedProgress: (id: string) => (key === null ? undefined : storedProgress(readStorage(key), id)),
		discard: (id: string) => change((all) => removeDraft(all, id)),
	};
}
