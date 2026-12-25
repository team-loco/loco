import { PartialError } from "@/components/design/ErrorState";
import { getErrorMessage } from "@/lib/error-handler";

/** Says that the boxes are drawn without their lines. */
export function ReferencesError({ error, onRetry }: { error: unknown; onRetry: () => Promise<unknown> }) {
	return (
		<PartialError title="Couldn’t load the lines" detail={getErrorMessage(error)} error={error} onRetry={onRetry} />
	);
}
