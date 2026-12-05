import {
	EventAdminService,
	StreamEventsRequestSchema as AdminStreamEventsRequestSchema,
} from "@gen/loco/admin/v1/event_pb";
import {
	AuditAdminService,
	StreamAuditRequestSchema as AdminStreamAuditRequestSchema,
} from "@gen/loco/admin/v1/audit_pb";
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
	request: MessageInitShape<typeof AdminStreamEventsRequestSchema> & { readableResources?: boolean },
	enabled: boolean,
	initialCursor: string,
	onRefresh: () => void,
	system = false,
) {
	const { installationOnly, clusterId, readableResources, $typeName: _typeName, ...common } = request;
	const adminRequest = { ...common, installationOnly: installationOnly ?? false, clusterId: clusterId ?? "" };
	const orgRequest = { ...common, readableResources: readableResources ?? false };
	const input = system
		? toJsonString(AdminStreamEventsRequestSchema, create(AdminStreamEventsRequestSchema, adminRequest))
		: toJsonString(StreamEventsRequestSchema, create(StreamEventsRequestSchema, orgRequest));
	return useStreamSubscription(
		`${system ? "admin" : "org"}:${input}`,
		(transport, cursor, options) =>
			system
				? createClient(EventAdminService, transport).streamEvents({ ...adminRequest, cursor }, options)
				: createClient(EventService, transport).streamEvents({ ...orgRequest, cursor }, options),
		enabled,
		initialCursor,
		onRefresh,
	);
}

/** Streams audit records, refreshing as useStreamSubscription does. */
export function useAuditSubscription(
	request: MessageInitShape<typeof AdminStreamAuditRequestSchema>,
	enabled: boolean,
	initialCursor: string,
	onRefresh: () => void,
	system = false,
) {
	const { installationOnly: _installationOnly, $typeName: _typeName, ...orgRequest } = request;
	const input = system
		? toJsonString(AdminStreamAuditRequestSchema, create(AdminStreamAuditRequestSchema, request))
		: toJsonString(StreamAuditRequestSchema, create(StreamAuditRequestSchema, orgRequest));
	return useStreamSubscription(
		`${system ? "admin" : "org"}:${input}`,
		async function* (transport, cursor, options) {
			const messages = system
				? createClient(AuditAdminService, transport).streamAudit({ ...request, cursor }, options)
				: createClient(AuditService, transport).streamAudit({ ...orgRequest, cursor }, options);
			for await (const message of messages) yield { events: message.records, cursor: message.cursor };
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
