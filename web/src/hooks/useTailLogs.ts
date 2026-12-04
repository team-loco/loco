import { ObservabilityAdminService } from "@gen/loco/admin/v1/observability_pb";
import { useState, useEffect, useEffectEvent } from "react";
import { createClient } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { ObservabilityService, type LogEntry } from "@gen/loco/observability/v1/observability_pb";
import { msToTimestamp } from "@/lib/time";

import { scopeReady } from "./observability-scope";

const MAX_TAIL_ENTRIES = 500;

interface UseTailLogsOptions {
	workspaceId: string;
	installation?: boolean;
	environmentId: string;
	allEnvironments?: boolean;
	resourceIds: string[];
	/** A log query; the API parses it. */
	query: string;
	sinceMs?: number | undefined;
	enabled?: boolean;
}

interface TailState {
	key: string;
	entries: LogEntry[];
	isConnected: boolean;
	error: Error | null;
}

const NO_TAIL: Omit<TailState, "key"> = { entries: [], isConnected: false, error: null };

export function tailLogsRequest({
	workspaceId,
	installation = false,
	environmentId,
	allEnvironments = false,
	resourceIds,
	query,
	sinceMs,
}: UseTailLogsOptions) {
	return {
		...(installation ? {} : { workspaceId, environmentId: allEnvironments ? "" : environmentId, resourceIds }),
		query,
		startTime: sinceMs === undefined ? undefined : msToTimestamp(sinceMs),
	};
}

export function useTailLogs(options: UseTailLogsOptions) {
	const { workspaceId, installation, environmentId, allEnvironments = false, sinceMs, enabled = true } = options;
	const transport = useTransport();
	const service = installation ? ObservabilityAdminService : ObservabilityService;
	const request = tailLogsRequest(options);
	const streamKey = JSON.stringify([
		enabled,
		createConnectQueryKey({ schema: service, transport, cardinality: "finite" }),
		{ ...request, since: sinceMs ?? null },
	]);
	const [tail, setTail] = useState<TailState>({ key: streamKey, ...NO_TAIL });
	if (tail.key !== streamKey) {
		setTail({ key: streamKey, ...NO_TAIL });
	}
	const openStream = useEffectEvent((signal: AbortSignal) => {
		const consume = async () => {
			if (!enabled || !scopeReady({ workspaceId, environmentId, installation }, allEnvironments)) return;
			try {
				const client = createClient(service, transport);
				for await (const message of client.tailLogs(request, { signal })) {
					if (signal.aborted) return;
					setTail((previous) => {
						const same = previous.key === streamKey;
						const entries = same ? previous.entries : [];
						return {
							key: streamKey,
							entries:
								message.event.case === "entry" ? [message.event.value, ...entries].slice(0, MAX_TAIL_ENTRIES) : entries,
							isConnected: true,
							error: null,
						};
					});
				}
				if (!signal.aborted) setTail((previous) => ({ ...previous, isConnected: false }));
			} catch (error) {
				if (signal.aborted) return;
				setTail((previous) => ({
					key: streamKey,
					entries: previous.key === streamKey ? previous.entries : [],
					isConnected: false,
					error: error instanceof Error ? error : new Error(String(error)),
				}));
			}
		};
		void consume();
	});

	useEffect(() => {
		const abort = new AbortController();
		openStream(abort.signal);
		return () => {
			abort.abort();
		};
	}, [streamKey]);

	return tail.key === streamKey ? tail : NO_TAIL;
}
