import { useState, useEffect, useEffectEvent } from "react";
import { createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import type { LogEntry } from "@gen/loco/observability/v1/observability_pb";
import { followEvents } from "@/lib/follow-events";
import { msToTimestamp } from "@/lib/time";

import { observabilityService, scopedRequest, scopeReady } from "./observability-scope";

const MAX_TAIL_ENTRIES = 500;
const RETRY_MS = 1_000;
const MAX_RETRIES = 3;

export interface TailOptions {
	workspaceId: string;
	installation?: boolean;
	environmentId: string;
	allEnvironments?: boolean;
	resourceIds: string[];
	/** A log query; the API parses it. */
	query: string;
	sinceMs?: number | undefined;
}

interface UseTailLogsOptions extends TailOptions {
	enabled?: boolean;
}

interface TailState {
	key: string;
	/** Newest first. */
	entries: LogEntry[];
	error: Error | null;
}

const NO_TAIL: Omit<TailState, "key"> = { entries: [], error: null };

/** The request that starts a tail at sinceMs, or resumes one after cursor. */
export function tailLogsRequest(options: TailOptions, cursor = "") {
	const { query, sinceMs } = options;
	const startTime = cursor !== "" || sinceMs === undefined ? undefined : msToTimestamp(sinceMs);
	return scopedRequest(options, { query, startTime, cursor });
}

interface FollowTail {
	transport: Transport;
	tail: TailOptions;
	/** Where to resume; empty starts at tail.sinceMs. */
	cursor: string;
	onBatch: (entries: LogEntry[], cursor: string) => void;
	signal: AbortSignal;
}

/**
 * Follows a tail until signal aborts, reconnecting after a closed or failed stream from the last
 * batch's cursor. Resolves with the error that ended it, or null when aborted.
 */
export async function followTail({ transport, tail, cursor, onBatch, signal }: FollowTail): Promise<Error | null> {
	const client = createClient(observabilityService(tail), transport);
	let failure: Error | null = null;
	await followEvents(
		async function* (last, streamSignal) {
			const request = tailLogsRequest(tail, last || cursor);
			for await (const message of client.tailLogs(request, { signal: streamSignal })) {
				yield { events: message.entries, cursor: message.cursor };
			}
		},
		onBatch,
		signal,
		{
			retryMs: RETRY_MS,
			maxRetries: MAX_RETRIES,
			onError: (error) => {
				failure = error instanceof Error ? error : new Error("Log tail failed");
			},
		},
	);
	return signal.aborted ? null : failure;
}

/** The newest MAX_TAIL_ENTRIES lines of a live tail, newest first. */
export function useTailLogs(options: UseTailLogsOptions) {
	const { workspaceId, installation, environmentId, allEnvironments = false, enabled = true } = options;
	const transport = useTransport();
	const service = observabilityService(options);
	const [attempt, setAttempt] = useState(0);
	const streamKey = JSON.stringify(
		[
			enabled,
			attempt,
			createConnectQueryKey({ schema: service, transport, cardinality: "finite" }),
			tailLogsRequest(options),
		],
		(_, value: unknown) => (typeof value === "bigint" ? value.toString() : value),
	);
	const [tail, setTail] = useState<TailState>({ key: streamKey, ...NO_TAIL });
	if (tail.key !== streamKey) {
		setTail({ key: streamKey, ...NO_TAIL });
	}
	const openStream = useEffectEvent((signal: AbortSignal) => {
		if (!enabled || !scopeReady({ workspaceId, environmentId, installation }, allEnvironments)) return;
		const addBatch = (entries: LogEntry[]) => {
			setTail((previous) => ({
				key: streamKey,
				entries: [...entries.toReversed(), ...previous.entries].slice(0, MAX_TAIL_ENTRIES),
				error: null,
			}));
		};
		void followTail({ transport, tail: options, cursor: "", onBatch: addBatch, signal }).then((error) => {
			if (error !== null) setTail((previous) => ({ ...previous, error }));
		});
	});

	useEffect(() => {
		const abort = new AbortController();
		openStream(abort.signal);
		return () => {
			abort.abort();
		};
	}, [streamKey]);

	const retry = async () => {
		setAttempt((count) => count + 1);
		await Promise.resolve();
	};
	return { ...(tail.key === streamKey ? tail : NO_TAIL), retry };
}
