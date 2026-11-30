import { createConnectQueryKey, useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import {
	cancelCronRun,
	getCronRun,
	getResource,
	listCronMissedTicks,
	listCronRuns,
	setCronPaused,
	triggerCronRun,
} from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { toastConnectError } from "@/lib/error-handler";
import { toast } from "@/lib/toast";

/** Run now, Pause or Resume, and Cancel for one cron job in one environment. */
export function useCronActions(resourceId: string, environmentId: string, name: string) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const trigger = useMutation(triggerCronRun);
	const pause = useMutation(setCronPaused);
	const cancel = useMutation(cancelCronRun);

	const refreshAll = async () => {
		const keys = [
			createConnectQueryKey({ schema: getResource, cardinality: undefined, transport }),
			createConnectQueryKey({ schema: listCronRuns, cardinality: undefined, transport }),
			createConnectQueryKey({ schema: listCronMissedTicks, cardinality: undefined, transport }),
			createConnectQueryKey({ schema: getCronRun, cardinality: undefined, transport }),
		];
		await Promise.all(
			keys.map(async (queryKey) => {
				await queryClient.invalidateQueries({ queryKey });
			}),
		);
	};

	return {
		pending: trigger.isPending || pause.isPending || cancel.isPending,
		runNow: async (region?: string) => {
			try {
				const { runs } = await trigger.mutateAsync({
					resourceId,
					environmentId,
					...(region === undefined ? {} : { region }),
				});
				toast.success(runs.length > 1 ? `Queued ${runs.length.toString()} runs of ${name}` : `Queued a run of ${name}`);
				await refreshAll();
			} catch (err) {
				toastConnectError(err, "Couldn't queue a run");
			}
		},
		setPaused: async (paused: boolean) => {
			try {
				await pause.mutateAsync({ resourceId, environmentId, paused });
				toast.success(paused ? `Paused ${name}` : `Resumed ${name}`);
				await refreshAll();
			} catch (err) {
				toastConnectError(err, paused ? "Couldn't pause the cron job" : "Couldn't resume the cron job");
			}
		},
		cancelRun: async (runId: string) => {
			try {
				await cancel.mutateAsync({ runId });
				toast.success("Asked the cluster to stop the run");
				await refreshAll();
			} catch (err) {
				toastConnectError(err, "Couldn't cancel the run");
			}
		},
	};
}
