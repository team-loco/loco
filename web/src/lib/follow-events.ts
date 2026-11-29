import { Code, ConnectError } from "@connectrpc/connect";

const RETRY_MS = 15_000;

/** Reconnects after transient failures from the last delivered cursor. */
export async function followEvents<T>(
	open: (cursor: string, signal: AbortSignal) => AsyncIterable<{ events: T[]; cursor: string }>,
	onEvents: (events: T[], cursor: string) => void,
	signal: AbortSignal,
	{
		retryMs = RETRY_MS,
		maxRetries = Infinity,
		onError = () => undefined,
	}: {
		retryMs?: number;
		maxRetries?: number;
		onError?: (error: unknown) => void;
	} = {},
): Promise<void> {
	let cursor = "";
	let failures = 0;
	const aborted = () => signal.aborted;
	while (!aborted()) {
		try {
			for await (const message of open(cursor, signal)) {
				if (signal.aborted) return;
				if (message.events.length > 0) onEvents(message.events, message.cursor);
				if (message.cursor !== "") cursor = message.cursor;
				failures = 0;
			}
			if (signal.aborted) return;
			throw new ConnectError("Event stream closed", Code.Unavailable);
		} catch (error) {
			if (signal.aborted) return;
			onError(error);
			if (terminal(error) || failures === maxRetries) return;
		}
		await new Promise<void>((resolve) => {
			const done = () => {
				clearTimeout(timer);
				signal.removeEventListener("abort", done);
				resolve();
			};
			const timer = setTimeout(done, Math.min(RETRY_MS, retryMs * 2 ** failures));
			signal.addEventListener("abort", done, { once: true });
			if (signal.aborted) done();
		});
		failures += 1;
	}
}

function terminal(error: unknown): boolean {
	if (!(error instanceof ConnectError)) return false;
	return [Code.PermissionDenied, Code.InvalidArgument, Code.NotFound, Code.Unimplemented].includes(error.code);
}
