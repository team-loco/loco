import { create, toJsonString, type MessageInitShape } from "@bufbuild/protobuf";
import { createClient, type CallOptions, type Transport } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { AuditService, StreamAuditRequestSchema } from "@gen/loco/audit/v1/audit_pb";
import { EventService, StreamEventsRequestSchema } from "@gen/loco/event/v1/event_pb";
import { useEffect, useEffectEvent, useState } from "react";

import { followEvents } from "@/lib/follow-events";

type Stream = (
	transport: Transport,
	cursor: string,
	options: CallOptions,
) => AsyncIterable<{ events: unknown[]; cursor: string }>;

/** Streams operational events, refreshing as useStreamSubscription does. */
export function useEventSubscription(
	request: MessageInitShape<typeof StreamEventsRequestSchema>,
	enabled: boolean,
	initialCursor: string,
	onRefresh: () => void,
) {
	const scoped = create(StreamEventsRequestSchema, request);
	return useStreamSubscription(
		toJsonString(StreamEventsRequestSchema, scoped),
		(transport, cursor, options) => createClient(EventService, transport).streamEvents({ ...scoped, cursor }, options),
		enabled,
		initialCursor,
		onRefresh,
	);
}

/** Streams audit records, refreshing as useStreamSubscription does. */
export function useAuditSubscription(
	request: MessageInitShape<typeof StreamAuditRequestSchema>,
	enabled: boolean,
	initialCursor: string,
	onRefresh: () => void,
) {
	const scoped = create(StreamAuditRequestSchema, request);
	return useStreamSubscription(
		toJsonString(StreamAuditRequestSchema, scoped),
		async function* (transport, cursor, options) {
			for await (const m of createClient(AuditService, transport).streamAudit({ ...scoped, cursor }, options)) {
				yield { events: m.records, cursor: m.cursor };
			}
		},
		enabled,
		initialCursor,
		onRefresh,
	);
}

/** Resumes after history’s publication boundary and refreshes on connection and batches; input keys the request. */
function useStreamSubscription(
	input: string,
	stream: Stream,
	enabled: boolean,
	initialCursor: string,
	onRefresh: () => void,
) {
	const transport = useTransport();
	const [failure, setFailure] = useState<{ input: string; error: unknown } | null>(null);
	const [attempt, setAttempt] = useState(0);
	const handle = useEffectEvent(onRefresh);
	const open = useEffectEvent(stream);
	const [position, setPosition] = useState({ input, cursor: "" });
	const currentCursor = (position.input === input ? position.cursor : "") || initialCursor;
	const ready = enabled && currentCursor !== "";
	const resumeCursor = useEffectEvent(() => currentCursor);
	useEffect(() => {
		if (!ready) return;
		const abort = new AbortController();
		void followEvents(
			(cursor, signal) => {
				const from = cursor || resumeCursor();
				return open(transport, from, {
					signal,
					onHeader: () => {
						if (abort.signal.aborted) return;
						setPosition({ input, cursor: from });
						setFailure(null);
						handle();
					},
				});
			},
			(_events, cursor) => {
				setPosition({ input, cursor });
				handle();
			},
			abort.signal,
			{
				retryMs: 1_000,
				maxRetries: 3,
				onError: (error) => {
					setFailure({ input, error });
				},
			},
		);
		return () => {
			abort.abort();
		};
	}, [ready, input, transport, attempt]);
	return {
		error: ready && failure?.input === input ? failure.error : null,
		retry: () => {
			setAttempt((value) => value + 1);
		},
	};
}
