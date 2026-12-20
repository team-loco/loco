import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { Spinner } from "@/components/design/Spinner";

/** The history bar's deploy action: a button that shows its pending state and the failure below it. */
export function DeployButton({
	label,
	pending,
	disabled = false,
	className,
	failureTitle,
	failure,
	onClick,
}: {
	label: string;
	pending: boolean;
	disabled?: boolean;
	className?: string;
	failureTitle: string;
	failure: string | null;
	onClick: () => void;
}) {
	return (
		<>
			<Button type="button" size="sm" className={className} disabled={pending || disabled} onClick={onClick}>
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
