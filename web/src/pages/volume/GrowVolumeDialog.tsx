import { useMutation, useQuery } from "@connectrpc/connect-query";
import { listRegions, updateResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { useState } from "react";

import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogClose, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { Notice } from "@/components/design/Notice";
import { useLargestVolume } from "@/hooks/useLargestVolume";
import { getErrorMessage } from "@/lib/error-handler";
import { isRevisionConflict } from "@/lib/github-source";
import { resourceConfiguration } from "@/lib/resource-regions";
import { toast } from "@/lib/toast";
import { configuredVolume, sizeError, sizeLabel, volumeState } from "@/lib/volume";

import { VolumeSizeInput } from "./VolumeFields";

/** Gives a volume a larger disk; a size the disk has not taken yet can be taken back. */
export function GrowVolumeDialog({
	resource,
	environmentId,
	onSaved,
	onClose,
}: {
	resource: Resource;
	environmentId: string;
	onSaved: () => Promise<void>;
	onClose: () => void;
}) {
	const spec = configuredVolume(resource, environmentId);
	const saved = spec?.sizeGib ?? 0;
	const smallest = Math.min(volumeState(resource, environmentId)?.minSizeGib ?? saved, saved);
	const regions = useQuery(listRegions, { environmentId });
	const region = regions.data?.regions.find((r) => r.region === spec?.region);
	const largest = useLargestVolume(region, saved);
	const update = useMutation(updateResource);
	const [size, setSize] = useState(saved.toString());
	const [error, setError] = useState<string | null>(null);

	const unchanged = size === saved.toString();
	let problem = sizeError(size, smallest);
	const overLargest = largest !== undefined && Number(size) > largest;
	if (problem === null && overLargest) problem = `The most it can be is ${sizeLabel(largest)}.`;
	const ready = !unchanged && problem === null && !update.isPending;

	const submit = async () => {
		setError(null);
		try {
			await update.mutateAsync({
				resourceId: resource.id,
				environmentId,
				revision: resourceConfiguration(resource, environmentId)?.revision ?? 0n,
				volumeSizeGib: Number(size),
			});
			await onSaved();
			toast.success(`Size set to ${sizeLabel(Number(size))}`);
			onClose();
		} catch (err) {
			if (isRevisionConflict(err)) await onSaved();
			setError(getErrorMessage(err, "Couldn't change the size"));
		}
	};

	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (!open && !update.isPending) onClose();
			}}
		>
			<DialogContent title="Grow volume">
				<form
					noValidate
					className="contents"
					onSubmit={(e) => {
						e.preventDefault();
						if (ready) void submit();
					}}
				>
					<DialogBody>
						<VolumeSizeInput
							value={size}
							error={unchanged ? null : problem}
							region={region}
							currentSizeGib={saved}
							onChange={(next) => {
								setError(null);
								setSize(next);
							}}
						/>
						{smallest < saved && (
							<p className="m-0 text-[13px] text-fg3">
								{`The disk hasn't taken this size yet. You can go back to as little as ${sizeLabel(smallest)}.`}
							</p>
						)}
						{error !== null && <Notice tone="bad">{error}</Notice>}
					</DialogBody>
					<DialogFooter>
						<DialogClose render={<Button type="button" variant="outline" disabled={update.isPending} />}>
							Cancel
						</DialogClose>
						<Button type="submit" disabled={!ready}>
							{update.isPending ? "Saving…" : "Grow"}
						</Button>
					</DialogFooter>
				</form>
			</DialogContent>
		</Dialog>
	);
}
