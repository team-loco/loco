import { createConnectQueryKey, useMutation } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { listResourceOutputs, rotateBucketKeys } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { useId, useState } from "react";

import { Checkbox } from "@/components/design/Checkbox";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { toastConnectError } from "@/lib/error-handler";
import { formatDateTime } from "@/lib/time";
import { toast } from "@/lib/toast";
import { useTimePreferences } from "@/lib/useTimePreferences";

const revokeEffect =
	"The keys in use now stop working immediately. Services and jobs using this bucket fail until they redeploy with the new keys.";

/**
 * Confirms, then makes the bucket a new pair of keys. The replaced keys keep working for 24 hours unless the
 * old keys are revoked now. A bucket keeps one replaced pair, so while the pair the last rotation replaced still
 * works, a rotation must revoke the old keys.
 */
export function RotateKeysDialog({
	resource,
	environmentId,
	previousKeysExpireAtMs,
	keysCheck,
	open,
	onClose,
}: {
	resource: Resource;
	environmentId: string;
	/** When the pair the last rotation replaced stops working; undefined once it has. */
	previousKeysExpireAtMs: number | undefined;
	/** Whether the server's answer behind previousKeysExpireAtMs is in, still coming, or failed. */
	keysCheck: "done" | "checking" | "failed";
	open: boolean;
	onClose: () => void;
}) {
	const pref = useTimePreferences();
	const queryClient = useQueryClient();
	const rotate = useMutation(rotateBucketKeys);
	const revokeId = useId();
	const [revoke, setRevoke] = useState(false);
	const inGrace = keysCheck === "done" && previousKeysExpireAtMs !== undefined;
	// Without the server's answer the old keys may still work, so only a revoking rotation can go ahead.
	const mustRevoke = inGrace || keysCheck === "failed";
	const close = () => {
		setRevoke(false);
		onClose();
	};
	const confirm = async () => {
		try {
			await rotate.mutateAsync({ resourceId: resource.id, environmentId, revokePrevious: revoke });
			await queryClient.invalidateQueries({
				queryKey: createConnectQueryKey({ schema: listResourceOutputs, cardinality: undefined }),
			});
			toast.success(
				revoke
					? "Rotated keys. The old keys stopped working; services and jobs using this bucket fail until they redeploy with the new keys."
					: "Rotated keys. Redeploy the resources that use the bucket to pick them up.",
			);
			close();
		} catch (err) {
			toastConnectError(err, "Failed to rotate keys");
		}
	};
	return (
		<ConfirmDialog
			open={open}
			title={
				<>
					Rotate the keys of <InlineCode>{resource.name}</InlineCode>?
				</>
			}
			description={
				revoke
					? `Resources that use the bucket get the new keys on their next deploy. ${revokeEffect}`
					: "Resources that use the bucket get the new keys on their next deploy. The keys this replaces stop working after 24 hours, so anything still using them breaks then."
			}
			confirmLabel="Rotate keys"
			pendingLabel="Rotating…"
			pending={rotate.isPending}
			confirmDisabled={keysCheck === "checking" || (mustRevoke && !revoke)}
			onConfirm={() => void confirm()}
			onClose={close}
		>
			{keysCheck === "checking" && <Notice>Checking whether the keys the last rotation replaced still work…</Notice>}
			{keysCheck === "failed" && (
				<Notice tone="warn">
					Loco couldn&apos;t check whether the keys the last rotation replaced still work, so rotating now means
					revoking the old keys. {revokeEffect}
				</Notice>
			)}
			{inGrace && (
				<Notice tone="warn">
					The keys the last rotation replaced still work until{" "}
					{formatDateTime(previousKeysExpireAtMs, false, false, pref)}. A bucket keeps one replaced pair, so rotating
					before then means revoking the old keys. {revokeEffect}
				</Notice>
			)}
			<label htmlFor={revokeId} className="flex items-center gap-2 text-[13.5px] text-foreground">
				<Checkbox
					id={revokeId}
					checked={revoke}
					onCheckedChange={(on) => {
						setRevoke(on);
					}}
				/>
				Revoke the old keys now
			</label>
		</ConfirmDialog>
	);
}
