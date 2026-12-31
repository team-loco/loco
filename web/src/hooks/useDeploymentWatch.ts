import { create } from "@bufbuild/protobuf";
import { createClient } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { getDeployment, listDeployments } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import {
	DeploymentService,
	GetDeploymentResponseSchema,
	type Activity,
	type Deployment,
} from "@gen/loco/deployment/v1/deployment_pb";
import { getResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { getErrorMessage } from "@/lib/error-handler";
import {
	deploymentEnded,
	markWatched,
	mergeActivity,
	statusKey,
	subscribeWatched,
	watchedDeployments,
} from "./deployment-watch";

export interface DeploymentWatch {
	deployment: Deployment | undefined;
	activity: Activity[];
	error: string | undefined;
}

const IDLE: DeploymentWatch = { deployment: undefined, activity: [], error: undefined };
const ID_SEPARATOR = ",";

/** The deployments a stream is delivering now, which need no poll. */
export function useWatchedDeployments(): ReadonlySet<string> {
	return useSyncExternalStore(subscribeWatched, watchedDeployments);
}

export function useDeploymentWatch(deploymentIds: readonly string[]): (id: string | undefined) => DeploymentWatch {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const cursorsRef = useRef(new Map<string, bigint>());
	const [states, setStates] = useState<Record<string, DeploymentWatch>>({});
	const key = deploymentIds.join(ID_SEPARATOR);
	useEffect(() => {
		if (key === "") return;
		const controller = new AbortController();
		const isAborted = () => controller.signal.aborted;
		const client = createClient(DeploymentService, transport);
		const open = new Map<string, () => void>();
		const closed = (deploymentId: string) => {
			open.get(deploymentId)?.();
			open.delete(deploymentId);
		};
		const watch = async (deploymentId: string) => {
			let backoff = 1000;
			let status: string | undefined;
			while (!isAborted()) {
				try {
					let terminal = false;
					for await (const ev of client.watchDeployment(
						{ deploymentId, afterSeq: cursorsRef.current.get(deploymentId) ?? 0n },
						{ signal: controller.signal },
					)) {
						if (isAborted()) return;
						const deployment = ev.deployment;
						if (deployment === undefined) throw new Error("Deployment watch returned no deployment");
						if (!open.has(deploymentId)) open.set(deploymentId, markWatched(deploymentId));
						const last = ev.activity.at(-1)?.seq;
						if (last !== undefined) cursorsRef.current.set(deploymentId, last);
						terminal = deploymentEnded(deployment);
						setStates((prev) => ({
							...prev,
							[deploymentId]: {
								deployment,
								activity: mergeActivity(prev[deploymentId]?.activity ?? [], ev.activity),
								error: undefined,
							},
						}));
						queryClient.setQueryData(
							createConnectQueryKey({
								schema: getDeployment,
								input: { deploymentId },
								transport,
								cardinality: "finite",
							}),
							(cached) => (cached === undefined ? undefined : create(GetDeploymentResponseSchema, { deployment })),
						);
						const previousStatus = status;
						status = statusKey(deployment);
						backoff = 1000;
						if (previousStatus === undefined || previousStatus === status) continue;
						for (const queryKey of [
							createConnectQueryKey({
								schema: getResource,
								input: { key: { case: "resourceId", value: deployment.resourceId } },
								transport,
								cardinality: "finite",
							}),
							createConnectQueryKey({
								schema: listDeployments,
								input: { resourceId: deployment.resourceId },
								transport,
								cardinality: undefined,
							}),
						]) {
							void queryClient.invalidateQueries({ queryKey }, { cancelRefetch: false });
						}
					}
					closed(deploymentId);
					if (terminal) return;
					throw new Error("Deployment stream disconnected");
				} catch (error) {
					closed(deploymentId);
					if (isAborted()) return;
					setStates((prev) => ({
						...prev,
						[deploymentId]: {
							...(prev[deploymentId] ?? IDLE),
							error: getErrorMessage(error, "Deployment stream disconnected"),
						},
					}));
				}
				await reconnectDelay(controller.signal, backoff);
				backoff = Math.min(backoff * 2, 30000);
			}
		};
		for (const id of key.split(ID_SEPARATOR)) void watch(id);
		return () => {
			controller.abort();
			for (const deploymentId of open.keys()) closed(deploymentId);
		};
	}, [key, transport, queryClient]);
	return (id) => (id === undefined ? IDLE : (states[id] ?? IDLE));
}

async function reconnectDelay(signal: AbortSignal, delay: number): Promise<void> {
	await new Promise<void>((resolve) => {
		const done = () => {
			clearTimeout(timer);
			signal.removeEventListener("abort", done);
			resolve();
		};
		const timer = setTimeout(done, delay);
		signal.addEventListener("abort", done, { once: true });
	});
}
