import { useMutation } from "@connectrpc/connect-query";
import { updateResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { useState } from "react";

import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogClose, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { useFieldEdits } from "@/hooks/useFieldEdits";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { getErrorMessage } from "@/lib/error-handler";
import { derivedSlugError, nameError } from "@/lib/slug";
import { toast } from "@/lib/toast";

const MAX_NAME_LENGTH = 63;

/** Changes a volume's name and the description under it. */
export function RenameVolumeDialog({
	resource,
	onSaved,
	onClose,
}: {
	resource: Resource;
	onSaved: () => Promise<void>;
	onClose: () => void;
}) {
	const saved = { name: resource.name, description: resource.description ?? "" };
	// A field nobody typed in follows what is saved, and one someone else changed meanwhile is not overwritten.
	const { form, edits, patch, changed, yieldConflicts } = useFieldEdits(saved, {
		name: "name",
		description: "description",
	});
	const { name, description } = form;
	const [error, setError] = useState<string | null>(null);
	const update = useMutation(updateResource);
	const taken = useTakenKeys(resource.workspaceId, [name.trim()], [], resource.id);

	const nameEdited = edits.name !== undefined && name.trim() !== saved.name;
	const descriptionEdited = edits.description !== undefined && description.trim() !== saved.description;
	const nameProblem = nameEdited
		? (nameError(name.trim(), taken.names) ?? derivedSlugError(name.trim(), taken.slugs) ?? taken.problem)
		: null;
	const checked = !nameEdited || (taken.ready && nameProblem === null);
	const edited = nameEdited || descriptionEdited;
	const ready = edited && checked && !update.isPending;

	const submit = async () => {
		setError(null);
		if (yieldConflicts()) return;
		try {
			await update.mutateAsync({
				resourceId: resource.id,
				...(nameEdited ? { name: name.trim() } : {}),
				...(descriptionEdited ? { description: description.trim() } : {}),
			});
			await onSaved();
			toast.success("Saved");
			onClose();
		} catch (err) {
			setError(getErrorMessage(err, "Couldn't save the volume"));
		}
	};

	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (!open && !update.isPending) onClose();
			}}
		>
			<DialogContent title="Edit name and description">
				<form
					noValidate
					className="contents"
					onSubmit={(e) => {
						e.preventDefault();
						if (ready) void submit();
					}}
				>
					<DialogBody>
						<Field label="Name" error={nameProblem}>
							<Input
								autoFocus
								value={name}
								maxLength={MAX_NAME_LENGTH}
								autoComplete="off"
								aria-invalid={nameProblem !== null}
								onChange={(e) => {
									setError(null);
									patch({ name: e.target.value });
								}}
							/>
						</Field>
						<Field label="Description" hint="Shown under the name in lists.">
							<Input
								value={description}
								placeholder="No description"
								onChange={(e) => {
									setError(null);
									patch({ description: e.target.value });
								}}
							/>
						</Field>
						{changed.length > 0 && (
							<Notice tone="warn">
								{`Someone else changed the ${changed.join(" and ")} while you were editing. Check it and save again.`}
							</Notice>
						)}
						{error !== null && <Notice tone="bad">{error}</Notice>}
					</DialogBody>
					<DialogFooter>
						<DialogClose render={<Button type="button" variant="outline" disabled={update.isPending} />}>
							Cancel
						</DialogClose>
						<Button type="submit" disabled={!ready}>
							{update.isPending ? "Saving…" : "Save"}
						</Button>
					</DialogFooter>
				</form>
			</DialogContent>
		</Dialog>
	);
}
