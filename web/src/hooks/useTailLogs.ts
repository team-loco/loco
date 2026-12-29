import { useState, useEffect, useEffectEvent, useRef } from "react";
import { createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import type { LogEntry } from "@gen/loco/observability/v1/observability_pb";
import { useHeldError } from "@/hooks/useHeldError";
import { followEvents } from "@/lib/follow-events";
import { msToTimestamp } from "@/lib/time";

import { observabilityService, scopedRequest, scopeReady } from "./observability-scope";

const MAX_TAIL_ENTRIES = 500;
const RETRY_MS = 1_000;
const MAX_RETRIES = 3;
/** How long a reconnect with no failed attempt is taken to have connected, since an idle tail sends nothing. */
const CONNECTED_MS = 1_500;
const RECONNECT_CAP_MS = 10_000;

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
	/** Where a reconnect resumes. */
	cursor: string;
	error: Error | null;
}

const NO_TAIL: Omit<TailState, "key"> = { entries: [], cursor: "", error: null };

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
	/** Runs when an attempt fails, before the stream reconnects. */
	onAttemptFailed?: () => void;
}

/**
 * Follows a tail until signal aborts, reconnecting after a closed or failed stream from the last
 * batch's cursor. Resolves with the error that ended it, or null when aborted.
 */
export async function followTail({
	transport,
	tail,
	cursor,
	onBatch,
	signal,
	onAttemptFailed,
}: FollowTail): Promise<Error | null> {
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
				onAttemptFailed?.();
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
	const [reconnecting, setReconnecting] = useState(false);
	const reconnectedRef = useRef<(() => void) | null>(null);
	const attemptFailedRef = useRef(false);
	const streamKey = JSON.stringify(
		[enabled, createConnectQueryKey({ schema: service, transport, cardinality: "finite" }), tailLogsRequest(options)],
		(_, value: unknown) => (typeof value === "bigint" ? value.toString() : value),
	);
	const [tail, setTail] = useState<TailState>({ key: streamKey, ...NO_TAIL });
	if (tail.key !== streamKey) {
		setTail({ key: streamKey, ...NO_TAIL });
	}
	const openStream = useEffectEvent((signal: AbortSignal) => {
		if (!enabled || !scopeReady({ workspaceId, environmentId, installation }, allEnvironments)) return;
		const addBatch = (entries: LogEntry[], cursor: string) => {
			reconnectedRef.current?.();
			setTail((previous) => ({
				key: streamKey,
				entries: [...entries.toReversed(), ...previous.entries].slice(0, MAX_TAIL_ENTRIES),
				cursor,
				error: null,
			}));
		};
		attemptFailedRef.current = false;
		void followTail({
			transport,
			tail: options,
			cursor: tail.cursor,
			onBatch: addBatch,
			signal,
			onAttemptFailed: () => {
				attemptFailedRef.current = true;
			},
		}).then((error) => {
			if (signal.aborted) return;
			if (error !== null) setTail((previous) => ({ ...previous, error }));
			reconnectedRef.current?.();
		});
	});

	useEffect(() => {
		const abort = new AbortController();
		openStream(abort.signal);
		return () => {
			abort.abort();
		};
	}, [streamKey, attempt]);

	/** Reconnects, and resolves once the new stream has delivered lines, has ended in an error, or has gone a moment without failing. */
	const retry = async () => {
		setReconnecting(true);
		setTail((previous) => ({ ...previous, error: null }));
		setAttempt((count) => count + 1);
		await new Promise<void>((resolve) => {
			const timers = [
				setTimeout(() => {
					if (!attemptFailedRef.current) done();
				}, CONNECTED_MS),
				setTimeout(done, RECONNECT_CAP_MS),
			];
			function done() {
				timers.forEach(clearTimeout);
				reconnectedRef.current = null;
				setReconnecting(false);
				resolve();
			}
			reconnectedRef.current = done;
		});
	};
	const current = tail.key === streamKey ? tail : NO_TAIL;
	const error = useHeldError(current.error, reconnecting);
	return { ...current, error, retry };
}
