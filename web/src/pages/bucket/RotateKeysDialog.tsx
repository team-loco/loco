import { createConnectQueryKey, useMutation } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { listResourceOutputs, rotateBucketKeys } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { InlineCode } from "@/components/design/InlineCode";
import { toastConnectError } from "@/lib/error-handler";
import { toast } from "@/lib/toast";

/** Confirms, then makes the bucket a new pair of keys. */
export function RotateKeysDialog({
	resource,
	environmentId,
	open,
	onClose,
}: {
	resource: Resource;
	environmentId: string;
	open: boolean;
	onClose: () => void;
}) {
	const queryClient = useQueryClient();
	const rotate = useMutation(rotateBucketKeys);
	const confirm = async () => {
		try {
			await rotate.mutateAsync({ resourceId: resource.id, environmentId });
			await queryClient.invalidateQueries({
				queryKey: createConnectQueryKey({ schema: listResourceOutputs, cardinality: undefined }),
			});
			toast.success("Rotated keys. Redeploy the resources that use the bucket to pick them up.");
			onClose();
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
			description="Resources that use the bucket get the new keys on their next deploy. The old keys stop working after 24 hours, so anything still using them breaks then."
			confirmLabel="Rotate keys"
			pendingLabel="Rotating…"
			pending={rotate.isPending}
			onConfirm={() => void confirm()}
			onClose={onClose}
		/>
	);
}
