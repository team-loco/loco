import type { SourceProgress } from "@/lib/github-source";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { scopeLevel, useMyScopes } from "@/hooks/useMyScopes";
import {
	addDraft,
	draftsKey,
	editBucketDraft,
	editDraft,
	parseDrafts,
	removeDraft,
	setDraftDescription,
	setDraftImage,
	setDraftName,
	setDraftProgress,
	type Draft,
	type BucketEdits,
	type DraftEdits,
} from "@/lib/drafts";
import { useStoredJSON } from "@/lib/storage";

export function useDrafts(orgId: string, workspaceId: string, environmentId: string | undefined) {
	const scopes = useMyScopes();
	const canWrite = !scopes.isLoading && scopes.workspaceLevel(orgId, workspaceId) >= scopeLevel(Scope.WRITE);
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
		setDescription: (id: string, description: string) => change((all) => setDraftDescription(all, id, description)),
		setImage: (id: string, image: string) => change((all) => setDraftImage(all, id, image)),
		setName: (id: string, name: string) => change((all) => setDraftName(all, id, name)),
		setProgress: (id: string, progress: SourceProgress) => change((all) => setDraftProgress(all, id, progress)),
		discard: (id: string) => change((all) => removeDraft(all, id)),
	};
}
