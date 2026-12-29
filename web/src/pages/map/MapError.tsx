import { useState } from "react";

import { PartialError } from "@/components/design/ErrorState";

/** Says what the map is drawn without, or that it isn't drawn. */
export function MapError({
	title,
	error,
	onRetry,
}: {
	title: string;
	error: unknown;
	onRetry: () => Promise<unknown>;
}) {
	return <PartialError title={title} error={error} onRetry={onRetry} />;
}

/** One read the map draws without when it fails. */
export interface MapFailure {
	what: string;
	error: unknown;
	retry: () => Promise<unknown>;
}

interface Shown {
	key: string;
	title: string;
	error: unknown;
	retries: (() => Promise<unknown>)[];
}

function describe(failures: readonly MapFailure[]): Shown | null {
	const failed = failures.filter((failure) => failure.error !== null);
	const first = failed[0];
	if (first === undefined) return null;
	const names = new Intl.ListFormat("en").format(failed.map((failure) => failure.what));
	return {
		key: failed.map((failure) => failure.what).join("|"),
		title: `Couldn’t load ${names}`,
		error: first.error,
		retries: [...new Set(failed.map((failure) => failure.retry))],
	};
}

/** The one banner for every read of the map that failed, kept up while they retry. List the reads in the order the title names them. */
export function MapFailures({ failures }: { failures: readonly MapFailure[] }) {
	const current = describe(failures);
	const [held, setHeld] = useState<Shown | null>(null);
	const [busy, setBusy] = useState(false);
	if (current !== null && (held?.key !== current.key || held.error !== current.error)) setHeld(current);
	if (current === null && !busy && held !== null) setHeld(null);
	const shown = current ?? (busy ? held : null);
	if (shown === null) return null;
	return (
		<PartialError
			title={shown.title}
			error={shown.error}
			onRetry={async () => {
				setBusy(true);
				try {
					await Promise.all(shown.retries.map(async (retry) => await retry()));
				} finally {
					setBusy(false);
				}
			}}
		/>
	);
}
