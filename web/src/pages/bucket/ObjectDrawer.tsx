import { createConnectQueryKey, useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ChevronDownIcon, ChevronUpIcon, DownloadIcon, Trash2Icon } from "lucide-react";
import { useState } from "react";
import {
	deleteBucketObject,
	getBucketObjectURL,
	listBucketObjects,
} from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { Button } from "@/components/design/Button";
import { DetailFact } from "@/components/design/DetailFact";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { toastConnectError } from "@/lib/error-handler";
import { formatDateTime, formatRelative } from "@/lib/time";
import { toast } from "@/lib/toast";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { ObjectIcon } from "./ObjectIcon";
import { ObjectLink } from "./ObjectLink";
import { type ObjectEntry, baseName, sizeWithBytes } from "./object-path";

/** One object of a bucket: its key, size and time, a signed link, and deleting it. */
export function ObjectDrawer({
	resourceId,
	environmentId,
	canDeleteObjects,
	objectKey,
	entry,
	previous,
	next,
	nowMs,
	onOpen,
	onClose,
}: {
	resourceId: string;
	environmentId: string;
	/** Whether the caller can delete objects, which needs write access; a link needs read. */
	canDeleteObjects: boolean;
	/** The open object's key; null keeps the drawer closed. */
	objectKey: string | null;
	/** The listed object with that key, when it is among the loaded entries. */
	entry: Extract<ObjectEntry, { kind: "object" }> | undefined;
	previous: string | undefined;
	next: string | undefined;
	nowMs: number;
	onOpen: (key: string) => void;
	onClose: () => void;
}) {
	const pref = useTimePreferences();
	const transport = useTransport();
	const queryClient = useQueryClient();
	const link = useMutation(getBucketObjectURL);
	const remove = useMutation(deleteBucketObject);
	const [confirming, setConfirming] = useState(false);
	const key = objectKey ?? "";
	const name = baseName(key);
	const request = { resourceId, environmentId, key };

	const download = async () => {
		// The window opens in the click, before the link is made, so a browser does not block it.
		const target = window.open("about:blank", "_blank");
		try {
			const { url } = await link.mutateAsync(request);
			if (target === null) {
				window.open(url, "_blank", "noopener,noreferrer");
				return;
			}
			target.opener = null;
			target.location.replace(url);
		} catch (error) {
			target?.close();
			toastConnectError(error, "Couldn't create a link to download this object");
		}
	};
	const confirmDelete = async () => {
		try {
			await remove.mutateAsync(request);
		} catch (error) {
			toastConnectError(error, "Couldn't delete this object");
			return;
		}
		toast.success(`Deleted ${name}`);
		setConfirming(false);
		onClose();
		await Promise.all([
			queryClient.invalidateQueries({
				queryKey: createConnectQueryKey({ schema: listBucketObjects, cardinality: undefined, transport }),
			}),
			queryClient.invalidateQueries({
				queryKey: createConnectQueryKey({
					schema: ObservabilityService.method.queryMetrics,
					cardinality: undefined,
					transport,
				}),
			}),
		]);
	};
	return (
		<>
			<Sheet
				open={objectKey !== null}
				onOpenChange={(open) => {
					if (!open) onClose();
				}}
			>
				<SheetContent size="wide">
					<SheetHeader>
						<div className="flex min-w-0 flex-1 items-center gap-2.5">
							<ObjectIcon entry={{ kind: "object", name }} />
							<SheetTitle className="min-w-0 truncate font-mono text-[15px]" title={name}>
								{name}
							</SheetTitle>
						</div>
						<div className="flex shrink-0 items-center gap-0.5">
							<Button
								variant="outline"
								size="sm"
								className="mr-1.5"
								disabled={link.isPending}
								onClick={() => {
									void download();
								}}
							>
								<DownloadIcon />
								Download
							</Button>
							<Button
								variant="ghost"
								size="icon-sm"
								aria-label="Previous object"
								disabled={previous === undefined}
								onClick={() => {
									if (previous !== undefined) onOpen(previous);
								}}
							>
								<ChevronUpIcon />
							</Button>
							<Button
								variant="ghost"
								size="icon-sm"
								aria-label="Next object"
								disabled={next === undefined}
								onClick={() => {
									if (next !== undefined) onOpen(next);
								}}
							>
								<ChevronDownIcon />
							</Button>
						</div>
					</SheetHeader>
					<SheetBody>
						<dl className="m-0 shrink-0 text-[13px]">
							<DetailFact term="Key">
								<span className="font-mono text-[12.5px]">{key}</span>
							</DetailFact>
							{entry !== undefined && <DetailFact term="Size">{sizeWithBytes(entry.sizeBytes)}</DetailFact>}
							{entry?.modifiedMs !== undefined && (
								<DetailFact term="Last modified">
									{formatDateTime(entry.modifiedMs, false, false, pref)},{" "}
									{formatRelative(entry.modifiedMs, nowMs, { past: true })}
								</DetailFact>
							)}
						</dl>
						<ObjectLink key={key} resourceId={resourceId} environmentId={environmentId} objectKey={key} />
						<Button
							variant="destructive-outline"
							size="sm"
							className="self-start"
							disabled={!canDeleteObjects}
							title={canDeleteObjects ? undefined : NEEDS_WRITE}
							onClick={() => {
								setConfirming(true);
							}}
						>
							<Trash2Icon />
							Delete object
						</Button>
					</SheetBody>
				</SheetContent>
			</Sheet>
			<ConfirmDialog
				open={confirming}
				title={`Delete ${name}?`}
				description="Deletes the object from the bucket. This can't be undone."
				confirmLabel="Delete object"
				pendingLabel="Deleting"
				pending={remove.isPending}
				confirmVariant="destructive"
				onConfirm={() => {
					void confirmDelete();
				}}
				onClose={() => {
					setConfirming(false);
				}}
			/>
		</>
	);
}
