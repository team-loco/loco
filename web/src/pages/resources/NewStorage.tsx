import { useRef, useState } from "react";
import type { DatabaseEngine } from "@gen/loco/database/v1/database_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogClose, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { EmptyState } from "@/components/design/EmptyState";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { useDrafts } from "@/hooks/useDrafts";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { blockedNotice } from "@/lib/new-resource";
import type { StorageDraft } from "@/lib/drafts";
import { toast } from "@/lib/toast";
import { derivedSlugError, nameError, slug as slugOf } from "@/lib/slug";
import { TypeChip } from "./TypeChip";

const MAX_NAME_LENGTH = 63;

const KINDS = {
	bucket: { title: "New bucket", placeholder: "uploads" },
	volume: { title: "New volume", placeholder: "pgdata" },
	database: { title: "New database", placeholder: "orders-db" },
	cache: { title: "New cache", placeholder: "sessions" },
};

/** Names a new bucket, volume or database and saves its draft. */
export function NewStorage({
	type,
	cache = false,
	engine,
	orgId,
	workspaceId,
	env,
	loading,
	onClose,
	onCreated,
}: {
	type: StorageDraft["type"];
	/** Names the database as a cache. */
	cache?: boolean;
	/** The engine a database draft starts with. */
	engine?: DatabaseEngine | undefined;
	orgId: string;
	workspaceId: string;
	env: Environment | undefined;
	loading: boolean;
	onClose: () => void;
	onCreated: (draftId: string) => void;
}) {
	const kind = KINDS[cache ? "cache" : type];
	const store = useDrafts(orgId, workspaceId, env?.id);
	const scopes = useMyScopes();
	const [name, setName] = useState("");
	const taken = useTakenKeys(workspaceId, [name], store.drafts);
	const continuedRef = useRef(false);
	const waiting = scopes.isLoading || loading;
	const problem = nameError(name, taken.names) ?? derivedSlugError(name, taken.slugs);
	const shownProblem = name === "" ? null : problem;
	const ready = !waiting && problem === null;
	const canWrite = scopes.holds(orgId, workspaceId, Scope.WRITE);
	const notice = waiting ? null : blockedNotice(canWrite, env !== undefined);
	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			<DialogContent
				title={
					<span className="flex items-center gap-2.5">
						<TypeChip type={type} />
						{kind.title}
					</span>
				}
				titleClassName="text-[20px] font-normal tracking-[-0.02em]"
				size="form"
				top
				finalFocus={() => !continuedRef.current}
			>
				{notice !== null ? (
					<>
						<DialogBody>
							<EmptyState title={notice.title}>{notice.body}</EmptyState>
						</DialogBody>
						<DialogFooter>
							<DialogClose render={<Button type="button" variant="outline" />}>Close</DialogClose>
						</DialogFooter>
					</>
				) : (
					<form
						noValidate
						className="contents"
						onSubmit={(e) => {
							e.preventDefault();
							if (!ready) return;
							const id = crypto.randomUUID();
							const base = { id, name: name.trim(), slug: slugOf(name), createdMs: Date.now() };
							const draft: StorageDraft =
								type === "database"
									? { ...base, type, edits: engine === undefined ? {} : { engine } }
									: { ...base, type, edits: {} };
							if (store.create(draft)) {
								continuedRef.current = true;
								onCreated(id);
							} else toast.error("Couldn't save the draft in this browser");
						}}
					>
						<DialogBody>
							<Field label="Name" error={shownProblem}>
								<Input
									autoFocus
									value={name}
									className="h-9"
									placeholder={kind.placeholder}
									maxLength={MAX_NAME_LENGTH}
									autoComplete="off"
									aria-invalid={shownProblem !== null}
									onChange={(e) => {
										setName(e.target.value);
									}}
								/>
							</Field>
						</DialogBody>
						<DialogFooter>
							<DialogClose render={<Button type="button" variant="outline" />}>Cancel</DialogClose>
							<Button type="submit" disabled={!ready}>
								Continue
							</Button>
						</DialogFooter>
					</form>
				)}
			</DialogContent>
		</Dialog>
	);
}
