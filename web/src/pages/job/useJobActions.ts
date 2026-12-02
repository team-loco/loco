import { createConnectQueryKey, useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import {
	cancelJobRun,
	getJobRun,
	getResource,
	listJobRuns,
	queryJobActivity,
	setJobPaused,
	triggerJobRun,
} from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { toastConnectError } from "@/lib/error-handler";
import { toast } from "@/lib/toast";

/** Run now, Pause or Resume, and Cancel for one job in one environment. */
export function useJobActions(resourceId: string, environmentId: string, name: string) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const trigger = useMutation(triggerJobRun);
	const pause = useMutation(setJobPaused);
	const cancel = useMutation(cancelJobRun);

	const refreshAll = async () => {
		const keys = [
			createConnectQueryKey({ schema: getResource, cardinality: undefined, transport }),
			createConnectQueryKey({ schema: listJobRuns, cardinality: undefined, transport }),
			createConnectQueryKey({ schema: getJobRun, cardinality: undefined, transport }),
			createConnectQueryKey({ schema: queryJobActivity, cardinality: undefined, transport }),
		];
		await Promise.all(
			keys.map(async (queryKey) => {
				await queryClient.invalidateQueries({ queryKey });
			}),
		);
	};

	return {
		pending: trigger.isPending || pause.isPending || cancel.isPending,
		/** Starts a run in each region, or one run in every region the job runs in when `regions` is undefined; says which regions queued a run and which failed. */
		runNow: async (regions?: readonly string[]) => {
			const targets = regions ?? [undefined];
			const results = await Promise.allSettled(
				targets.map(
					async (region) =>
						await trigger.mutateAsync({ resourceId, environmentId, ...(region === undefined ? {} : { region }) }),
				),
			);
			const queued = results.flatMap((r) => (r.status === "fulfilled" ? r.value.runs : []));
			const failed = results.flatMap((r, i) =>
				r.status === "rejected" ? [{ region: targets[i], reason: r.reason as unknown }] : [],
			);
			if (queued.length > 0)
				toast.success(
					queued.length > 1
						? `Queued ${queued.length.toString()} runs of ${name} in ${queued.map((run) => run.region).join(", ")}`
						: `Queued a run of ${name}`,
				);
			for (const { region, reason } of failed) {
				toastConnectError(reason, region === undefined ? "Couldn't queue a run" : `Couldn't queue a run in ${region}`);
			}
			await refreshAll();
		},
		setPaused: async (paused: boolean) => {
			try {
				await pause.mutateAsync({ resourceId, environmentId, paused });
				toast.success(paused ? `Paused ${name}` : `Resumed ${name}`);
				await refreshAll();
			} catch (err) {
				toastConnectError(err, paused ? "Couldn't pause the job" : "Couldn't resume the job");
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
