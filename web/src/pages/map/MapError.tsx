import { PartialError } from "@/components/design/ErrorState";
import { getErrorMessage } from "@/lib/error-handler";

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
	return <PartialError title={title} detail={getErrorMessage(error)} error={error} onRetry={onRetry} />;
}
