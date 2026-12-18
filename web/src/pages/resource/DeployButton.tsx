import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { Spinner } from "@/components/design/Spinner";

/** The history bar's deploy action: a button that shows its pending state and the failure below it. */
export function DeployButton({
	label,
	pending,
	disabled = false,
	failureTitle,
	failure,
	onClick,
}: {
	label: string;
	pending: boolean;
	disabled?: boolean;
	failureTitle: string;
	failure: string | null;
	onClick: () => void;
}) {
	return (
		<>
			<Button type="button" size="sm" className="ml-auto" disabled={pending || disabled} onClick={onClick}>
				{pending && <Spinner aria-hidden />}
				{label}
			</Button>
			{failure !== null && (
				<Notice tone="bad" title={failureTitle} className="basis-full">
					{failure}
				</Notice>
			)}
		</>
	);
}
