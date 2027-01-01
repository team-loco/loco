import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { ConfirmDeleteDialog } from "@/components/design/ConfirmDeleteDialog";
import { InlineCode } from "@/components/design/InlineCode";
import { useVolumeBackups } from "@/hooks/useVolumeBackups";
import { useVolumeRetention } from "@/hooks/useVolumeRetention";
import { mayHaveBackups } from "@/lib/volume";

/** Which delete the dialog confirms: one that can be restored, or one that can't. */
export type VolumeDeletion = "retained" | "now";

function deletionText(deletion: VolumeDeletion, env: string, kept: string, backups: boolean): string {
	if (deletion === "now") {
		const lost = backups ? "the volume, its files and its backups" : "the volume and its files";
		return `Deletes ${lost} in ${env} right away. This can't be undone.`;
	}
	const text = `Deletes the volume and its files in ${env}. Loco keeps them for ${kept}, and you can restore the volume until then.`;
	return backups ? `${text} Then its backups are deleted too.` : text;
}

/** Asks for the volume's name before deleting it. */
export function DeleteVolumeDialog({
	open,
	onOpenChange,
	resource,
	environmentId,
	environmentName,
	deletion,
	pending,
	onConfirm,
}: {
	open: boolean;
	onOpenChange: (open: boolean) => void;
	resource: Resource;
	environmentId: string;
	environmentName: string;
	deletion: VolumeDeletion;
	pending: boolean;
	onConfirm: () => void;
}) {
	const retention = useVolumeRetention();
	const kept = retention ?? "a limited time";
	const hasBackups = mayHaveBackups(useVolumeBackups(resource.id, environmentId, open).data);
	return (
		<ConfirmDeleteDialog
			open={open}
			onOpenChange={onOpenChange}
			title={
				<>
					Delete <InlineCode>{resource.name}</InlineCode>
					{deletion === "now" ? " now" : ""}?
				</>
			}
			text={deletionText(deletion, environmentName, kept, hasBackups)}
			target={resource.name}
			confirmLabel={deletion === "now" ? "Delete now" : "Delete volume"}
			pending={pending}
			onConfirm={onConfirm}
		>
			{resource.partial !== undefined && (
				<p className="rounded-md border border-warn/30 bg-warn-bg px-3 py-2 text-sm text-warn-fg">
					Deleting here causes drift with <InlineCode>loco.yaml</InlineCode>. Applying the file again can recreate this
					volume. Remove it from the file to keep it deleted.
				</p>
			)}
		</ConfirmDeleteDialog>
	);
}
